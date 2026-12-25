//go:build !windows

package main

import (
	"time"

	"golang.org/x/sys/unix"
)

const hiddenLineEnd = '\n'

// signalDelay is how long a signal can come after the end of the read that it ended. Here a signal does not end a read.
var signalDelay time.Duration

// hideInput stops the echo of the terminal fd. show puts back the state from before.
func hideInput(fd int) (show func(), err error) {
	old, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	hidden := *old
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(fd, setTermios, &hidden); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, setTermios, old) }, nil
}
