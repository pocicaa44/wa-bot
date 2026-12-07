package scheduler

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSchedulerFIFOPerJIDAndBoundedConcurrency(t *testing.T) {
	var current atomic.Int32
	var maxSeen atomic.Int32

	var mu sync.Mutex
	order := make(map[string][]int)

	s := New[int](2, func(jid string, item int) {
		c := current.Add(1)
		for {
			prev := maxSeen.Load()
			if c <= prev || maxSeen.CompareAndSwap(prev, c) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		mu.Lock()
		order[jid] = append(order[jid], item)
		mu.Unlock()
		current.Add(-1)
	})

	for i := 1; i <= 4; i++ {
		s.Enqueue("a@lid", i)
		s.Enqueue("b@lid", i)
		s.Enqueue("c@lid", i)
	}
	s.Wait()

	if maxSeen.Load() > 2 {
		t.Fatalf("expected max concurrency <= 2, got %d", maxSeen.Load())
	}

	for _, jid := range []string{"a@lid", "b@lid", "c@lid"} {
		got := order[jid]
		if len(got) != 4 {
			t.Fatalf("jid %s expected 4 items, got %d", jid, len(got))
		}
		for idx, want := range []int{1, 2, 3, 4} {
			if got[idx] != want {
				t.Fatalf("jid %s out of order at %d: got %v", jid, idx, got)
			}
		}
	}
}

func TestSchedulerRecoversFromPanic(t *testing.T) {
	var ranAfterPanic atomic.Bool
	s := New[int](2, func(jid string, item int) {
		if item == 1 {
			panic("boom")
		}
		ranAfterPanic.Store(true)
	})

	s.Enqueue("x@lid", 1)
	s.Enqueue("x@lid", 2)
	s.Wait()

	if !ranAfterPanic.Load() {
		t.Fatal("expected subsequent item to execute after panic")
	}
}

func TestSchedulerBoundedOverloadAndRecovery(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	s := NewBounded[int](1, 2, func(jid string, item int) {
		if item == 1 {
			started <- struct{}{}
			<-release
		}
	})

	if !s.Enqueue("a@lid", 1) {
		t.Fatal("expected item 1 enqueue")
	}
	<-started
	if !s.Enqueue("a@lid", 2) || !s.Enqueue("b@lid", 3) {
		t.Fatal("expected items 2 and 3 to fit in bounded queue")
	}
	if s.Enqueue("c@lid", 4) {
		t.Fatal("expected item 4 to be dropped when queue is full")
	}
	if st := s.Stats(); st.Dropped != 1 {
		t.Fatalf("expected 1 dropped item, got %+v", st)
	}

	close(release)
	s.Wait()

	if !s.Enqueue("c@lid", 5) {
		t.Fatal("expected recovery after queue drained")
	}
	s.Wait()
	s.Close()
	if s.Enqueue("c@lid", 6) {
		t.Fatal("expected Enqueue to return false after Close")
	}
}
