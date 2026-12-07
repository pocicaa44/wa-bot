package ratelimit

import (
	"testing"
	"time"
)

func TestSlidingWindowLimiter(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lim := New(3, time.Minute)
	lim.nowFn = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !lim.Allow() {
			t.Fatalf("expected call %d to be allowed", i+1)
		}
		now = now.Add(5 * time.Second)
	}

	if lim.Allow() {
		t.Fatal("expected 4th call within window to be rejected")
	}

	// Advance past first timestamp + 1 minute
	now = time.Unix(1700000000, 0).Add(61 * time.Second)
	if !lim.Allow() {
		t.Fatal("expected call after window slide to be allowed")
	}
}
