package tty

import "golang.org/x/sys/unix"

const (
	getTermios     = unix.TCGETS
	setTermios     = unix.TCSETS
	setTermiosDrop = unix.TCSETSF // also deletes the input that waits
)

func dropInput(fd int) error { return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }

// startOutput is tcflow(TCOON).
func startOutput(fd int) error { return unix.IoctlSetInt(fd, unix.TCXONC, unix.TCOON) }
