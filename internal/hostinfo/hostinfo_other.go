//go:build !darwin && !linux && !windows

package hostinfo

func diskBytes(string) (free, total uint64) { return 0, 0 }
func memoryBytes() uint64                   { return 0 }
