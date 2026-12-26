// Package tty keeps the state of a terminal while a program asks a question there.
package tty

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

// State is the state of a console.
type State struct {
	console windows.Handle
	mode    uint32
}

// WaitForeground does nothing: Windows has no background jobs that stop.
func WaitForeground(io.Reader) error { return nil }

// Save takes the state of the console in. Another input is an error.
func Save(in io.Reader) (*State, error) {
	f, ok := in.(*os.File)
	if !ok {
		return nil, errors.New("the input is not a console")
	}
	s := &State{console: windows.Handle(f.Fd())}
	if err := windows.GetConsoleMode(s.console, &s.mode); err != nil {
		return nil, err
	}
	return s, nil
}

// HiddenLineEnd ends a line after HideInput: without line input, Enter sends no line feed.
const HiddenLineEnd = '\r'

// HideInput stops the echo of the console.
func (s *State) HideInput() error {
	// No line input, as in x/term: the length of the value has no limit then.
	hidden := s.mode&^(windows.ENABLE_ECHO_INPUT|windows.ENABLE_LINE_INPUT) | windows.ENABLE_PROCESSED_INPUT
	return windows.SetConsoleMode(s.console, hidden)
}

// DropInput deletes the input that waits in the console in. It does not change the state.
func DropInput(in io.Reader) {
	if f, ok := in.(*os.File); ok {
		_ = windows.FlushConsoleInputBuffer(windows.Handle(f.Fd()))
	}
}

// Restore puts the state back. With drop, it first deletes the input that waits in the console, so that it does not
// go to the shell. A nil State has no console and does nothing.
func (s *State) Restore(drop bool) {
	if s == nil {
		return
	}
	if drop {
		_ = windows.FlushConsoleInputBuffer(s.console)
	}
	_ = windows.SetConsoleMode(s.console, s.mode)
}
