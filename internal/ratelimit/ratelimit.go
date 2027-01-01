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
	noticeAt   map[string]time.Time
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
		noticeAt:  make(map[string]time.Time),
		nowFn:     time.Now,
	}
}

// AllowNotice returns true at most once per key within cooldown, preventing spammy error reply loops.
func (l *Limiter) AllowNotice(key string, cooldown time.Duration) bool {
	if key == "" || cooldown <= 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	if l.noticeAt == nil {
		l.noticeAt = make(map[string]time.Time)
	}
	if last, ok := l.noticeAt[key]; ok && now.Sub(last) < cooldown {
		return false
	}
	if len(l.noticeAt) >= 256 {
		for k, t := range l.noticeAt {
			if now.Sub(t) >= cooldown {
				delete(l.noticeAt, k)
			}
		}
	}
	l.noticeAt[key] = now
	return true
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
