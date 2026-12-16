package roothelper

import "os"

// ReplaceFile moves src over dst. A running dst cannot be overwritten, but it can be renamed.
func ReplaceFile(src, dst string) error {
	old := dst + ".old"
	os.Remove(old)
	if err := os.Rename(dst, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		os.Rename(old, dst)
		return err
	}
	os.Remove(old) // fails while the old helper runs; the next install removes it
	return nil
}
