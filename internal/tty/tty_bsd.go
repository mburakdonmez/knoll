//go:build !linux && !windows

package tty

import "golang.org/x/sys/unix"

const (
	getTermios     = unix.TIOCGETA
	setTermios     = unix.TIOCSETA
	setTermiosDrop = unix.TIOCSETAF // also deletes the input that waits
)
