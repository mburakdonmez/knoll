//go:build integration

package docker

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// The echo servers of TestRelayZombies: TCP on 127.0.0.1:7200 (a line that starts with "bye" closes the connection), UDP on
// 127.0.0.1:7201. Each zombie under PID 1 comes from a relay: the servers do not fork, and nc runs under the server.
const (
	zombieEchoPerl = `use IO::Socket::INET; use IO::Select;
my $l = IO::Socket::INET->new(LocalAddr => "127.0.0.1", LocalPort => 7200, Listen => 128, ReuseAddr => 1) or die "$!";
my $u = IO::Socket::INET->new(LocalAddr => "127.0.0.1", LocalPort => 7201, Proto => "udp") or die "$!";
my $sel = IO::Select->new($l, $u); $SIG{PIPE} = "IGNORE";
while (1) { for my $fh ($sel->can_read) {
  if ($fh == $l) { my $c = $l->accept; $sel->add($c) if $c; }
  elsif ($fh == $u) { my $b; my $a = recv($u, $b, 65535, 0); send($u, $b, 0, $a) if defined $a; }
  else { my $b; my $n = sysread($fh, $b, 65536); syswrite($fh, $b) if $n;
    if (!$n || $b =~ /^bye/) { $sel->remove($fh); close $fh; } }
} }`
	zombieEchoPython = `import selectors, socket
sel = selectors.DefaultSelector()
l = socket.socket(); l.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); l.bind(("127.0.0.1", 7200)); l.listen(128)
u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); u.bind(("127.0.0.1", 7201))
sel.register(l, selectors.EVENT_READ); sel.register(u, selectors.EVENT_READ)
while True:
    for k, _ in sel.select():
        s = k.fileobj
        if s is l:
            c, _ = l.accept(); sel.register(c, selectors.EVENT_READ)
        elif s is u:
            d, a = u.recvfrom(65535); u.sendto(d, a)
        else:
            try: d = s.recv(65536)
            except OSError: d = b""
            if d: s.sendall(d)
            if not d or d.startswith(b"bye"): sel.unregister(s); s.close()`
	zombieEchoShell = `while read -r l; do echo "$l"; case $l in bye*) exit 0;; esac; done`
)

// TestRelayZombies counts zombies after relays of each program (perl, bash, python3, nc) in containers whose PID 1 is sleep.
// KNOLL_TEST_RUNTIME picks the runtime; the "init" case has Docker's init as PID 1.
func TestRelayZombies(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	b, err := New("")
	if err != nil {
		t.Fatal(err)
	}
	const n = 50
	for _, tc := range []struct {
		name, image string
		server      string // started next to PID 1
		hide        string // a program the relay must not find
		init        bool
		udp         bool // UDP relays and the entrance listener
	}{
		{name: "perl", image: "ubuntu:24.04", server: `perl -e "$1"`, udp: true},
		{name: "bash", image: "ubuntu:24.04", server: `perl -e "$1"`, hide: "/usr/bin/perl"},
		{name: "python3", image: "python:3.12-alpine", server: `python3 -c "$2"`, udp: true},
		{name: "nc", image: "alpine", server: `nc -lk -s 127.0.0.1 -p 7200 -e sh -c "$3"`},
		{name: "init", image: "ubuntu:24.04", server: `perl -e "$1"`, init: true, udp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			if ok, err := b.ImageExists(ctx, tc.image); err != nil {
				t.Fatal(err)
			} else if !ok {
				if err := b.PullImage(ctx, tc.image, nil); err != nil {
					t.Fatal(err)
				}
			}
			id, err := b.Create(ctx, backend.Spec{
				Name: "pv2-zombie-" + tc.name + "-" + strings.ToLower(rand.Text()[:6]), Image: tc.image, Init: tc.init,
				Cmd:     []string{"/bin/sh", "-c", tc.server + " & exec sleep infinity", "sh", zombieEchoPerl, zombieEchoPython, zombieEchoShell},
				Runtime: os.Getenv("KNOLL_TEST_RUNTIME"), Labels: map[string]string{"knoll.test": "zombie"},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b.Remove(context.Background(), id) })
			if err := b.Start(ctx, id); err != nil {
				t.Fatal(err)
			}
			waitEcho(ctx, t, b, id)
			if tc.hide != "" {
				if res, err := b.Exec(ctx, id, backend.ExecOptions{Cmd: []string{"rm", tc.hide}, User: "0"}); err != nil || res.ExitCode != 0 {
					t.Fatalf("rm %s: %v %+v", tc.hide, err, res)
				}
			}
			before := procs(ctx, t, b, id)

			parallel(t, n, func(i int) error {
				c, err := b.Forward(ctx, id, 7200)
				if err != nil {
					return err
				}
				return exchange(c, i)
			})
			if tc.udp {
				parallel(t, n, func(i int) error {
					c, err := b.ForwardUDP(ctx, id, 7201)
					if err != nil {
						return err
					}
					defer c.Close()
					return askUDP(c, i)
				})
				zombieListenTCP(ctx, t, b, id, n)
				zombieListenUDP(ctx, t, b, id, n)
			}

			// The relays end on their own and through forwardKill execs.
			var after []proc
			for range 100 {
				after = procs(ctx, t, b, id)
				if len(pending(after, before)) == 0 {
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if p := pending(after, before); len(p) > 0 {
				t.Errorf("relay processes still run: %v", p)
			}
			// Zombies of a server that runs since before are not relay processes.
			old := map[int]bool{}
			for _, p := range before {
				old[p.pid] = p.pid != 1
			}
			var z []proc
			for _, p := range after {
				if p.state == "Z" && !old[p.ppid] {
					z = append(z, p)
				}
			}
			if len(z) > 0 {
				t.Errorf("%d zombies: %v", len(z), z)
			} else {
				t.Logf("no zombies, %d processes", len(after))
			}
		})
	}
}

// waitEcho waits until the echo server answers.
func waitEcho(ctx context.Context, t *testing.T, b *Backend, id string) {
	t.Helper()
	var err error
	for range 50 {
		var c backend.Conn
		if c, err = b.Forward(ctx, id, 7200); err == nil {
			err = exchange(c, 0)
			if err == nil {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("echo server: %v", err)
}

// exchange sends a line and reads it back. Even i: a "bye" line, the server closes and the relay ends by itself.
// Odd i: the node closes first (forwardKill).
func exchange(c backend.Conn, i int) error {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	want := fmt.Sprintf("message %d %s\n", i, rand.Text())
	if i%2 == 0 {
		want = "bye " + want
	}
	if _, err := io.WriteString(c, want); err != nil {
		return err
	}
	if i%2 == 0 {
		if err := c.CloseWrite(); err != nil {
			return err
		}
		got, err := io.ReadAll(c)
		if err != nil || string(got) != want {
			return fmt.Errorf("connection %d: got %q (%v), want %q", i, got, err, want)
		}
		return nil
	}
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != want {
		return fmt.Errorf("connection %d: got %q (%v), want %q", i, got, err, want)
	}
	return nil
}

func askUDP(c backend.DatagramConn, i int) error {
	msg := fmt.Sprintf("datagram %d", i)
	got := make(chan string, 1)
	go func() {
		buf := make([]byte, backend.MaxDatagram)
		for {
			n, err := c.ReadDatagram(buf)
			if err != nil {
				return
			}
			got <- string(buf[:n])
		}
	}()
	for range 20 {
		if err := c.WriteDatagram([]byte(msg)); err != nil {
			return err
		}
		select {
		case r := <-got:
			if !strings.HasSuffix(r, msg) {
				return fmt.Errorf("flow %d: reply %q", i, r)
			}
			return nil
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("flow %d: no reply", i)
}

// zombieListenTCP runs n connections through an entrance listener with the
// handoff relay (ForwardUnix), then closes the listener while 3 connections
// are open.
func zombieListenTCP(ctx context.Context, t *testing.T, b *Backend, id string, n int) {
	l, err := b.Listen(ctx, id, backend.ListenSpec{ID: "zombie_tcp", Bind: "127.0.0.1", Port: 7100, Protocol: "tcp"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	go func() {
		for {
			k, peer, err := l.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := b.ForwardUnix(ctx, id, l.Path(k))
				if err != nil {
					t.Errorf("ForwardUnix %d: %v", k, err)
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
	// dial returns a connection through the listener after its peer line.
	dial := func(i int) (backend.Conn, error) {
		c, err := b.Forward(ctx, id, 7100)
		if err != nil {
			return nil, err
		}
		_ = c.SetDeadline(time.Now().Add(time.Minute))
		var ch [1]byte
		for ch[0] != '\n' {
			if _, err := io.ReadFull(c, ch[:]); err != nil {
				c.Close()
				return nil, fmt.Errorf("connection %d: peer line: %w", i, err)
			}
		}
		return c, nil
	}
	parallel(t, n, func(i int) error {
		c, err := dial(i)
		if err != nil {
			return err
		}
		return exchange(c, i)
	})
	var open []backend.Conn
	for i := range 3 {
		c, err := dial(i)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
	}
	l.Close()
	time.Sleep(time.Second)
	for _, c := range open {
		c.Close()
	}
}

// zombieListenUDP runs n flows through a UDP entrance listener.
func zombieListenUDP(ctx context.Context, t *testing.T, b *Backend, id string, n int) {
	l, err := b.Listen(ctx, id, backend.ListenSpec{ID: "zombie_udp", Bind: "127.0.0.1", Port: 7101, Protocol: "udp"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			flow, data, _, err := l.ReadFlow()
			if err != nil {
				return
			}
			if data != nil {
				_ = l.WriteFlow(flow, backend.FlowData, data)
			}
		}
	}()
	parallel(t, n, func(i int) error {
		c, err := b.ForwardUDP(ctx, id, 7101)
		if err != nil {
			return err
		}
		defer c.Close()
		return askUDP(c, i)
	})
}

// parallel runs f(0..n-1) on 5 workers.
func parallel(t *testing.T, n int, f func(i int) error) {
	t.Helper()
	var wg sync.WaitGroup
	next := make(chan int)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if err := f(i); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

type proc struct {
	pid, ppid   int
	state, comm string
}

func (p proc) String() string { return fmt.Sprintf("%d/%s/%s<-%d", p.pid, p.comm, p.state, p.ppid) }

// procs lists the processes of the container from /proc (images without ps
// work too), without the lister itself.
func procs(ctx context.Context, t *testing.T, b *Backend, id string) []proc {
	t.Helper()
	var out strings.Builder
	res, err := b.Exec(ctx, id, backend.ExecOptions{
		Cmd: []string{"/bin/sh", "-c", `echo $$; cat /proc/[0-9]*/stat 2>/dev/null; true`}, User: "0", Stdout: &out,
	})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("list processes: %v %+v", err, res)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	self, _ := strconv.Atoi(lines[0])
	var ps []proc
	for _, line := range lines[1:] {
		open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
		if open < 0 || end < open {
			continue
		}
		f := strings.Fields(line[end+1:])
		if len(f) < 2 {
			continue
		}
		var p proc
		p.pid, _ = strconv.Atoi(strings.TrimSpace(line[:open]))
		p.comm, p.state = line[open+1:end], f[0]
		p.ppid, _ = strconv.Atoi(f[1])
		if p.pid == self || p.ppid == self {
			continue
		}
		ps = append(ps, p)
	}
	return ps
}

// pending returns the processes of now that are not in before and still run, or wait for the engine to reap them
// (an exec process has the parent 0).
func pending(now, before []proc) []proc {
	old := map[int]bool{}
	for _, p := range before {
		old[p.pid] = true
	}
	var a []proc
	for _, p := range now {
		if (p.state != "Z" && !old[p.pid]) || (p.state == "Z" && p.ppid == 0) {
			a = append(a, p)
		}
	}
	return a
}
