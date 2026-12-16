//go:build integration

package docker

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// udpEchoPerl and udpEchoPython echo datagrams on 127.0.0.1:7053.
const (
	udpEchoPerl = `use IO::Socket::INET; my $s = IO::Socket::INET->new(LocalAddr => "127.0.0.1", LocalPort => 7053, Proto => "udp") or die "$!";
my $b; while (1) { my $a = $s->recv($b, 65535); $s->send($b, 0, $a) if defined $a; }`
	udpEchoPython = `import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("127.0.0.1", 7053))
while True:
    d, a = s.recvfrom(65535); s.sendto(d, a)`
)

// TestUDPFramingPerlPython runs the UDP relay of each image program:
// perl (debian:stable-slim), python3 (python:3-alpine) and none (alpine).
// KNOLL_TEST_RUNTIME picks the engine runtime (runc, runsc).
func TestUDPFramingPerlPython(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	b, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, image string
		cmd         []string
	}{
		{"perl", "debian:stable-slim", []string{"perl", "-e", udpEchoPerl}},
		{"python3", "python:3-alpine", []string{"python3", "-c", udpEchoPython}},
		{"none", "alpine", []string{"sleep", "600"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := b.PullImage(ctx, tc.image, nil); err != nil {
				t.Fatal(err)
			}
			id, err := b.Create(ctx, backend.Spec{
				Name: "pv2-udp-" + tc.name + "-" + strings.ToLower(rand.Text()[:6]), Image: tc.image, Cmd: tc.cmd,
				Runtime: os.Getenv("KNOLL_TEST_RUNTIME"), Labels: map[string]string{"knoll.test": "udp"},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Remove(context.Background(), id) })
			if err := b.Start(ctx, id); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second) // the echo binds
			conn, err := b.ForwardUDP(ctx, id, 7053)
			if tc.name == "none" {
				if !errors.Is(err, backend.ErrNoUDPRelay) {
					t.Fatalf("want ErrNoUDPRelay, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			buf := make([]byte, backend.MaxDatagram)
			read := func() []byte {
				t.Helper()
				done := make(chan struct{})
				var n int
				var rerr error
				go func() { n, rerr = conn.ReadDatagram(buf); close(done) }()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("no reply")
				}
				if rerr != nil {
					t.Fatal(rerr)
				}
				return buf[:n]
			}
			for _, size := range []int{0, 1, 1400, backend.MaxDatagram} {
				msg := bytes.Repeat([]byte{byte(size)}, size)
				if err := conn.WriteDatagram(msg); err != nil {
					t.Fatal(err)
				}
				if got := read(); !bytes.Equal(got, msg) {
					t.Fatalf("size %d: got %d bytes", size, len(got))
				}
			}
			// 1000 tiny datagrams back to back coalesce on the exec stream:
			// only the frame header keeps them apart. Batches of 100 stay
			// below the socket buffer of the echo.
			for batch := range 10 {
				var sent [][]byte
				for i := range 100 {
					msg := bytes.Repeat([]byte{byte(batch*100 + i)}, 1+i%3)
					sent = append(sent, msg)
					if err := conn.WriteDatagram(msg); err != nil {
						t.Fatal(err)
					}
				}
				for i, msg := range sent {
					if got := read(); !bytes.Equal(got, msg) {
						t.Fatalf("batch %d datagram %d: got %v, want %v", batch, i, got, msg)
					}
				}
			}
		})
	}
}
