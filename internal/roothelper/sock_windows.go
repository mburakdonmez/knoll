package roothelper

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func dial(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}

func isMissing(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, os.ErrNotExist)
}

// pipeSDDL is the DACL of the pipe: SYSTEM and the admins, and read and write for each allowed user.
func pipeSDDL(c *Config) string {
	var b strings.Builder
	b.WriteString("D:P(A;;GA;;;SY)(A;;GA;;;BA)")
	for _, u := range c.Users {
		if u.SID != "" {
			b.WriteString("(A;;GRGW;;;" + u.SID + ")")
		}
	}
	return b.String()
}

// Listen opens the named pipe of c with an ACL for the allowed users.
func Listen(c *Config) (net.Listener, error) {
	return winio.ListenPipe(c.Socket, &winio.PipeConfig{SecurityDescriptor: pipeSDDL(c)})
}
