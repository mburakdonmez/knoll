//go:build !darwin && !linux && !windows

package hostinfo

func readOS() Usage { return Usage{MemTotal: int64(memoryBytes())} }

func selfOS() Process { return Process{RSS: goMemory()} }
