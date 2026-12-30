package main

import (
	"os"
	"testing"
	"time"
)

// These variables make the test binary run as another program: as the real knoll, as the shell of a console (the value is
// the address for its report), or as a `knoll serve` that listens on the address in the value.
const (
	asKnoll  = "KNOLL_TEST_AS_KNOLL"
	asShell  = "KNOLL_TEST_AS_SHELL"
	asServer = "KNOLL_TEST_AS_SERVER"
)

// waitLimit is the limit of each wait for a process: it can start slowly.
const waitLimit = time.Minute

func TestMain(m *testing.M) {
	if report := os.Getenv(asShell); report != "" {
		os.Exit(consoleShell(report))
	}
	if os.Getenv(asKnoll) == "1" {
		main()
		os.Exit(0)
	}
	if addr := os.Getenv(asServer); addr != "" {
		os.Exit(testServer(addr))
	}
	os.Exit(m.Run())
}
