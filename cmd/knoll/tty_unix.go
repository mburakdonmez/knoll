//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

// notifyResume sends to c when this process goes on after a stop, for example with fg after Ctrl-Z.
func notifyResume(c chan<- os.Signal) { signal.Notify(c, syscall.SIGCONT) }

// signalDelay is how long a signal can come after the end of the read that it ended. Here a signal does not end a read.
var signalDelay time.Duration
