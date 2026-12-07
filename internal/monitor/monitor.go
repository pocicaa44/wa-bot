package monitor

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"sync"
	"time"

	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/outbox"
	"whatsapp-sticker-bot/internal/scheduler"
)

type Snapshot struct {
	Timestamp    time.Time
	RSSBytes     uint64
	PeakRSSBytes uint64
	HeapAlloc    uint64
	HeapInuse    uint64
	SysBytes     uint64
	NumGC        uint32
	Goroutines   int
	CPUPercent   float64
	Media        media.PoolStats
	Outbox       outbox.Stats
	Incoming     scheduler.Stats
}

type Sources struct {
	MediaStats    func() media.PoolStats
	OutboxStats   func() outbox.Stats
	IncomingStats func() scheduler.Stats
}

type Monitor struct {
	enabled  bool
	interval time.Duration
	sources  Sources
	logFn    func(format string, args ...any)

	mu         sync.Mutex
	lastWall   time.Time
	lastCPU    time.Duration
	lastCPUPct float64
	peakRSS    uint64
	peakHeap   uint64
	cancelFunc context.CancelFunc
	wg         sync.WaitGroup
}

func New(enabled bool, interval time.Duration, sources Sources) *Monitor {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	sample := readProcessSample()
	return &Monitor{
		enabled:  enabled,
		interval: interval,
		sources:  sources,
		logFn:    log.Printf,
		lastWall: time.Now(),
		lastCPU:  sample.CPUTime,
		peakRSS:  sample.PeakRSSBytes,
	}
}

func (m *Monitor) Capture() Snapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	proc := readProcessSample()
	now := time.Now()

	m.mu.Lock()
	cpuPct := m.lastCPUPct
	if !m.lastWall.IsZero() && proc.CPUTime >= m.lastCPU {
		wallDelta := now.Sub(m.lastWall)
		if wallDelta >= 50*time.Millisecond {
			cpuPct = (float64(proc.CPUTime-m.lastCPU) / float64(wallDelta)) * 100.0
			m.lastCPUPct = cpuPct
			m.lastWall = now
			m.lastCPU = proc.CPUTime
		}
	} else {
		m.lastWall = now
		m.lastCPU = proc.CPUTime
	}

	rss := proc.RSSBytes
	if rss == 0 {
		rss = ms.Sys
	}
	peakRSS := proc.PeakRSSBytes
	if rss > peakRSS {
		peakRSS = rss
	}
	if peakRSS > m.peakRSS {
		m.peakRSS = peakRSS
	} else {
		peakRSS = m.peakRSS
	}
	if ms.HeapAlloc > m.peakHeap {
		m.peakHeap = ms.HeapAlloc
	}
	m.mu.Unlock()

	snap := Snapshot{
		Timestamp:    now,
		RSSBytes:     rss,
		PeakRSSBytes: peakRSS,
		HeapAlloc:    ms.HeapAlloc,
		HeapInuse:    ms.HeapInuse,
		SysBytes:     ms.Sys,
		NumGC:        ms.NumGC,
		Goroutines:   runtime.NumGoroutine(),
		CPUPercent:   cpuPct,
	}
	if m.sources.MediaStats != nil {
		snap.Media = m.sources.MediaStats()
	}
	if m.sources.OutboxStats != nil {
		snap.Outbox = m.sources.OutboxStats()
	}
	if m.sources.IncomingStats != nil {
		snap.Incoming = m.sources.IncomingStats()
	}
	return snap
}

func FormatSnapshot(s Snapshot) string {
	return fmt.Sprintf(
		"[Resource] rss_mb=%.2f peak_rss_mb=%.2f heap_mb=%.2f heap_inuse_mb=%.2f sys_mb=%.2f gc=%d cpu_pct=%.1f goroutines=%d in_active=%d in_queued=%d in_dropped=%d media_workers=%d media_active=%d media_queued=%d media_peak=%d media_done=%d media_fail=%d media_rej=%d %s",
		bytesToMB(s.RSSBytes),
		bytesToMB(s.PeakRSSBytes),
		bytesToMB(s.HeapAlloc),
		bytesToMB(s.HeapInuse),
		bytesToMB(s.SysBytes),
		s.NumGC,
		s.CPUPercent,
		s.Goroutines,
		s.Incoming.Active,
		s.Incoming.Queued,
		s.Incoming.Dropped,
		s.Media.Workers,
		s.Media.Active,
		s.Media.Queued,
		s.Media.PeakActive,
		s.Media.Completed,
		s.Media.Failed,
		s.Media.Rejected,
		outbox.FormatStats(s.Outbox),
	)
}

func (m *Monitor) LogNow() Snapshot {
	snap := m.Capture()
	if m.enabled && m.logFn != nil {
		m.logFn("%s", FormatSnapshot(snap))
	}
	return snap
}

func (m *Monitor) LogMediaOp(op media.OpMetrics) {
	if !m.enabled || m.logFn == nil {
		return
	}
	snap := m.Capture()
	status := "ok"
	if op.Err != nil {
		status = "err"
	}
	var ffmpegCPUPct float64
	if op.Duration > 0 && op.FFmpegCPUTime > 0 {
		ffmpegCPUPct = (float64(op.FFmpegCPUTime) / float64(op.Duration)) * 100.0
	}
	m.logFn(
		"[MediaDiag] op=%s status=%s dur_ms=%d in_bytes=%d out_bytes=%d rss_mb=%.2f peak_rss_mb=%.2f heap_mb=%.2f go_cpu_pct=%.1f ffmpeg_cpu_ms=%d ffmpeg_cpu_pct=%.1f ffmpeg_peak_rss_mb=%.2f media_active=%d media_queued=%d",
		op.Operation,
		status,
		op.Duration.Milliseconds(),
		op.InBytes,
		op.OutBytes,
		bytesToMB(snap.RSSBytes),
		bytesToMB(snap.PeakRSSBytes),
		bytesToMB(snap.HeapAlloc),
		snap.CPUPercent,
		op.FFmpegCPUTime.Milliseconds(),
		ffmpegCPUPct,
		bytesToMB(op.FFmpegPeakRSSBytes),
		snap.Media.Active,
		snap.Media.Queued,
	)
}

func (m *Monitor) Start(parent context.Context) {
	if !m.enabled {
		return
	}
	m.Stop()
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	m.cancelFunc = cancel
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.LogNow()
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.LogNow()
			}
		}
	}()
}

func (m *Monitor) Stop() {
	m.mu.Lock()
	cancel := m.cancelFunc
	m.cancelFunc = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func bytesToMB(b uint64) float64 {
	return float64(b) / (1024 * 1024)
}
