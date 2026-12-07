package media

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerPoolConcurrencyLimitOverloadAndRecovery(t *testing.T) {
	pool := NewWorkerPool(1, 2)
	defer pool.Shutdown(context.Background())

	var active atomic.Int32
	var maxActive atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	var wg sync.WaitGroup
	// Job 1 occupies the single worker
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = pool.Submit(context.Background(), func(ctx context.Context) error {
			c := active.Add(1)
			if c > maxActive.Load() {
				maxActive.Store(c)
			}
			started <- struct{}{}
			<-release
			active.Add(-1)
			return nil
		})
	}()
	<-started

	// Jobs 2 & 3 fill the bounded queue (size 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = pool.Submit(context.Background(), func(ctx context.Context) error {
				c := active.Add(1)
				if c > maxActive.Load() {
					maxActive.Store(c)
				}
				time.Sleep(5 * time.Millisecond)
				active.Add(-1)
				return nil
			})
		}()
	}

	// Wait briefly until both queued jobs are buffered
	deadline := time.Now().Add(500 * time.Millisecond)
	for pool.Stats().Queued < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	// Job 4 must be rejected immediately with ErrMediaQueueFull
	err := pool.Submit(context.Background(), func(ctx context.Context) error { return nil })
	if !errors.Is(err, ErrMediaQueueFull) {
		t.Fatalf("expected ErrMediaQueueFull, got %v", err)
	}

	// Unblock worker -> queued jobs complete -> pool recovers
	close(release)
	wg.Wait()

	if maxActive.Load() != 1 {
		t.Fatalf("expected max active workers == 1, got %d", maxActive.Load())
	}

	// Subsequent job succeeds (recovery)
	if err := pool.Submit(context.Background(), func(ctx context.Context) error { return nil }); err != nil {
		t.Fatalf("expected pool recovery after overload, got %v", err)
	}

	st := pool.Stats()
	if st.Completed != 4 || st.Rejected != 1 || st.PeakActive != 1 {
		t.Fatalf("unexpected pool stats: %+v", st)
	}
}

func TestWorkerPoolGracefulShutdownCancelsActiveJob(t *testing.T) {
	pool := NewWorkerPool(1, 4)

	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)

	go func() {
		_ = pool.Submit(context.Background(), func(ctx context.Context) error {
			started <- struct{}{}
			<-ctx.Done()
			canceled <- struct{}{}
			return ctx.Err()
		})
	}()
	<-started

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := pool.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	select {
	case <-canceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected active job context to be canceled during Shutdown")
	}

	if err := pool.Submit(context.Background(), func(ctx context.Context) error { return nil }); !errors.Is(err, ErrMediaPoolClosed) {
		t.Fatalf("expected ErrMediaPoolClosed after Shutdown, got %v", err)
	}
}
