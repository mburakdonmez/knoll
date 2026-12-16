//go:build !windows

package roothelper

import "os"

// ReplaceFile moves src over dst in one step.
func ReplaceFile(src, dst string) error { return os.Rename(src, dst) }
