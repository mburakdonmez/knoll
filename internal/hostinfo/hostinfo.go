// Package hostinfo reads the capacity of this machine: CPUs, memory and free disk.
package hostinfo

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Capacity of this machine. DiskFreeMB is the free space for the user at
// path, or at its nearest existing parent. A value the OS does not give is 0.
func Capacity(path string) model.Capacity {
	return model.Capacity{
		CPUs:       runtime.NumCPU(),
		MemoryMB:   int(memoryBytes() >> 20),
		DiskFreeMB: int(DiskFree(path) >> 20),
	}
}

// DiskFree is the free space in bytes for the user at path, or at its
// nearest existing parent; 0 when unknown.
func DiskFree(path string) uint64 {
	free, _ := DiskBytes(path)
	return free
}

// DiskBytes is the bytes free for the user and the size of the file system
// at path, or at its nearest existing parent, in bytes; 0 when unknown.
func DiskBytes(path string) (free, total uint64) {
	p := path
	for p != "" {
		if _, err := os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	return diskBytes(p)
}
