package main

import (
	"os"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	readTermios  = unix.TIOCGETA
	writeTermios = unix.TIOCSETA
	unreadBytes  = 0x4004667f // FIONREAD
)

// openPTY opens a pseudo terminal: the side of the user, and the side of the command.
func openPTY(t *testing.T) (user, command *os.File) {
	t.Helper()
	user = openTTY(t, "/dev/ptmx")
	var name [128]byte // the size that TIOCPTYGNAME has
	for _, req := range []uintptr{unix.TIOCPTYGRANT, unix.TIOCPTYUNLK, unix.TIOCPTYGNAME} {
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, user.Fd(), req, uintptr(unsafe.Pointer(&name[0]))); errno != 0 {
			t.Fatal(errno)
		}
	}
	return user, openTTY(t, unix.ByteSliceToString(name[:]))
}
