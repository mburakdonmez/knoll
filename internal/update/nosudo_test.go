package update

import (
	"os"
	"testing"
)

// TestMain points KNOLL_SUDO at a program that does not exist: no test may run the real sudo.
// The lock tests start this binary again as other processes (runLocker).
func TestMain(m *testing.M) {
	if home := os.Getenv(lockerHome); home != "" {
		runLocker(home)
		return
	}
	os.Setenv("KNOLL_SUDO", "/nonexistent/knoll-test-sudo")
	os.Exit(m.Run())
}
