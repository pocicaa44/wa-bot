//go:build !linux && !windows

package monitor

import "time"

type procSample struct {
	RSSBytes     uint64
	PeakRSSBytes uint64
	CPUTime      time.Duration
}

func readProcessSample() procSample {
	return procSample{}
}
