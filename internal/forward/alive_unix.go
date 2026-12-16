//go:build !windows

package forward

import (
	"errors"
	"syscall"
)

// processAlive reports whether process pid runs (EPERM: it runs as another user).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
