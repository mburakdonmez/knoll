package main

import (
	"time"

	"golang.org/x/sys/windows"
)

// hiddenLineEnd is Enter: without line input, the console sends no line feed.
const hiddenLineEnd = '\r'

// signalDelay is how long a signal can come after the end of the read that it ended.
var signalDelay = time.Second

// hideInput stops the echo of the console fd. show puts back the state from before.
func hideInput(fd int) (show func(), err error) {
	var old uint32
	if err := windows.GetConsoleMode(windows.Handle(fd), &old); err != nil {
		return nil, err
	}
	// No line input, as in x/term: the length of the value has no limit then.
	hidden := old&^(windows.ENABLE_ECHO_INPUT|windows.ENABLE_LINE_INPUT) | windows.ENABLE_PROCESSED_INPUT
	if err := windows.SetConsoleMode(windows.Handle(fd), hidden); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(windows.Handle(fd), old) }, nil
}
