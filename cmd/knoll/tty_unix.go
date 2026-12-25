//go:build !windows

package main

import "time"

const hiddenLineEnd = '\n'

// signalDelay is how long a signal can come after the end of the read that it ended. Here a signal does not end a read.
var signalDelay time.Duration
