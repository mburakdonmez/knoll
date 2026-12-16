package update

import "golang.org/x/sys/unix"

// swapDirs exchanges two paths in one step (renamex_np RENAME_SWAP).
func swapDirs(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
