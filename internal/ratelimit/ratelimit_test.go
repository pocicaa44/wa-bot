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

func TestAllowNoticeCooldownPerKey(t *testing.T) {
	now := time.Unix(1700000000, 0)
	lim := New(5, time.Minute)
	lim.nowFn = func() time.Time { return now }

	if !lim.AllowNotice("a@lid", 30*time.Second) {
		t.Fatal("expected first notice for a@lid to be allowed")
	}
	if lim.AllowNotice("a@lid", 30*time.Second) {
		t.Fatal("expected duplicate notice for a@lid within cooldown to be suppressed")
	}
	if !lim.AllowNotice("b@lid", 30*time.Second) {
		t.Fatal("expected first notice for b@lid to be independent")
	}
	now = now.Add(31 * time.Second)
	if !lim.AllowNotice("a@lid", 30*time.Second) {
		t.Fatal("expected notice for a@lid after cooldown to be allowed")
	}
}
