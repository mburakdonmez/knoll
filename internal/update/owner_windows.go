package update

import "errors"

// fileOwner: Windows has no system install (Detect never plans one).
func fileOwner(string) (uint32, int, int, error) {
	return 0, 0, 0, errors.New("no system install on Windows")
}

func chownFile(string, int, int) error { return nil }
