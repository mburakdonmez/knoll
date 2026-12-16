//go:build integration

package docker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// TestListenScript runs the entrance listener of each image program: perl
// (debian:stable-slim), python3 (python:3-alpine) and none (alpine).
// KNOLL_TEST_RUNTIME picks the engine runtime (runc, runsc).
func TestListenScript(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	b, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, image string }{
		{"perl", "debian:stable-slim"},
		{"python3", "python:3-alpine"},
		{"none", "alpine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			id := listenContainer(ctx, t, b, tc.name, tc.image)
			if tc.name == "none" {
				_, err := b.Listen(ctx, id, backend.ListenSpec{ID: "be_none", Bind: "127.0.0.1", Port: 7100, Protocol: "tcp"})
				if !errors.Is(err, backend.ErrNoRelay) {
					t.Fatalf("want ErrNoRelay, got %v", err)
				}
				return
			}
			t.Run("tcp", func(t *testing.T) { listenTCP(ctx, t, b, id) })
			t.Run("udp", func(t *testing.T) { listenUDP(ctx, t, b, id) })
		})
	}
}

func listenContainer(ctx context.Context, t *testing.T, b *Backend, name, image string) string {
	t.Helper()
	// Pull only a missing image: a pull can move a tag the engine already has.
	if ok, err := b.ImageExists(ctx, image); err != nil {
		t.Fatal(err)
	} else if !ok {
		if err := b.PullImage(ctx, image, nil); err != nil {
			t.Fatal(err)
		}
	}
	id, err := b.Create(ctx, backend.Spec{
		Name: "pv2-lsn-" + name + "-" + strings.ToLower(rand.Text()[:6]), Image: image, Cmd: []string{"sleep", "600"},
		Runtime: os.Getenv("KNOLL_TEST_RUNTIME"), Labels: map[string]string{"knoll.test": "listen"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Remove(context.Background(), id) })
	if err := b.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// listenTCP checks the handoff: each connection gets its peer line first,
// then an echo of what it sends. The clients connect from inside the
// container (Forward), so the test does not need a route to the container.
func listenTCP(ctx context.Context, t *testing.T, b *Backend, id string) {
	l, err := b.Listen(ctx, id, backend.ListenSpec{ID: "be_tcp", Bind: "0.0.0.0", Port: 7100, Protocol: "tcp"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := b.Listen(ctx, id, backend.ListenSpec{ID: "be_tcp2", Bind: "0.0.0.0", Port: 7100, Protocol: "tcp"}); !errors.Is(err, backend.ErrAddrInUse) {
		t.Fatalf("second listener: want ErrAddrInUse, got %v", err)
	}
	if p := l.Path(1); p != "/run/knoll-lsn/be_tcp/1" && p != "/tmp/knoll-lsn-be_tcp/1" {
		t.Fatalf("Path(1) = %q", p)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	go func() {
		for {
			n, peer, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := b.ForwardUnix(ctx, id, l.Path(n))
				if err != nil {
					t.Errorf("ForwardUnix %d: %v", n, err)
					return
				}
				defer c.Close()
				if _, err := io.WriteString(c, peer+"\n"); err != nil {
					return
				}
				_, _ = io.Copy(c, c)
				_ = c.CloseWrite()
			}()
		}
	}()
	var peerMu sync.Mutex
	peers := map[string]bool{}
	// dial returns a connection through the listener and checks the peer line.
	dial := func() (backend.Conn, *bufio.Reader, error) {
		c, err := b.Forward(ctx, id, 7100)
		if err != nil {
			return nil, nil, err
		}
		_ = c.SetDeadline(time.Now().Add(2 * time.Minute))
		r := bufio.NewReader(c)
		line, err := r.ReadString('\n')
		if err != nil {
			c.Close()
			return nil, nil, fmt.Errorf("peer line: %w", err)
		}
		peer := strings.TrimSpace(line)
		host, port, _ := strings.Cut(peer, " ")
		peerMu.Lock()
		dup := peers[peer]
		peers[peer] = true
		peerMu.Unlock()
		if host != "127.0.0.1" || port == "" || port == "7100" || dup {
			c.Close()
			return nil, nil, fmt.Errorf("peer %q (seen before: %v), want 127.0.0.1 and a new port", peer, dup)
		}
		return c, r, nil
	}
	t.Run("parallel", func(t *testing.T) {
		var cwg sync.WaitGroup
		for i := range 20 {
			cwg.Add(1)
			go func() {
				defer cwg.Done()
				c, r, err := dial()
				if err != nil {
					t.Errorf("connection %d: %v", i, err)
					return
				}
				defer c.Close()
				msg := fmt.Sprintf("connection %d %s", i, rand.Text())
				if _, err := io.WriteString(c, msg); err != nil {
					t.Error(err)
					return
				}
				_ = c.CloseWrite()
				got, err := io.ReadAll(r)
				if err != nil || string(got) != msg {
					t.Errorf("connection %d: got %q (%v), want %q", i, got, err, msg)
				}
			}()
		}
		cwg.Wait()
	})
	t.Run("64MiB", func(t *testing.T) {
		c, r, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		data := make([]byte, 64<<20)
		_, _ = rand.Read(data)
		werr := make(chan error, 1)
		go func() {
			_, err := c.Write(data)
			if err == nil {
				err = c.CloseWrite()
			}
			werr <- err
		}()
		start := time.Now()
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-werr; err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data) {
			t.Fatalf("got %d bytes, not equal to the %d sent", len(got), len(data))
		}
		t.Logf("64 MiB echo in %v", time.Since(start))
	})
	l.Close()
	for range 50 {
		res, err := b.Exec(ctx, id, backend.ExecOptions{Cmd: []string{"sh", "-c", "test -e /run/knoll-lsn/be_tcp || test -e /tmp/knoll-lsn-be_tcp"}, User: "0"})
		if err == nil && res.ExitCode != 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the handoff folder is still there after Close")
}

// listenUDP checks that two sources get their own flows and their replies.
func listenUDP(ctx context.Context, t *testing.T, b *Backend, id string) {
	l, err := b.Listen(ctx, id, backend.ListenSpec{ID: "be_udp", Bind: "0.0.0.0", Port: 7101, Protocol: "udp"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := b.Listen(ctx, id, backend.ListenSpec{ID: "be_udp2", Bind: "0.0.0.0", Port: 7101, Protocol: "udp"}); !errors.Is(err, backend.ErrAddrInUse) {
		t.Fatalf("second listener: want ErrAddrInUse, got %v", err)
	}
	// The node side answers each datagram with "<flow>:<payload>" and
	// records the peer of each flow.
	var mu sync.Mutex
	peers := map[uint32]string{}
	go func() {
		for {
			flow, data, open, err := l.ReadFlow()
			if err != nil {
				return
			}
			if open != "" {
				mu.Lock()
				peers[flow] = open
				mu.Unlock()
				continue
			}
			if string(data) == "forget" {
				_ = l.WriteFlow(flow, backend.FlowForget, nil)
				continue
			}
			_ = l.WriteFlow(flow, backend.FlowData, fmt.Appendf(nil, "%d:%s", flow, data))
		}
	}()
	// Two UDP forwards into the container are two sources on 127.0.0.1.
	type source struct {
		c       backend.DatagramConn
		replies chan string
	}
	src := make([]source, 2)
	for i := range src {
		c, err := b.ForwardUDP(ctx, id, 7101)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		src[i] = source{c: c, replies: make(chan string, 1024)}
		go func() {
			defer close(src[i].replies)
			buf := make([]byte, backend.MaxDatagram)
			for {
				n, err := c.ReadDatagram(buf)
				if err != nil {
					return
				}
				src[i].replies <- string(buf[:n])
			}
		}()
	}
	reply := func(s source, wait time.Duration) (string, bool) {
		select {
		case r, ok := <-s.replies:
			return r, ok
		case <-time.After(wait):
			return "", false
		}
	}
	// ask sends msg and returns the flow id of the reply.
	ask := func(s source, msg string) string {
		t.Helper()
		for range 20 {
			if err := s.c.WriteDatagram([]byte(msg)); err != nil {
				t.Fatal(err)
			}
			r, ok := reply(s, 500*time.Millisecond)
			if !ok {
				continue
			}
			flow, got, _ := strings.Cut(r, ":")
			if got != msg {
				t.Fatalf("reply %q to %q", r, msg)
			}
			return flow
		}
		t.Fatalf("no reply to %q", msg)
		return ""
	}
	f0, f1 := ask(src[0], "from 0"), ask(src[1], "from 1")
	if f0 == f1 {
		t.Fatalf("both sources got flow %s", f0)
	}
	mu.Lock()
	var seenPeers []string
	for _, f := range []string{f0, f1} {
		var flow uint32
		_, _ = fmt.Sscan(f, &flow)
		got := peers[flow]
		if host, port, _ := strings.Cut(got, " "); host != "127.0.0.1" || port == "" || port == "7101" {
			t.Errorf("flow %d peer %q, want 127.0.0.1 and a port", flow, got)
		}
		seenPeers = append(seenPeers, got)
	}
	mu.Unlock()
	if seenPeers[0] == seenPeers[1] {
		t.Fatalf("both flows have the peer %q", seenPeers[0])
	}
	// A burst from both sources: each reply goes back to its own source.
	const burst = 50
	var wg sync.WaitGroup
	for i, s := range src {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range burst {
				if err := s.c.WriteDatagram(fmt.Appendf(nil, "%d-%d", i, j)); err != nil {
					t.Error(err)
					return
				}
			}
			seen := map[string]bool{}
			for len(seen) < burst {
				r, ok := reply(s, 10*time.Second)
				if !ok {
					t.Errorf("source %d: %d of %d replies", i, len(seen), burst)
					return
				}
				_, got, _ := strings.Cut(r, ":")
				if strings.HasPrefix(got, "from ") {
					continue // a late reply to a retry of ask
				}
				if !strings.HasPrefix(got, fmt.Sprintf("%d-", i)) {
					t.Errorf("source %d got the reply %q", i, r)
					return
				}
				seen[got] = true
			}
		}()
	}
	wg.Wait()
	// After a forget the next datagram of the source opens a new flow.
	if err := src[0].c.WriteDatagram([]byte("forget")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if f := ask(src[0], "again"); f == f0 || f == f1 {
		t.Fatalf("flow %s after forget, want a new flow", f)
	}
}
