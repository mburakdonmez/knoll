package tty

import "golang.org/x/sys/unix"

const (
	getTermios     = unix.TCGETS
	setTermios     = unix.TCSETS
	setTermiosDrop = unix.TCSETSF // also deletes the input that waits
)
