//go:build linux

package monitor

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type procSample struct {
	RSSBytes     uint64
	PeakRSSBytes uint64
	CPUTime      time.Duration
}

func readProcessSample() procSample {
	var out procSample

	if f, err := os.Open("/proc/self/status"); err == nil {
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "VmRSS:") {
				out.RSSBytes = parseProcKB(line)
			} else if strings.HasPrefix(line, "VmHWM:") {
				out.PeakRSSBytes = parseProcKB(line)
			}
		}
		_ = f.Close()
	}

	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil {
		user := time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond
		sys := time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
		out.CPUTime = user + sys
		if out.PeakRSSBytes == 0 && ru.Maxrss > 0 {
			out.PeakRSSBytes = uint64(ru.Maxrss) * 1024
		}
	}

	return out
}

func parseProcKB(line string) uint64 {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	v, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return v * 1024
}
