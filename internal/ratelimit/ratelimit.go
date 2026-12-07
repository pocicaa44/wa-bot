package ratelimit

import (
	"sync"
	"time"
)

type Limiter struct {
	mu         sync.Mutex
	maxPerWin  int
	window     time.Duration
	timestamps []time.Time
	nowFn      func() time.Time
}

func New(maxPerWindow int, window time.Duration) *Limiter {
	if maxPerWindow <= 0 {
		maxPerWindow = 20
	}
	if window <= 0 {
		window = time.Minute
	}
	return &Limiter{
		maxPerWin: maxPerWindow,
		window:    window,
		nowFn:     time.Now,
	}
}

func (l *Limiter) Allow() bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	cutoff := now.Add(-l.window)

	idx := 0
	for idx < len(l.timestamps) && !l.timestamps[idx].After(cutoff) {
		idx++
	}
	if idx > 0 {
		l.timestamps = append(l.timestamps[:0], l.timestamps[idx:]...)
	}

	if len(l.timestamps) >= l.maxPerWin {
		return false
	}
	l.timestamps = append(l.timestamps, now)
	return true
}
