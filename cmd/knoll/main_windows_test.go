package main

import (
	"os"
	"testing"
	"time"
)

// asServer makes the test binary run as a `knoll serve` that listens on the address in the value.
const asServer = "KNOLL_TEST_AS_SERVER"

// waitLimit is the limit of each wait for a process: it can start slowly.
const waitLimit = time.Minute

func TestMain(m *testing.M) {
	if addr := os.Getenv(asServer); addr != "" {
		os.Exit(testServer(addr))
	}
	os.Exit(m.Run())
}
