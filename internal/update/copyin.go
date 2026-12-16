package update

import (
	"io"
	"os"
)

// copyOpen copies the open file f to the new file dst, up to max bytes.
func copyOpen(f *os.File, size int64, src, dst string, max int64) error {
	if size > max {
		return helperErr(HelperFileRefused, "%s is too large (%d bytes)", src, size)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return helperErr(HelperFailed, "%v", err)
	}
	_, err = io.Copy(out, io.LimitReader(f, max+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return helperErr(HelperFailed, "copy %s: %v", src, err)
	}
	return nil
}
