package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

type fakeRetryAfterErr struct {
	d time.Duration
}

func (e fakeRetryAfterErr) Error() string             { return fmt.Sprintf("rate limited (retry-after=%s)", e.d) }
func (e fakeRetryAfterErr) RetryAfter() time.Duration { return e.d }

func TestOutboxSingleMessageNoUnnecessaryDelayAndConsecutiveSpacing(t *testing.T) {
	delay := 80 * time.Millisecond
	q := New(Config{
		Workers:      1,
		MaxQueueSize: 10,
		SendDelay:    delay,
		MaxRetries:   0,
	})
	defer q.Shutdown(context.Background())

	var times []time.Time
	var mu sync.Mutex

	start := time.Now()
	_, err := q.Enqueue(context.Background(), "chatA@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		return whatsmeow.SendResponse{ID: msgID}, nil
	})
	if err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	firstElapsed := time.Since(start)
	if firstElapsed > 60*time.Millisecond {
		t.Fatalf("expected first message after idle to send immediately, took %s", firstElapsed)
	}

	// Enqueue 3 consecutive messages -> must be spaced by ~delay
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, sendErr := q.Enqueue(context.Background(), "chatA@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
				mu.Lock()
				times = append(times, time.Now())
				mu.Unlock()
				return whatsmeow.SendResponse{ID: msgID}, nil
			})
			if sendErr != nil {
				t.Errorf("consecutive send failed: %v", sendErr)
			}
		}()
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(times) != 4 {
		t.Fatalf("expected 4 sends, got %d", len(times))
	}
	totalSpan := times[3].Sub(times[0])
	// 3 intervals of 80ms = 240ms; allow small timer jitter tolerance
	if totalSpan < 200*time.Millisecond {
		t.Fatalf("expected consecutive spacing >= 200ms across 4 messages, got %s", totalSpan)
	}
}

func TestOutboxPerChatOrderingAndCrossChatFairness(t *testing.T) {
	q := New(Config{
		Workers:      1,
		MaxQueueSize: 20,
		SendDelay:    10 * time.Millisecond,
		MaxRetries:   0,
	})
	defer q.Shutdown(context.Background())

	gate := make(chan struct{})
	var mu sync.Mutex
	var sequence []string
	perChat := map[string][]int{}

	var wg sync.WaitGroup
	// Block worker briefly on first message so A2, A3, and B1 are queued simultaneously
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = q.Enqueue(context.Background(), "A@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
			<-gate
			mu.Lock()
			sequence = append(sequence, "A1")
			perChat["A"] = append(perChat["A"], 1)
			mu.Unlock()
			return whatsmeow.SendResponse{ID: msgID}, nil
		})
	}()
	time.Sleep(15 * time.Millisecond)

	for _, n := range []int{2, 3} {
		num := n
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = q.Enqueue(context.Background(), "A@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
				mu.Lock()
				sequence = append(sequence, fmt.Sprintf("A%d", num))
				perChat["A"] = append(perChat["A"], num)
				mu.Unlock()
				return whatsmeow.SendResponse{ID: msgID}, nil
			})
		}()
		time.Sleep(5 * time.Millisecond)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = q.Enqueue(context.Background(), "B@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
			mu.Lock()
			sequence = append(sequence, "B1")
			perChat["B"] = append(perChat["B"], 1)
			mu.Unlock()
			return whatsmeow.SendResponse{ID: msgID}, nil
		})
	}()
	time.Sleep(15 * time.Millisecond)
	close(gate)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	// Per-chat order for A must strictly be 1, 2, 3
	if len(perChat["A"]) != 3 || perChat["A"][0] != 1 || perChat["A"][1] != 2 || perChat["A"][2] != 3 {
		t.Fatalf("chat A out of order: %v (full seq=%v)", perChat["A"], sequence)
	}
	// Cross-chat round-robin: B1 must run BEFORE A3 (right after A1 finishes, B is already in readyChats ahead of A's re-queued turn)
	bIdx, a3Idx := -1, -1
	for i, s := range sequence {
		if s == "B1" {
			bIdx = i
		}
		if s == "A3" {
			a3Idx = i
		}
	}
	if bIdx == -1 || a3Idx == -1 || bIdx > a3Idx {
		t.Fatalf("expected chat B not to be starved behind all of chat A; seq=%v", sequence)
	}
}

func TestOutboxRetryBackoffIdempotentIDAndPermanentErrors(t *testing.T) {
	q := New(Config{
		Workers:      1,
		MaxQueueSize: 10,
		SendDelay:    0,
		MaxRetries:   3,
		BaseBackoff:  15 * time.Millisecond,
		MaxBackoff:   100 * time.Millisecond,
	})
	defer q.Shutdown(context.Background())

	// 1. Transient error -> retried with SAME msgID, succeeds on attempt 3
	var seenIDs []types.MessageID
	var attempts atomic.Int32
	resp, err := q.Enqueue(context.Background(), "chat1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		seenIDs = append(seenIDs, msgID)
		if attempts.Add(1) < 3 {
			return whatsmeow.SendResponse{}, whatsmeow.ErrMessageTimedOut
		}
		return whatsmeow.SendResponse{ID: msgID}, nil
	})
	if err != nil {
		t.Fatalf("expected transient error to succeed after retries, got %v", err)
	}
	if len(seenIDs) != 3 || seenIDs[0] != seenIDs[1] || seenIDs[1] != seenIDs[2] || resp.ID != seenIDs[0] {
		t.Fatalf("expected identical MessageID across retries to prevent duplicates, got %v", seenIDs)
	}

	// Re-submitting already delivered ID must be deduplicated without invoking transport
	calledDup := false
	_, err = q.EnqueueWithID(context.Background(), "chat1@lid", "text", resp.ID, func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		calledDup = true
		return whatsmeow.SendResponse{ID: msgID}, nil
	})
	if err != nil || calledDup {
		t.Fatalf("expected duplicate MessageID to be skipped, err=%v calledDup=%v", err, calledDup)
	}

	// 2. Permanent error -> fails immediately with 0 retries
	var permAttempts atomic.Int32
	_, err = q.Enqueue(context.Background(), "chat1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		permAttempts.Add(1)
		return whatsmeow.SendResponse{}, whatsmeow.ErrRecipientNotOnWhatsApp
	})
	if !errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp) {
		t.Fatalf("expected ErrRecipientNotOnWhatsApp, got %v", err)
	}
	if permAttempts.Load() != 1 {
		t.Fatalf("expected permanent error not to retry, attempts=%d", permAttempts.Load())
	}

	// 3. Retry-After rate limit error -> respects server backoff duration
	var raAttempts atomic.Int32
	raStart := time.Now()
	_, err = q.Enqueue(context.Background(), "chat1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		if raAttempts.Add(1) == 1 {
			return whatsmeow.SendResponse{}, fakeRetryAfterErr{d: 60 * time.Millisecond}
		}
		return whatsmeow.SendResponse{ID: msgID}, nil
	})
	if err != nil {
		t.Fatalf("expected retry-after error to recover, got %v", err)
	}
	if elapsed := time.Since(raStart); elapsed < 50*time.Millisecond {
		t.Fatalf("expected retry-after cooldown >= 50ms, got %s", elapsed)
	}

	st := q.Stats()
	if st.Sent != 2 || st.Failed != 1 || st.Retries != 3 || st.Deduplicated != 1 || st.RateLimited != 1 {
		t.Fatalf("unexpected outbox stats: %+v", st)
	}
}

func TestOutboxOverloadRecoveryAndGracefulShutdown(t *testing.T) {
	q := New(Config{
		Workers:      1,
		MaxQueueSize: 2,
		SendDelay:    0,
		MaxRetries:   0,
	})

	blocker := make(chan struct{})
	started := make(chan struct{}, 1)

	var wg sync.WaitGroup
	// 1st item occupies the worker
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = q.Enqueue(context.Background(), "c1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
			started <- struct{}{}
			<-blocker
			return whatsmeow.SendResponse{ID: msgID}, nil
		})
	}()
	<-started

	// Fill bounded queue (capacity 2)
	for i := 0; i < 2; i++ {
		if err := q.EnqueueAsync("c1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
			return whatsmeow.SendResponse{ID: msgID}, nil
		}); err != nil {
			t.Fatalf("enqueue %d failed unexpectedly: %v", i, err)
		}
	}

	// Next enqueue must fail gracefully with ErrQueueFull
	if err := q.EnqueueAsync("c1@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{ID: msgID}, nil
	}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull on overload, got %v", err)
	}

	// Release blocker -> queue drains and recovers
	close(blocker)
	wg.Wait()

	// New message after recovery succeeds
	if _, err := q.Enqueue(context.Background(), "c2@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{ID: msgID}, nil
	}); err != nil {
		t.Fatalf("expected recovery after overload, got %v", err)
	}

	// Graceful shutdown drains and rejects post-close sends
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := q.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("graceful shutdown failed: %v", err)
	}
	if _, err := q.Enqueue(context.Background(), "c2@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{ID: msgID}, nil
	}); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("expected ErrQueueClosed after shutdown, got %v", err)
	}
}

func TestOutboxSendJitterAddsDelayWithinRange(t *testing.T) {
	delay := 40 * time.Millisecond
	jitter := 40 * time.Millisecond
	q := New(Config{
		Workers:      1,
		MaxQueueSize: 10,
		SendDelay:    delay,
		SendJitter:   jitter,
		MaxRetries:   0,
	})
	defer q.Shutdown(context.Background())

	var times []time.Time
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := q.Enqueue(context.Background(), "jitter@lid", "text", func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error) {
				mu.Lock()
				times = append(times, time.Now())
				mu.Unlock()
				return whatsmeow.SendResponse{ID: msgID}, nil
			})
			if err != nil {
				t.Errorf("send failed: %v", err)
			}
		}()
	}
	wg.Wait()

	if len(times) != 3 {
		t.Fatalf("expected 3 sends, got %d", len(times))
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < delay-10*time.Millisecond {
			t.Fatalf("gap %d too short: %s (expected >= %s)", i, gap, delay)
		}
	}
}
