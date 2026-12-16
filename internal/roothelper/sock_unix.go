//go:build !windows

package roothelper

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"
)

func dial(ctx context.Context, path string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}

// checkOwner refuses a config that root does not own, or that others may write.
func checkOwner(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 {
		return errors.New("the file does not belong to root")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("others may write the file (mode %04o)", fi.Mode().Perm())
	}
	return nil
}

// Listen opens the socket of c. Every local user may connect; the peer uid decides (Server.Peer).
// The socket is not group-restricted: a user added to a group keeps the old groups until a new login,
// and the setup must work at once.
func Listen(c *Config) (net.Listener, error) {
	if fi, err := os.Lstat(c.Socket); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", c.Socket)
		}
		os.Remove(c.Socket)
	}
	old := syscall.Umask(0o077)
	l, err := net.Listen("unix", c.Socket)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(c.Socket, 0o666); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
