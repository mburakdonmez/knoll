package main

import "time"

// hiddenLineEnd is Enter: without line input, the console sends no line feed.
const hiddenLineEnd = '\r'

// signalDelay is how long a signal can come after the end of the read that it ended.
var signalDelay = time.Second
