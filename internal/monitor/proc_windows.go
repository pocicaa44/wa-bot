//go:build windows

package monitor

import (
	"syscall"
	"time"
	"unsafe"
)

type procSample struct {
	RSSBytes     uint64
	PeakRSSBytes uint64
	CPUTime      time.Duration
}

type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

var (
	modKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procK32GetProcessMemInfo = modKernel32.NewProc("K32GetProcessMemoryInfo")
)

func readProcessSample() procSample {
	var out procSample
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return out
	}

	var pmc processMemoryCounters
	pmc.cb = uint32(unsafe.Sizeof(pmc))
	if r1, _, _ := procK32GetProcessMemInfo.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(&pmc)),
		uintptr(pmc.cb),
	); r1 != 0 {
		out.RSSBytes = uint64(pmc.workingSetSize)
		out.PeakRSSBytes = uint64(pmc.peakWorkingSetSize)
	}

	var creation, exit, kernel, user syscall.Filetime
	if err := syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user); err == nil {
		// Windows FILETIME is in 100-nanosecond intervals.
		out.CPUTime = time.Duration(filetimeToInt64(kernel)+filetimeToInt64(user)) * 100 * time.Nanosecond
	}
	return out
}

func filetimeToInt64(ft syscall.Filetime) int64 {
	return (int64(ft.HighDateTime) << 32) | int64(ft.LowDateTime)
}
