package docker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// termExec is one exec that a termEngine got.
type termExec struct {
	ID          string `json:"-"`
	Cmd         []string
	Env         []string
	User        string
	WorkingDir  string
	Tty         bool
	ConsoleSize [2]uint // rows, columns

	code int
	done bool
}

// termEngine is an engine with the container c1. run is the program of an exec: it returns the exit code.
type termEngine struct {
	*Backend
	os  string // OperatingSystem of the engine; "" gives an error
	run func(e *termExec, c net.Conn, stdin io.Reader) int

	mu    sync.Mutex
	execs []*termExec
	size  func(id string, rows, cols string) // a resize of an exec with a TTY
}

func (e *termEngine) started() []termExec {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []termExec
	for _, x := range e.execs {
		out = append(out, *x)
	}
	return out
}

func newTermEngine(t *testing.T, os string, run func(e *termExec, c net.Conn, stdin io.Reader) int) *termEngine {
	t.Helper()
	e := &termEngine{os: os, run: run}
	find := func(req *http.Request) *termExec {
		id := strings.Split(req.URL.Path[strings.Index(req.URL.Path, "/exec/"):], "/")[2]
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, x := range e.execs {
			if x.ID == id {
				return x
			}
		}
		t.Errorf("no exec %s", id)
		return &termExec{}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Api-Version", "1.48")
		w.Header().Set("Content-Type", "application/json")
		switch path := req.URL.Path; {
		case strings.HasSuffix(path, "/_ping"):
		case strings.HasSuffix(path, "/info") && e.os != "":
			_ = json.NewEncoder(w).Encode(map[string]string{"ID": "engine", "OperatingSystem": e.os})
		case strings.HasSuffix(path, "/containers/c1/exec"):
			x := &termExec{}
			if err := json.NewDecoder(req.Body).Decode(x); err != nil {
				t.Error(err)
			}
			e.mu.Lock()
			x.ID = fmt.Sprintf("e%d", len(e.execs)+1)
			e.execs = append(e.execs, x)
			e.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": x.ID})
		case strings.HasSuffix(path, "/start"):
			x := find(req)
			_, _ = io.Copy(io.Discard, req.Body)
			c, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			_, _ = io.WriteString(c, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
			code := e.run(x, c, rw)
			e.mu.Lock()
			x.code, x.done = code, true
			e.mu.Unlock()
		case strings.HasSuffix(path, "/resize"):
			e.size(find(req).ID, req.URL.Query().Get("h"), req.URL.Query().Get("w"))
		case strings.HasSuffix(path, "/json"):
			x := find(req)
			e.mu.Lock()
			defer e.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ID": x.ID, "Running": !x.done, "ExitCode": x.code})
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"broken"}`)
		}
	}))
	t.Cleanup(srv.Close)
	b, err := New(strings.Replace(srv.URL, "http://", "tcp://", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	e.Backend = b
	return e
}

func termFrame(stream byte, data string) string {
	return string(binary.BigEndian.AppendUint32([]byte{stream, 0, 0, 0}, uint32(len(data)))) + data
}

const goodStatus = "knoll-pty ok 41 100 40 99 /dev/pts/3\n"

// The den writes the status line, so only the exact form passes. Nothing of a wrong line gets into a later exec.
func TestTerminalHostileStatus(t *testing.T) {
	for name, stream := range map[string]string{
		"another path":       termFrame(2, "knoll-pty ok 41 100 40 99 /dev/pts/3/../../sda\n"),
		"an option":          termFrame(2, "knoll-pty ok 41 100 40 99 --file=/dev/sda\n"),
		"no path":            termFrame(2, "knoll-pty ok 41 100\n"),
		"no script pid":      termFrame(2, "knoll-pty ok 41 100 /dev/pts/3\n"),
		"every process":      termFrame(2, "knoll-pty ok -1 100 40 99 /dev/pts/3\n"),
		"own group":          termFrame(2, "knoll-pty ok 0 100 40 99 /dev/pts/3\n"),
		"init":               termFrame(2, "knoll-pty ok 1 100 40 99 /dev/pts/3\n"),
		"a command":          termFrame(2, "knoll-pty ok 41 $(id) 40 99 /dev/pts/3\n"),
		"more text":          termFrame(2, "knoll-pty ok 41 100 40 99 /dev/pts/3 x\n"),
		"a long number":      termFrame(2, "knoll-pty ok "+strings.Repeat("4", 3000)+" 100 40 99 /dev/pts/3\n"),
		"stderr with no end": strings.Repeat(termFrame(2, strings.Repeat("x", 32<<10)), 64),
		"stdout with no end": strings.Repeat(termFrame(1, strings.Repeat("x", 32<<10)), 64),
	} {
		t.Run(name, func(t *testing.T) {
			closed := make(chan struct{})
			e := newTermEngine(t, "Ubuntu", func(_ *termExec, c net.Conn, stdin io.Reader) int {
				_, _ = io.WriteString(c, stream)
				_, _ = io.Copy(io.Discard, stdin)
				close(closed)
				return 0
			})
			p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: true})
			if err == nil {
				p.Close()
				t.Fatal("the line passed")
			}
			if len(err.Error()) > 500 {
				t.Errorf("an error of %d bytes", len(err.Error()))
			}
			select {
			case <-closed:
			case <-time.After(10 * time.Second):
				t.Fatal("the stream stays open")
			}
			if n := len(e.started()); n != 1 {
				t.Errorf("%d execs, want only the start", n)
			}
		})
	}
}

// The first line of an exec with a TTY has a limit too. What is not a status line goes to the user, and gives no exec.
func TestTerminalHostileFirstLine(t *testing.T) {
	for name, text := range map[string]string{
		"no line end":     strings.Repeat("x", 64<<10),
		"a long status":   "knoll-pty ok 41 " + strings.Repeat("1", 64<<10),
		"every process":   "knoll-pty ok -1 100\r\n$ ",
		"init":            "knoll-pty ok 1 100\r\n$ ",
		"a command":       "knoll-pty ok 41 $(id)\r\n$ ",
		"a line too late": strings.Repeat("x", 8<<10) + "\r\nknoll-pty ok 41 100\r\n",
	} {
		for _, gvisor := range []bool{false, true} { // true: the den has no script, so the engine TTY starts
			t.Run(fmt.Sprintf("%s, gvisor %v", name, gvisor), func(t *testing.T) {
				rest := make(chan struct{})
				e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, _ io.Reader) int {
					if !x.Tty {
						_, _ = io.WriteString(c, termFrame(2, "knoll-pty noscript\n"))
						return 0
					}
					_, _ = io.WriteString(c, text)
					<-rest // no end of the output yet
					return 0
				})
				type opened struct {
					p   backend.PTY
					err error
				}
				got := make(chan opened, 1)
				go func() {
					p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: gvisor})
					got <- opened{p, err}
				}()
				var o opened
				select {
				case o = <-got:
					close(rest)
				case <-time.After(5 * time.Second):
					close(rest)
					t.Fatal("PTY collects the output")
				}
				if o.err != nil {
					t.Fatal(o.err)
				}
				out, err := io.ReadAll(o.p)
				want := text
				if strings.HasSuffix(text, "$ ") {
					want = "$ "
				}
				if err != nil || string(out) != want {
					t.Errorf("read %d bytes, want %d: %v", len(out), len(want), err)
				}
				o.p.Close()
				for _, x := range e.started() {
					if slices.Contains(x.Cmd, ptyHangup) {
						t.Errorf("a hangup: %q", x.Cmd[4:])
					}
				}
			})
		}
	}
}

// A client that leaves before the status line, and a den that needs too long for it: PTY returns at once, and the shell
// gets its hangup when the line comes.
func TestTerminalLateStatus(t *testing.T) {
	for _, gvisor := range []bool{true, false} {
		for _, leaves := range []bool{true, false} {
			t.Run(fmt.Sprintf("gvisor %v, client leaves %v", gvisor, leaves), func(t *testing.T) {
				if !leaves {
					defer func(d time.Duration) { forwardHandshake = d }(forwardHandshake)
					forwardHandshake = 50 * time.Millisecond
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				late, hangup := make(chan struct{}), make(chan []string, 1)
				e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, stdin io.Reader) int {
					if slices.Contains(x.Cmd, ptyHangup) {
						hangup <- x.Cmd[4:]
						return 0
					}
					if leaves {
						cancel()
					}
					<-late
					if x.Tty {
						_, _ = io.WriteString(c, "knoll-pty ok 41 100\r\n")
					} else {
						_, _ = io.WriteString(c, termFrame(2, goodStatus))
					}
					_, _ = io.Copy(io.Discard, stdin)
					return 0
				})
				_, err := e.PTY(ctx, "c1", backend.PTYOptions{GVisor: gvisor})
				close(late)
				if err == nil || leaves != errors.Is(err, context.Canceled) {
					t.Fatalf("error %v", err)
				}
				want := []string{"41", "100"}
				if gvisor {
					want = append(want, "40", "99")
				}
				select {
				case got := <-hangup:
					if !slices.Equal(got, want) {
						t.Fatalf("hangup for %q, want %q", got, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("no hangup")
				}
			})
		}
	}
}

// A size that the den did not take can come again. Knoll does not ask again alone.
func TestTerminalResizeAfterAnError(t *testing.T) {
	sizes := make(chan []string, 10)
	e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, stdin io.Reader) int {
		switch {
		case slices.Contains(x.Cmd, ptyResize):
			sizes <- x.Cmd[7:]
			return 1
		case !slices.Contains(x.Cmd, ptyHangup):
			_, _ = io.WriteString(c, termFrame(2, goodStatus))
			_, _ = io.Copy(io.Discard, stdin)
		}
		return 0
	})
	b, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: true, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	p := b.(*pty)
	for i := 1; i <= 3; i++ {
		if err := p.Resize(t.Context(), 100, 40); err != nil {
			t.Fatal(err)
		}
		for busy := true; busy; time.Sleep(time.Millisecond) {
			p.mu.Lock()
			busy = p.resizing
			p.mu.Unlock()
		}
		if len(sizes) != i {
			t.Fatalf("%d execs after %d calls", len(sizes), i)
		}
	}
}

// After the status line, stderr has no use: it does not reach the user, and too much of it ends the terminal.
func TestTerminalStderrFlood(t *testing.T) {
	e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, _ io.Reader) int {
		if slices.Contains(x.Cmd, ptyHangup) {
			return 0
		}
		_, _ = io.WriteString(c, termFrame(1, "before ")+termFrame(2, goodStatus)+termFrame(2, "noise")+termFrame(1, "after"))
		for {
			if _, err := io.WriteString(c, termFrame(2, strings.Repeat("x", 32<<10))); err != nil {
				return 1
			}
		}
	})
	p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	got, err := io.ReadAll(p)
	if string(got) != "before after" || err == nil {
		t.Fatalf("read %.100q, %v", got, err)
	}
}

// A gVisor den without a usable script: an engine TTY on every engine but OrbStack. In doubt, no engine TTY.
func TestTerminalWithoutScript(t *testing.T) {
	noScript := termFrame(2, "knoll-pty noscript\n")
	for _, tc := range []struct {
		name, os, answer string
		gvisor           bool
		tty              bool   // an exec with a TTY starts
		text             string // in the error
	}{
		{"OrbStack", "OrbStack", noScript, true, false, "Install util-linux"},
		{"OrbStack, script fails", "OrbStack", termFrame(2, "script: no \x1b[2J terminal\n"), true, false, `script: no \x1b[2J terminal`},
		{"OrbStack, the engine fails", "OrbStack", termFrame(1, "OCI runtime exec failed: no such folder\r\n"), true, false, "OCI runtime exec failed: no such folder"},
		{"OrbStack, a long error", "OrbStack", termFrame(1, strings.Repeat("\x07", 9000)), true, false, strings.Repeat(`\a`, 100) + "…"},
		{"OrbStack, no answer at all", "OrbStack", "", true, false, "ended before its status"},
		{"an engine without a name", "", noScript, true, false, ""},
		{"Docker", "Ubuntu 24.04", noScript, true, true, ""},
		{"Docker, script fails", "Ubuntu 24.04", "", true, true, ""},
		{"runc on OrbStack", "OrbStack", "", false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTermEngine(t, tc.os, func(x *termExec, c net.Conn, _ io.Reader) int {
				if x.Tty {
					_, _ = io.WriteString(c, "knoll-pty ok 41 100\r\n$ ")
				} else {
					_, _ = io.WriteString(c, tc.answer)
				}
				return 0
			})
			p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: tc.gvisor, Cols: 100, Rows: 40, User: "knoll"})
			var tty []termExec
			for _, x := range e.started() {
				if x.Tty {
					tty = append(tty, x)
				}
			}
			if !tc.tty {
				if err == nil || len(tty) != 0 {
					t.Fatalf("error %v, %d execs with a TTY", err, len(tty))
				}
				if refused := errors.Is(err, backend.ErrNoTerminal); refused != (tc.os == "OrbStack") {
					t.Fatalf("error %v", err)
				}
				if s := err.Error(); !strings.Contains(s, tc.text) || strings.Contains(s, "util-linux") != (tc.answer == noScript && tc.os != "") {
					t.Fatalf("error %q", s)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if len(tty) != 1 || tty[0].ConsoleSize != [2]uint{40, 100} || tty[0].User != "knoll" {
				t.Fatalf("execs with a TTY: %+v", tty)
			}
			if got, err := io.ReadAll(p); string(got) != "$ " || err != nil {
				t.Fatalf("read %q, %v: the status line is not for the user", got, err)
			}
		})
	}
}

// An engine that cannot start the shell writes its reason into the stream: the user sees it.
func TestTerminalShowsAnEngineError(t *testing.T) {
	const text = "OCI runtime exec failed: no such file\r\nmore"
	e := newTermEngine(t, "Ubuntu", func(_ *termExec, c net.Conn, _ io.Reader) int {
		_, _ = io.WriteString(c, text)
		return 126
	})
	p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if got, _ := io.ReadAll(p); string(got) != text {
		t.Fatalf("read %q", got)
	}
}

// Many sizes: one exec at a time, the last size wins, Resize and Write do not wait, and nothing runs after Close.
func TestTerminalResizeJoins(t *testing.T) {
	begin, end := make(chan []string, 100), make(chan struct{})
	e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, stdin io.Reader) int {
		switch {
		case slices.Contains(x.Cmd, ptyResize):
			begin <- x.Cmd[4:]
			<-end
		case !slices.Contains(x.Cmd, ptyHangup):
			_, _ = io.WriteString(c, termFrame(2, goodStatus))
			_, _ = io.Copy(io.Discard, stdin)
		}
		return 0
	})
	p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: true, Cols: 80, Rows: 24, User: "knoll"})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	resize := func(cols, rows int) {
		t.Helper()
		if err := p.Resize(t.Context(), cols, rows); err != nil {
			t.Fatal(err)
		}
	}
	next := func(want ...string) {
		t.Helper()
		select {
		case got := <-begin:
			if !slices.Equal(got, append([]string{"41", "100", "/dev/pts/3"}, want...)) {
				t.Fatalf("resize to %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no resize")
		}
	}
	resize(80, 24) // the size of the start: no exec
	resize(90, 25)
	next("25", "90")
	for i := range 200 {
		resize(100+i, 30)
	}
	if _, err := p.Write([]byte("input")); err != nil {
		t.Fatal(err)
	}
	end <- struct{}{}
	next("30", "299")
	resize(120, 50) // waits when the terminal closes
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	close(end)
	resize(130, 60)
	for tp := p.(*pty); ; time.Sleep(time.Millisecond) {
		tp.mu.Lock()
		busy := tp.resizing
		tp.mu.Unlock()
		if !busy {
			break
		}
	}
	if len(begin) != 0 {
		t.Fatalf("a resize to %q after the close", <-begin)
	}
	for _, x := range e.started() {
		if x.Tty || x.User != "knoll" {
			t.Errorf("exec with TTY %v as %q", x.Tty, x.User)
		}
	}
}
