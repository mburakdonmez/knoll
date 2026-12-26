package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// localhost can have two addresses. The engine takes the connection on 127.0.0.1 and resets it, and ::1 refuses. The
// connection that worked decides: a reset proves nothing.
func TestResetProvesNothing(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 10))
			_ = c.(*net.TCPConn).SetLinger(0) // the close is a reset
			c.Close()
		}
	}()
	for _, host := range []string{"127.0.0.1", "localhost"} {
		be, err := New(fmt.Sprintf("tcp://%s:%d", host, ln.Addr().(*net.TCPAddr).Port))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = be.Info(ctx)
		cancel()
		be.Close()
		if err == nil || errors.Is(err, backend.ErrAway) || errors.Is(err, backend.ErrNoSocket) {
			t.Errorf("%s: %v counts as a proof", host, err)
		}
	}
}
