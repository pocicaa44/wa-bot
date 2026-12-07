package monitor

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/outbox"
	"whatsapp-sticker-bot/internal/scheduler"
)

func TestMonitorCapturesRSSCPUAndStructuredLogs(t *testing.T) {
	var mu sync.Mutex
	var lines []string

	m := New(true, 20*time.Millisecond, Sources{
		MediaStats:    func() media.PoolStats { return media.PoolStats{Workers: 1, Active: 1, Completed: 3} },
		OutboxStats:   func() outbox.Stats { return outbox.Stats{MaxQueue: 100, Sent: 7, Retries: 1} },
		IncomingStats: func() scheduler.Stats { return scheduler.Stats{Active: 2, Queued: 1} },
	})
	m.logFn = func(format string, args ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	snap := m.LogNow()
	if snap.RSSBytes == 0 || snap.PeakRSSBytes == 0 || snap.HeapAlloc == 0 || snap.Goroutines == 0 {
		t.Fatalf("expected non-zero resource metrics: %+v", snap)
	}

	m.LogMediaOp(media.OpMetrics{
		Operation: "video_sticker",
		Duration:  120 * time.Millisecond,
		InBytes:   50_000,
		OutBytes:  18_000,
	})

	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	time.Sleep(55 * time.Millisecond)
	cancel()
	m.Stop()

	mu.Lock()
	defer mu.Unlock()
	if len(lines) < 3 {
		t.Fatalf("expected >= 3 monitor log lines, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "[Resource]") || !strings.Contains(lines[0], "rss_mb=") || !strings.Contains(lines[0], "outbox_sent=7") {
		t.Fatalf("unexpected resource log format: %s", lines[0])
	}
	if !strings.Contains(lines[1], "[MediaDiag]") || !strings.Contains(lines[1], "op=video_sticker") {
		t.Fatalf("unexpected media diag log format: %s", lines[1])
	}
}
