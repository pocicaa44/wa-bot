//go:build !linux

package media

import "os"

func childPeakRSSBytes(_ *os.ProcessState) uint64 {
	return 0
}
