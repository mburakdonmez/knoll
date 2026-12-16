//go:build !windows

package update

import (
	"os"
	"syscall"
)

// fileOwner is the permissions, the owner and the group of path.
func fileOwner(path string) (mode uint32, uid, gid int, err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, 0, err
	}
	mode = uint32(fi.Mode().Perm())
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		uid, gid = int(st.Uid), int(st.Gid)
	}
	return mode, uid, gid, nil
}

func chownFile(path string, uid, gid int) error { return os.Chown(path, uid, gid) }
