package update

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// clearQuarantine removes com.apple.quarantine from the one file path, and fails when it stays.
func clearQuarantine(path string) error {
	const attr = "com.apple.quarantine"
	if err := unix.Removexattr(path, attr); err != nil && !errors.Is(err, unix.ENOATTR) {
		return fmt.Errorf("remove the quarantine of %s: %w", filepath.Base(path), err)
	}
	if _, err := unix.Getxattr(path, attr, nil); !errors.Is(err, unix.ENOATTR) {
		return fmt.Errorf("%s keeps its quarantine", filepath.Base(path))
	}
	return nil
}
