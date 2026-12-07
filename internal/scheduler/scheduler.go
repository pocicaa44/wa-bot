package scheduler

import (
	"log"
	"sync"
)

const defaultMaxQueueSize = 128

type Stats struct {
	Active  int
	Queued  int
	Dropped uint64
}

type Scheduler[T any] struct {
	mu            sync.Mutex
	maxConcurrent int
	maxQueueSize  int
	handler       func(jid string, item T)

	queues        map[string][]T
	activeJIDs    map[string]struct{}
	pendingSet    map[string]struct{}
	pendingQueue  []string
	activeWorkers int
	queuedTotal   int
	droppedTotal  uint64
	closed        bool
	wg            sync.WaitGroup
}

func New[T any](maxConcurrent int, handler func(jid string, item T)) *Scheduler[T] {
	return NewBounded[T](maxConcurrent, defaultMaxQueueSize, handler)
}

func NewBounded[T any](maxConcurrent, maxQueueSize int, handler func(jid string, item T)) *Scheduler[T] {
	if maxConcurrent <= 0 {
		maxConcurrent = 4
	}
	if maxQueueSize <= 0 {
		maxQueueSize = defaultMaxQueueSize
	}
	return &Scheduler[T]{
		maxConcurrent: maxConcurrent,
		maxQueueSize:  maxQueueSize,
		handler:       handler,
		queues:        make(map[string][]T),
		activeJIDs:    make(map[string]struct{}),
		pendingSet:    make(map[string]struct{}),
	}
}

func (s *Scheduler[T]) Enqueue(jid string, item T) bool {
	if jid == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return false
	}
	if s.queuedTotal >= s.maxQueueSize {
		s.droppedTotal++
		log.Printf("[Queue] Incoming queue penuh (%d/%d). Pesan untuk %s diabaikan.", s.queuedTotal, s.maxQueueSize, jid)
		return false
	}

	s.queues[jid] = append(s.queues[jid], item)
	s.queuedTotal++
	_, active := s.activeJIDs[jid]
	_, pending := s.pendingSet[jid]
	if !active && !pending {
		s.pendingSet[jid] = struct{}{}
		s.pendingQueue = append(s.pendingQueue, jid)
	}
	s.drainLocked()
	return true
}

// Close stops accepting new items, clears unstarted pending items, and allows active workers to finish.
func (s *Scheduler[T]) Close() {
	s.mu.Lock()
	s.closed = true
	s.queues = make(map[string][]T)
	s.pendingQueue = nil
	s.pendingSet = make(map[string]struct{})
	s.queuedTotal = 0
	s.mu.Unlock()
}

func (s *Scheduler[T]) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{
		Active:  s.activeWorkers,
		Queued:  s.queuedTotal,
		Dropped: s.droppedTotal,
	}
}

func (s *Scheduler[T]) Wait() {
	s.wg.Wait()
}

func (s *Scheduler[T]) drainLocked() {
	for s.activeWorkers < s.maxConcurrent && len(s.pendingQueue) > 0 {
		jid := s.pendingQueue[0]
		s.pendingQueue[0] = ""
		s.pendingQueue = s.pendingQueue[1:]
		if len(s.pendingQueue) == 0 {
			s.pendingQueue = nil
		}
		delete(s.pendingSet, jid)

		if _, active := s.activeJIDs[jid]; active {
			continue
		}
		s.activeJIDs[jid] = struct{}{}
		s.activeWorkers++
		s.wg.Add(1)
		go s.processJID(jid)
	}
}

func (s *Scheduler[T]) processJID(jid string) {
	defer func() {
		s.mu.Lock()
		if len(s.queues[jid]) == 0 {
			delete(s.queues, jid)
		} else if !s.closed {
			if _, pending := s.pendingSet[jid]; !pending {
				s.pendingSet[jid] = struct{}{}
				s.pendingQueue = append(s.pendingQueue, jid)
			}
		}
		delete(s.activeJIDs, jid)
		s.activeWorkers--
		if !s.closed {
			s.drainLocked()
		}
		s.mu.Unlock()
		s.wg.Done()
	}()

	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		q := s.queues[jid]
		if len(q) == 0 {
			delete(s.queues, jid)
			s.mu.Unlock()
			return
		}
		var zero T
		item := q[0]
		q[0] = zero
		q = q[1:]
		if len(q) == 0 {
			delete(s.queues, jid)
		} else {
			s.queues[jid] = q
		}
		s.queuedTotal--
		s.mu.Unlock()

		s.safeInvoke(jid, item)
	}
}

func (s *Scheduler[T]) safeInvoke(jid string, item T) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[Queue] Panic handling message for %s: %v", jid, r)
		}
	}()
	s.handler(jid, item)
}
