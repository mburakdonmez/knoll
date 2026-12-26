package main

import (
	"os"
	"time"
)

// notifyResume does nothing: Windows has no Ctrl-Z that stops a process.
func notifyResume(chan<- os.Signal) {}

// signalDelay is how long a signal can come after the end of the read that it ended.
var signalDelay = time.Second
