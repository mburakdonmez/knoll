package hostinfo

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	getSystemTimes          = kernel32.NewProc("GetSystemTimes")
	getTickCount64          = kernel32.NewProc("GetTickCount64")
	k32GetProcessMemoryInfo = kernel32.NewProc("K32GetProcessMemoryInfo")
)

func filetime(f windows.Filetime) float64 {
	return float64(uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime))
}

// readOS: Windows has no load average and Knoll does not read its
// network counters.
func readOS() Usage {
	var u Usage
	var idle, kernel, user windows.Filetime
	if r, _, _ := getSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); r != 0 {
		total := filetime(kernel) + filetime(user) // kernel time includes the idle time
		u.CPUBusy, u.CPUTotal, u.CPUOK = total-filetime(idle), total, true
	}
	m := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r != 0 {
		u.MemTotal, u.MemAvailable = int64(m.TotalPhys), int64(m.AvailPhys)
	}
	if ms, _, _ := getTickCount64.Call(); ms != 0 {
		u.Uptime = time.Duration(ms) * time.Millisecond
	}
	return u
}

// processMemoryCounters is PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func selfOS() Process {
	var p Process
	h := windows.CurrentProcess()
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
		p.CPU = time.Duration((filetime(kernel) + filetime(user)) * 100)
	}
	c := processMemoryCounters{CB: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	if r, _, _ := k32GetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&c)), uintptr(c.CB)); r != 0 {
		p.RSS = int64(c.WorkingSetSize)
	} else {
		p.RSS = goMemory()
	}
	return p
}
