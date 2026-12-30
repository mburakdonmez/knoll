package main

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	readTermios  = unix.TCGETS
	writeTermios = unix.TCSETS
	unreadBytes  = unix.TIOCINQ
)

// openPTY opens a pseudo terminal: the side of the user, and the side of the command.
func openPTY(t *testing.T) (user, command *os.File) {
	t.Helper()
	user = openTTY(t, "/dev/ptmx")
	if err := unix.IoctlSetPointerInt(int(user.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetUint32(int(user.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return user, openTTY(t, "/dev/pts/"+strconv.FormatUint(uint64(n), 10))
}
