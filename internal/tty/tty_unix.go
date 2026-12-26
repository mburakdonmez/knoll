//go:build !windows

// Package tty keeps the state of a terminal while a program asks a question there.
package tty

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// State is the state of a terminal.
type State struct {
	fd      int
	termios unix.Termios
}

// WaitForeground stops a background job until fg. Before fg, the terminal has the state that the shell needs, for example
// for its line editor. On macOS, fg and each other signal give EINTR: call it again.
func WaitForeground(in io.Reader) error {
	if f, ok := in.(*os.File); ok {
		// This call changes nothing here, but the kernel stops a background job at it.
		if err := startOutput(int(f.Fd())); errors.Is(err, unix.EINTR) {
			return err
		}
	}
	return nil
}

// Save takes the state of the terminal in. Another input is an error.
func Save(in io.Reader) (*State, error) {
	f, ok := in.(*os.File)
	if !ok {
		return nil, errors.New("the input is not a terminal")
	}
	fd := int(f.Fd())
	t, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	return &State{fd, *t}, nil
}

// HiddenLineEnd ends a line after HideInput.
const HiddenLineEnd = '\n'

// HideInput stops the echo of the terminal.
func (s *State) HideInput() error {
	hidden := s.termios
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	return unix.IoctlSetTermios(s.fd, setTermios, &hidden)
}

// DropInput deletes the input that waits in the terminal in. It does not change the state.
func DropInput(in io.Reader) {
	if f, ok := in.(*os.File); ok {
		_ = dropInput(int(f.Fd()))
	}
}

// Restore puts the state back. With drop, the same step deletes the input that waits in the terminal, so that it does
// not go to the shell. A nil State has no terminal and does nothing.
func (s *State) Restore(drop bool) {
	if s == nil {
		return
	}
	var req uint = setTermios
	if drop {
		req = setTermiosDrop
	}
	_ = unix.IoctlSetTermios(s.fd, req, &s.termios)
}
