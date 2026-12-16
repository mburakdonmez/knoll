package nodeapi

import (
	"os"
	"testing"
)

// TestMain points KNOLL_SUDO at a program that does not exist: no test may run the real sudo.
func TestMain(m *testing.M) {
	os.Setenv("KNOLL_SUDO", "/nonexistent/knoll-test-sudo")
	os.Exit(m.Run())
}
