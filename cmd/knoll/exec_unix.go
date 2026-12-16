//go:build !windows

package main

import (
	"os"
	"syscall"

	"github.com/mburakdonmez/knoll/internal/update"
)

// execLaunch replaces this process with l: same pid, terminal and environment.
func execLaunch(l update.Launch) error {
	return syscall.Exec(l.Path, append([]string{l.Path}, l.Args...), os.Environ())
}
