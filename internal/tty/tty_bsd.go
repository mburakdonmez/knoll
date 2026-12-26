//go:build !linux && !windows

package tty

import "golang.org/x/sys/unix"

const (
	getTermios     = unix.TIOCGETA
	setTermios     = unix.TIOCSETA
	setTermiosDrop = unix.TIOCSETAF // also deletes the input that waits
)

func dropInput(fd int) error { return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, unix.TCIFLUSH) }

// startOutput is tcflow(TCOON).
func startOutput(fd int) error { return unix.IoctlSetInt(fd, unix.TIOCSTART, 0) }
