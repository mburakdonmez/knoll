package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// lockedBuffer is an io.Writer that tests read while the command writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

var listenAddr = regexp.MustCompile(`Listening on (\S+) → acme/(\S+) \((\S+)\)`)

// startConnect runs runConnect until the test ends and returns its local address.
func startConnect(t *testing.T, c *apiclient.Client, name, proto string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out := &lockedBuffer{}
	done := make(chan error, 1)
	go func() { done <- runConnect(ctx, out, c, "acme", name, proto, "127.0.0.1", 0, true, "db:5432/"+proto) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("runConnect: %v", err)
		}
	})
	var m []string
	deadline := time.Now().Add(5 * time.Second)
	for m == nil && time.Now().Before(deadline) {
		m = listenAddr.FindStringSubmatch(out.String())
		time.Sleep(10 * time.Millisecond)
	}
	if m == nil || m[2] != name || m[3] != "db:5432/"+proto {
		t.Fatalf("output = %q", out.String())
	}
	return m[1]
}

func TestConnectCLI(t *testing.T) {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddUser("bob@example.com", "password2")
	hub.AddTeam("acme", "ann@example.com")
	hub.AddConnectEntrance("acme", model.Entrance{ID: "re_1", Name: "db", Den: "b1", RemotePort: 5432, Protocol: "tcp"})
	hub.AddConnectEntrance("acme", model.Entrance{ID: "re_2", Name: "dns", Den: "b1", RemotePort: 53, Protocol: "udp"})
	c := apiclient.New(hub.URL(), hub.Session("ann@example.com"))
	ctx := context.Background()

	e, err := c.ConnectEntrance(ctx, "acme", "db")
	if err != nil || e.RemotePort != 5432 || e.Protocol != "tcp" {
		t.Fatalf("ConnectEntrance = %+v %v", e, err)
	}
	var ae *apiclient.Error
	if _, err := c.ConnectEntrance(ctx, "acme", "nope"); !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("unknown entrance = %v", err)
	}

	// TCP: bytes go both ways, a half-close reaches the other side.
	addr := startConnect(t, c, "db", "tcp")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("hello"))
	conn.(*net.TCPConn).CloseWrite()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if got, err := io.ReadAll(conn); err != nil || string(got) != "hello" {
		t.Fatalf("tcp = %q %v", got, err)
	}

	// UDP: one datagram each way.
	uaddr := startConnect(t, c, "dns", "udp")
	u, err := net.Dial("udp", uaddr)
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	u.Write([]byte("query"))
	u.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	if n, err := u.Read(buf); err != nil || string(buf[:n]) != "query" {
		t.Fatalf("udp = %q %v", buf[:n], err)
	}

	// Not a member of the team: the connection closes.
	other := apiclient.New(hub.URL(), hub.Session("bob@example.com"))
	if _, err := other.DialConnect(ctx, "acme", "db"); err == nil {
		t.Fatal("a stranger connected")
	}
	home := tempDir(t)
	if r := runCLI(t, home, "", "connect", "acme"); r.err == nil || !strings.Contains(r.err.Error(), "<team>/<name>") {
		t.Fatalf("bad arg = %+v", r)
	}
}
