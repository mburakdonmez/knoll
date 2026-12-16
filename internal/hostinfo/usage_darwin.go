package hostinfo

import (
	"encoding/binary"
	"time"

	"golang.org/x/sys/unix"
)

// readOS: macOS gives the CPU use of the machine only through Mach calls,
// which need cgo, so CPUOK stays false.
func readOS() Usage {
	var u Usage
	u.MemTotal = int64(memoryBytes())
	u.MemAvailable = darwinAvailable()
	if raw, err := unix.SysctlRaw("vm.loadavg"); err == nil {
		u.Load1, u.Load5, u.Load15, u.LoadOK = parseDarwinLoad(raw)
	}
	if tv, err := unix.SysctlTimeval("kern.boottime"); err == nil {
		u.Uptime = time.Since(time.Unix(tv.Unix()))
	}
	return u
}

// darwinAvailable is the memory macOS can give without swapping: free,
// speculative, purgeable and file-backed pages.
func darwinAvailable() int64 {
	page, ok := sysctlInt("hw.pagesize")
	if !ok {
		return 0
	}
	var pages int64
	for _, name := range []string{"vm.page_free_count", "vm.page_speculative_count", "vm.page_purgeable_count", "vm.page_pageable_external_count"} {
		n, ok := sysctlInt(name)
		if !ok {
			return 0
		}
		pages += n
	}
	return pages * page
}

// sysctlInt reads an integer sysctl of 4 or 8 bytes.
func sysctlInt(name string) (int64, bool) {
	raw, err := unix.SysctlRaw(name)
	if err != nil {
		return 0, false
	}
	switch len(raw) {
	case 4:
		return int64(binary.LittleEndian.Uint32(raw)), true
	case 8:
		return int64(binary.LittleEndian.Uint64(raw)), true
	}
	return 0, false
}

// parseDarwinLoad reads struct loadavg: three uint32 values scaled by the
// long fscale at offset 16.
func parseDarwinLoad(raw []byte) (l1, l5, l15 float64, ok bool) {
	if len(raw) < 24 {
		return 0, 0, 0, false
	}
	scale := float64(binary.LittleEndian.Uint64(raw[16:24]))
	if scale == 0 {
		return 0, 0, 0, false
	}
	v := func(i int) float64 { return float64(binary.LittleEndian.Uint32(raw[i*4:])) / scale }
	return v(0), v(1), v(2), true
}

func selfOS() Process {
	var p Process
	var ru unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &ru) == nil {
		p.CPU = time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
	}
	p.RSS = goMemory()
	return p
}
