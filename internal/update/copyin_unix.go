//go:build !windows

package update

import (
	"errors"
	"os"
	"syscall"
)

// copyIn copies the regular file src (not a symlink, owned by uid or root) to the new file dst.
// The root side checks only the copy: the caller cannot change it after the check.
func copyIn(src, dst string, uid int, max int64) error {
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return helperErr(HelperFileRefused, "%s is a symbolic link", src)
		}
		return helperErr(HelperFileRefused, "%v", err) // *PathError: "open <path>: <reason>"
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return helperErr(HelperFileRefused, "%v", err)
	}
	if !fi.Mode().IsRegular() {
		return helperErr(HelperFileRefused, "%s is not a regular file", src)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || (int(st.Uid) != uid && st.Uid != 0) {
		return helperErr(HelperFileRefused, "%s belongs to another user", src)
	}
	return copyOpen(f, fi.Size(), src, dst, max)
}
