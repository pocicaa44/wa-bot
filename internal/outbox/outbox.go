package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

const (
	defaultWorkers      = 1
	defaultMaxQueueSize = 100
	defaultSendDelay    = 1500 * time.Millisecond
	defaultMaxRetries   = 3
	defaultBaseBackoff  = time.Second
	defaultMaxBackoff   = 30 * time.Second
	deliveredRingSize   = 512
)

var (
	ErrQueueFull   = errors.New("outgoing message queue is full")
	ErrQueueClosed = errors.New("outgoing message queue is closed")

	retryAfterSecRe = regexp.MustCompile(`(?i)(?:retry[-_ ]?after|backoff)[=:\s"]+([0-9]+)`)
	serverErrCodeRe = regexp.MustCompile(`(?i)(?:error|code|status)[=:\s"]+([0-9]{3})`)
)

// RetryAfterError may be implemented by transport errors that carry a server-provided backoff duration.
type RetryAfterError interface {
	error
	RetryAfter() time.Duration
}

type permanentError struct {
	err error
}

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// MarkPermanent wraps err so the outgoing queue does not retry delivery.
func MarkPermanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err: err}
}

type Config struct {
	Workers      int
	MaxQueueSize int
	SendDelay    time.Duration
	SendJitter   time.Duration
	MaxRetries   int
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	IDGenerator  func() types.MessageID
	NowFunc      func() time.Time
}

type Stats struct {
	Queued       int
	MaxQueue     int
	InFlight     int
	Workers      int
	Sent         uint64
	Failed       uint64
	Retries      uint64
	Dropped      uint64
	Deduplicated uint64
	RateLimited  uint64
}

type SendFunc func(ctx context.Context, msgID types.MessageID) (whatsmeow.SendResponse, error)

type sendResult struct {
	resp whatsmeow.SendResponse
	err  error
}

type queuedMessage struct {
	chatJID   string
	kind      string
	msgID     types.MessageID
	ctx       context.Context
	fn        SendFunc
	resultCh  chan sendResult
	allowDrop bool
}

// Queue centralizes all outgoing WhatsApp sends with per-chat FIFO ordering,
// cross-chat round-robin fairness, bounded capacity, global pacing, idempotent
// message IDs, and exponential backoff retries for transient failures.
type Queue struct {
	cfg   Config
	nowFn func() time.Time
	idGen func() types.MessageID

	mu          sync.Mutex
	cond        *sync.Cond
	chatQueues  map[string][]*queuedMessage
	readyChats  []string
	readySet    map[string]struct{}
	activeChats map[string]struct{}
	queuedCount int
	inFlight    int
	closing     bool
	aborted     bool

	abortCtx    context.Context
	abortCancel context.CancelFunc

	paceMu         sync.Mutex
	nextAllowedAt  time.Time
	rateLimitUntil time.Time

	dedupMu      sync.Mutex
	dedupSet     map[types.MessageID]struct{}
	dedupRing    [deliveredRingSize]types.MessageID
	dedupRingPos int

	sentCount        atomic.Uint64
	failedCount      atomic.Uint64
	retryCount       atomic.Uint64
	droppedCount     atomic.Uint64
	dedupCount       atomic.Uint64
	rateLimitedCount atomic.Uint64

	wg sync.WaitGroup
}

func New(cfg Config) *Queue {
	if cfg.Workers <= 0 {
		cfg.Workers = defaultWorkers
	}
	if cfg.MaxQueueSize <= 0 {
		cfg.MaxQueueSize = defaultMaxQueueSize
	}
	if cfg.SendDelay < 0 {
		cfg.SendDelay = defaultSendDelay
	}
	if cfg.SendJitter < 0 {
		cfg.SendJitter = 0
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = defaultMaxRetries
	}
	if cfg.BaseBackoff <= 0 {
		cfg.BaseBackoff = defaultBaseBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	idGen := cfg.IDGenerator
	if idGen == nil {
		idGen = randomMessageID
	}

	abortCtx, abortCancel := context.WithCancel(context.Background())
	q := &Queue{
		cfg:         cfg,
		nowFn:       nowFn,
		idGen:       idGen,
		chatQueues:  make(map[string][]*queuedMessage),
		readySet:    make(map[string]struct{}),
		activeChats: make(map[string]struct{}),
		abortCtx:    abortCtx,
		abortCancel: abortCancel,
		dedupSet:    make(map[types.MessageID]struct{}, deliveredRingSize),
	}
	q.cond = sync.NewCond(&q.mu)

	q.wg.Add(cfg.Workers)
	for i := 0; i < cfg.Workers; i++ {
		go q.workerLoop()
	}
	return q
}

func randomMessageID() types.MessageID {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return types.MessageID("OUT" + strings.ToUpper(hex.EncodeToString(b[:])))
}

// Enqueue schedules a message for delivery and blocks until it is sent, fails permanently,
// or ctx/queue shutdown cancels the wait.
func (q *Queue) Enqueue(ctx context.Context, chatJID, kind string, fn SendFunc) (whatsmeow.SendResponse, error) {
	return q.EnqueueWithID(ctx, chatJID, kind, q.idGen(), fn)
}

// EnqueueWithID schedules a message using a caller-provided idempotency MessageID.
func (q *Queue) EnqueueWithID(ctx context.Context, chatJID, kind string, msgID types.MessageID, fn SendFunc) (whatsmeow.SendResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return whatsmeow.SendResponse{}, err
	}
	if fn == nil {
		return whatsmeow.SendResponse{}, MarkPermanent(errors.New("nil send function"))
	}
	if msgID == "" {
		msgID = q.idGen()
	}
	if q.wasDelivered(msgID) {
		q.dedupCount.Add(1)
		return whatsmeow.SendResponse{ID: msgID}, nil
	}

	item := &queuedMessage{
		chatJID:  chatJID,
		kind:     kind,
		msgID:    msgID,
		ctx:      ctx,
		fn:       fn,
		resultCh: make(chan sendResult, 1),
	}
	if err := q.push(item); err != nil {
		return whatsmeow.SendResponse{}, err
	}

	select {
	case res := <-item.resultCh:
		return res.resp, res.err
	case <-ctx.Done():
		return whatsmeow.SendResponse{}, ctx.Err()
	}
}

// EnqueueAsync schedules a best-effort message (such as a reaction) without blocking the caller.
func (q *Queue) EnqueueAsync(chatJID, kind string, fn SendFunc) error {
	if fn == nil {
		return MarkPermanent(errors.New("nil send function"))
	}
	item := &queuedMessage{
		chatJID:   chatJID,
		kind:      kind,
		msgID:     q.idGen(),
		ctx:       context.Background(),
		fn:        fn,
		allowDrop: true,
	}
	return q.push(item)
}

func (q *Queue) push(item *queuedMessage) error {
	chatKey := item.chatJID
	if chatKey == "" {
		chatKey = "_global"
	}
	item.chatJID = chatKey

	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closing || q.aborted {
		return ErrQueueClosed
	}
	if q.queuedCount >= q.cfg.MaxQueueSize {
		q.droppedCount.Add(1)
		log.Printf("[Outbox] Queue penuh (%d/%d). Pesan kind=%s chat=%s ditolak.", q.queuedCount, q.cfg.MaxQueueSize, item.kind, chatKey)
		return ErrQueueFull
	}

	q.chatQueues[chatKey] = append(q.chatQueues[chatKey], item)
	q.queuedCount++

	_, active := q.activeChats[chatKey]
	_, ready := q.readySet[chatKey]
	if !active && !ready {
		q.readySet[chatKey] = struct{}{}
		q.readyChats = append(q.readyChats, chatKey)
	}
	q.cond.Signal()
	return nil
}

// Shutdown stops accepting new messages, drains queued messages until ctx expires,
// and aborts any remaining items cleanly before waiting for all workers to exit.
func (q *Queue) Shutdown(ctx context.Context) error {
	q.mu.Lock()
	if !q.closing {
		q.closing = true
		q.cond.Broadcast()
	}
	q.mu.Unlock()

	workersDone := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(workersDone)
	}()

	if ctx == nil {
		<-workersDone
		return nil
	}

	select {
	case <-workersDone:
		return nil
	case <-ctx.Done():
		q.abortPending()
		<-workersDone
		return ctx.Err()
	}
}

func (q *Queue) abortPending() {
	q.mu.Lock()
	q.aborted = true
	q.abortCancel()
	for chat, items := range q.chatQueues {
		for _, item := range items {
			if item.resultCh != nil {
				item.resultCh <- sendResult{err: ErrQueueClosed}
			}
		}
		delete(q.chatQueues, chat)
	}
	q.readyChats = nil
	q.readySet = make(map[string]struct{})
	q.queuedCount = 0
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *Queue) Stats() Stats {
	q.mu.Lock()
	queued := q.queuedCount
	inFlight := q.inFlight
	q.mu.Unlock()

	return Stats{
		Queued:       queued,
		MaxQueue:     q.cfg.MaxQueueSize,
		InFlight:     inFlight,
		Workers:      q.cfg.Workers,
		Sent:         q.sentCount.Load(),
		Failed:       q.failedCount.Load(),
		Retries:      q.retryCount.Load(),
		Dropped:      q.droppedCount.Load(),
		Deduplicated: q.dedupCount.Load(),
		RateLimited:  q.rateLimitedCount.Load(),
	}
}

func (q *Queue) workerLoop() {
	defer q.wg.Done()
	for {
		item := q.popNext()
		if item == nil {
			return
		}
		q.deliverItem(item)
		q.completeChatTurn(item.chatJID)
	}
}

func (q *Queue) popNext() *queuedMessage {
	q.mu.Lock()
	defer q.mu.Unlock()

	for {
		if q.aborted {
			return nil
		}
		if len(q.readyChats) > 0 {
			chat := q.readyChats[0]
			q.readyChats[0] = ""
			q.readyChats = q.readyChats[1:]
			if len(q.readyChats) == 0 {
				q.readyChats = nil
			}
			delete(q.readySet, chat)

			items := q.chatQueues[chat]
			if len(items) == 0 {
				delete(q.chatQueues, chat)
				continue
			}
			item := items[0]
			items[0] = nil
			items = items[1:]
			if len(items) == 0 {
				delete(q.chatQueues, chat)
			} else {
				q.chatQueues[chat] = items
			}
			q.queuedCount--
			q.activeChats[chat] = struct{}{}
			q.inFlight++
			return item
		}
		if q.closing && q.queuedCount == 0 {
			return nil
		}
		q.cond.Wait()
	}
}

func (q *Queue) completeChatTurn(chat string) {
	q.mu.Lock()
	delete(q.activeChats, chat)
	q.inFlight--
	if !q.aborted && len(q.chatQueues[chat]) > 0 {
		if _, ready := q.readySet[chat]; !ready {
			q.readySet[chat] = struct{}{}
			q.readyChats = append(q.readyChats, chat)
		}
	}
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (q *Queue) deliverItem(item *queuedMessage) {
	if q.wasDelivered(item.msgID) {
		q.dedupCount.Add(1)
		if item.resultCh != nil {
			item.resultCh <- sendResult{resp: whatsmeow.SendResponse{ID: item.msgID}}
		}
		return
	}

	runCtx, cancel := mergeCancel(q.abortCtx, item.ctx)
	defer cancel()

	maxAttempts := 1 + q.cfg.MaxRetries
	if item.allowDrop {
		// Best-effort items (reactions) retry at most once to avoid congesting delivery.
		if maxAttempts > 2 {
			maxAttempts = 2
		}
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := runCtx.Err(); err != nil {
			lastErr = err
			if q.abortCtx.Err() != nil {
				lastErr = ErrQueueClosed
			}
			break
		}

		if err := q.waitTurn(runCtx); err != nil {
			lastErr = err
			if q.abortCtx.Err() != nil {
				lastErr = ErrQueueClosed
			}
			break
		}

		resp, err := item.fn(runCtx, item.msgID)
		if err == nil {
			if resp.ID == "" {
				resp.ID = item.msgID
			}
			q.markDelivered(item.msgID)
			q.sentCount.Add(1)
			if item.resultCh != nil {
				item.resultCh <- sendResult{resp: resp}
			}
			return
		}

		lastErr = err
		retryable, retryAfter, rateLimited := classifySendError(err)
		if rateLimited {
			q.rateLimitedCount.Add(1)
			cooldown := retryAfter
			if cooldown < q.cfg.BaseBackoff {
				cooldown = q.cfg.BaseBackoff
			}
			q.applyGlobalCooldown(cooldown)
		}

		if !retryable || attempt >= maxAttempts {
			break
		}

		q.retryCount.Add(1)
		backoff := q.computeBackoff(attempt, retryAfter)
		log.Printf("[Outbox] Gagal sementara kind=%s chat=%s id=%s (attempt %d/%d): %v; retry dalam %s",
			item.kind, item.chatJID, item.msgID, attempt, maxAttempts, err, backoff.Round(time.Millisecond))

		if err := sleepCtx(runCtx, backoff); err != nil {
			lastErr = err
			if q.abortCtx.Err() != nil {
				lastErr = ErrQueueClosed
			}
			break
		}
	}

	q.failedCount.Add(1)
	if item.resultCh != nil {
		item.resultCh <- sendResult{err: lastErr}
	}
}

func (q *Queue) waitTurn(ctx context.Context) error {
	if q.cfg.SendDelay <= 0 {
		q.paceMu.Lock()
		wait := q.rateLimitUntil.Sub(q.nowFn())
		q.paceMu.Unlock()
		if wait > 0 {
			return sleepCtx(ctx, wait)
		}
		return nil
	}

	q.paceMu.Lock()
	now := q.nowFn()
	slot := now
	if q.nextAllowedAt.After(slot) {
		slot = q.nextAllowedAt
	}
	if q.rateLimitUntil.After(slot) {
		slot = q.rateLimitUntil
	}
	q.nextAllowedAt = slot.Add(q.cfg.SendDelay + randomJitter(q.cfg.SendJitter))
	wait := slot.Sub(now)
	q.paceMu.Unlock()

	if wait <= 0 {
		return nil
	}
	return sleepCtx(ctx, wait)
}

func randomJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxJitter)+1))
	if err != nil {
		return 0
	}
	return time.Duration(n.Int64())
}

func (q *Queue) applyGlobalCooldown(d time.Duration) {
	if d <= 0 {
		return
	}
	q.paceMu.Lock()
	until := q.nowFn().Add(d)
	if until.After(q.rateLimitUntil) {
		q.rateLimitUntil = until
	}
	q.paceMu.Unlock()
}

func (q *Queue) computeBackoff(attempt int, retryAfter time.Duration) time.Duration {
	delay := q.cfg.BaseBackoff
	for i := 1; i < attempt; i++ {
		delay *= 2
		if delay >= q.cfg.MaxBackoff {
			delay = q.cfg.MaxBackoff
			break
		}
	}
	// Add up to 25% jitter to avoid synchronized retry bursts.
	if jitterRange := int64(delay / 4); jitterRange > 0 {
		if n, err := rand.Int(rand.Reader, big.NewInt(jitterRange)); err == nil {
			delay += time.Duration(n.Int64())
		}
	}
	if retryAfter > delay {
		delay = retryAfter
	}
	if q.cfg.MaxBackoff > 0 && delay > q.cfg.MaxBackoff && retryAfter == 0 {
		delay = q.cfg.MaxBackoff
	}
	return delay
}

func (q *Queue) wasDelivered(id types.MessageID) bool {
	if id == "" {
		return false
	}
	q.dedupMu.Lock()
	_, ok := q.dedupSet[id]
	q.dedupMu.Unlock()
	return ok
}

func (q *Queue) markDelivered(id types.MessageID) {
	if id == "" {
		return
	}
	q.dedupMu.Lock()
	defer q.dedupMu.Unlock()
	if _, exists := q.dedupSet[id]; exists {
		return
	}
	if evicted := q.dedupRing[q.dedupRingPos]; evicted != "" {
		delete(q.dedupSet, evicted)
	}
	q.dedupRing[q.dedupRingPos] = id
	q.dedupRingPos = (q.dedupRingPos + 1) % deliveredRingSize
	q.dedupSet[id] = struct{}{}
}

func classifySendError(err error) (retryable bool, retryAfter time.Duration, rateLimited bool) {
	if err == nil {
		return false, 0, false
	}

	var raErr RetryAfterError
	if errors.As(err, &raErr) {
		ra := raErr.RetryAfter()
		return true, ra, true
	}

	var perm permanentError
	if errors.As(err, &perm) {
		return false, 0, false
	}

	if errors.Is(err, context.Canceled) {
		return false, 0, false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true, 0, false
	}

	// Permanent whatsmeow errors: never retry.
	if errors.Is(err, whatsmeow.ErrNotLoggedIn) ||
		errors.Is(err, whatsmeow.ErrClientIsNil) ||
		errors.Is(err, whatsmeow.ErrRecipientNotOnWhatsApp) ||
		errors.Is(err, whatsmeow.ErrNoPermissionInGroup) ||
		errors.Is(err, whatsmeow.ErrRecipientADJID) ||
		errors.Is(err, whatsmeow.ErrUnknownServer) ||
		errors.Is(err, whatsmeow.ErrInvalidInlineBotID) ||
		errors.Is(err, whatsmeow.ErrBroadcastListUnsupported) {
		return false, 0, false
	}

	// Inspect structured whatsmeow IQError (status codes and optional backoff attribute).
	var iqErr *whatsmeow.IQError
	if errors.As(err, &iqErr) {
		var backoff time.Duration
		if iqErr.ErrorNode != nil {
			ag := iqErr.ErrorNode.AttrGetter()
			if sec := ag.OptionalInt("backoff"); sec > 0 {
				backoff = time.Duration(sec) * time.Second
			}
		}
		switch iqErr.Code {
		case 429, 419:
			return true, backoff, true
		case 500, 502, 503, 504, 530:
			return true, backoff, iqErr.Code == 503 || backoff > 0
		case 400, 401, 403, 404, 405, 406, 410:
			return false, 0, false
		}
	}

	// Known transient whatsmeow / transport errors.
	var discErr *whatsmeow.DisconnectedError
	if errors.As(err, &discErr) {
		return true, 0, false
	}
	if errors.Is(err, whatsmeow.ErrMessageTimedOut) ||
		errors.Is(err, whatsmeow.ErrNotConnected) ||
		errors.Is(err, whatsmeow.ErrIQTimedOut) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) {
		return true, 0, false
	}

	var netErr net.Error
	if errors.As(err, &netErr) {
		return true, 0, false
	}

	msg := err.Error()
	if m := retryAfterSecRe.FindStringSubmatch(msg); len(m) == 2 {
		if sec, parseErr := strconv.Atoi(m[1]); parseErr == nil && sec > 0 {
			retryAfter = time.Duration(sec) * time.Second
		}
	}

	if m := serverErrCodeRe.FindStringSubmatch(msg); len(m) == 2 {
		if code, parseErr := strconv.Atoi(m[1]); parseErr == nil {
			switch code {
			case 429:
				return true, retryAfter, true
			case 500, 502, 503, 504:
				return true, retryAfter, code == 503
			case 400, 401, 403, 404, 405, 406, 413, 415:
				return false, 0, false
			}
		}
	}

	lower := strings.ToLower(msg)
	if strings.Contains(lower, "rate limit") || strings.Contains(lower, "too many requests") || strings.Contains(lower, "429") {
		return true, retryAfter, true
	}
	if strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "timed out") ||
		strings.Contains(lower, "temporar") ||
		strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "disconnected") ||
		strings.Contains(lower, "not connected") ||
		strings.Contains(lower, "service unavailable") {
		return true, retryAfter, false
	}

	return false, 0, false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func mergeCancel(parentA, parentB context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parentA)
	stop := context.AfterFunc(parentB, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func FormatStats(s Stats) string {
	return fmt.Sprintf("outbox_queued=%d outbox_max=%d outbox_inflight=%d outbox_sent=%d outbox_fail=%d outbox_retries=%d outbox_dropped=%d outbox_dedup=%d outbox_ratelimited=%d",
		s.Queued, s.MaxQueue, s.InFlight, s.Sent, s.Failed, s.Retries, s.Dropped, s.Deduplicated, s.RateLimited)
}
