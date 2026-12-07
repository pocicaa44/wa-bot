package media

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

var (
	ErrMediaQueueFull  = NewUserError("Antrean media sedang penuh. Coba lagi sebentar.")
	ErrMediaPoolClosed = errors.New("media worker pool closed")
)

type PoolStats struct {
	Workers    int
	MaxQueue   int
	Active     int
	Queued     int
	PeakActive int
	Completed  uint64
	Failed     uint64
	Rejected   uint64
}

type mediaJob struct {
	ctx  context.Context
	fn   func(context.Context) error
	done chan error
}

// WorkerPool runs media-processing jobs with bounded concurrency and bounded queue capacity.
type WorkerPool struct {
	workers  int
	maxQueue int
	jobs     chan mediaJob

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu         sync.RWMutex
	closed     bool
	wg         sync.WaitGroup
	active     atomic.Int64
	queued     atomic.Int64
	peakActive atomic.Int64
	completed  atomic.Uint64
	failed     atomic.Uint64
	rejected   atomic.Uint64
}

func NewWorkerPool(workers, maxQueue int) *WorkerPool {
	if workers <= 0 {
		workers = 1
	}
	if maxQueue <= 0 {
		maxQueue = 16
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	p := &WorkerPool{
		workers:    workers,
		maxQueue:   maxQueue,
		jobs:       make(chan mediaJob, maxQueue),
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}
	p.wg.Add(workers)
	for i := 0; i < workers; i++ {
		go p.workerLoop()
	}
	return p
}

func (p *WorkerPool) Submit(ctx context.Context, fn func(context.Context) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	job := mediaJob{
		ctx:  ctx,
		fn:   fn,
		done: make(chan error, 1),
	}

	p.mu.RLock()
	if p.closed {
		p.mu.RUnlock()
		return ErrMediaPoolClosed
	}
	select {
	case p.jobs <- job:
		p.queued.Add(1)
	default:
		p.mu.RUnlock()
		p.rejected.Add(1)
		return ErrMediaQueueFull
	}
	p.mu.RUnlock()

	select {
	case err := <-job.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-p.baseCtx.Done():
		return ErrMediaPoolClosed
	}
}

func (p *WorkerPool) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.baseCancel()
	close(p.jobs)
	p.mu.Unlock()

	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(done)
	}()

	if ctx == nil {
		<-done
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *WorkerPool) Stats() PoolStats {
	return PoolStats{
		Workers:    p.workers,
		MaxQueue:   p.maxQueue,
		Active:     int(p.active.Load()),
		Queued:     int(p.queued.Load()),
		PeakActive: int(p.peakActive.Load()),
		Completed:  p.completed.Load(),
		Failed:     p.failed.Load(),
		Rejected:   p.rejected.Load(),
	}
}

func (p *WorkerPool) workerLoop() {
	defer p.wg.Done()
	for job := range p.jobs {
		p.queued.Add(-1)

		if p.baseCtx.Err() != nil {
			job.done <- ErrMediaPoolClosed
			continue
		}
		if err := job.ctx.Err(); err != nil {
			job.done <- err
			continue
		}

		cur := p.active.Add(1)
		for {
			prev := p.peakActive.Load()
			if cur <= prev || p.peakActive.CompareAndSwap(prev, cur) {
				break
			}
		}

		runCtx, cancel := mergeCancel(p.baseCtx, job.ctx)
		err := job.fn(runCtx)
		cancel()

		p.active.Add(-1)
		if err != nil {
			p.failed.Add(1)
		} else {
			p.completed.Add(1)
		}
		job.done <- err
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
