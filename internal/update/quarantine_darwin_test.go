package update

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// The updater of the new version loses its quarantine before anything starts it, and only that file does.
func TestClearQuarantine(t *testing.T) {
	dir := t.TempDir()
	exe, other := filepath.Join(dir, "knoll"), filepath.Join(dir, "other")
	for _, p := range []string{exe, other} {
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := unix.Setxattr(p, "com.apple.quarantine", []byte("0081;00000000;Test;"), 0); err != nil {
			t.Skipf("set the quarantine: %v", err)
		}
	}
	if err := clearQuarantine(exe); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Getxattr(exe, "com.apple.quarantine", nil); !errors.Is(err, unix.ENOATTR) {
		t.Fatalf("the quarantine stayed: %v", err)
	}
	if _, err := unix.Getxattr(other, "com.apple.quarantine", nil); err != nil {
		t.Fatalf("the quarantine of another file went: %v", err)
	}
	if err := clearQuarantine(exe); err != nil {
		t.Fatalf("a file without quarantine: %v", err)
	}
}
