package update

import "os"

// copyIn copies the regular file src to the new file dst. The pipe ACL already limits the callers;
// the signature check of the copy makes the file trusted.
func copyIn(src, dst string, _ int, max int64) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return helperErr(HelperFileRefused, "%v", err)
	}
	if !fi.Mode().IsRegular() {
		return helperErr(HelperFileRefused, "%s is not a regular file", src)
	}
	f, err := os.Open(src)
	if err != nil {
		return helperErr(HelperFileRefused, "%v", err)
	}
	defer f.Close()
	return copyOpen(f, fi.Size(), src, dst, max)
}
