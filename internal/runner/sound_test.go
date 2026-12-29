package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// soundDen is the sound port of the dens of a fake engine.
type soundDen struct {
	helpers chan net.Conn // the den side of each connection, after its status line

	mu     sync.Mutex
	answer string                   // of a start; "" is ok
	status string                   // of a helper; "" is ok with the codec that the node wants
	other  func() (net.Conn, error) // what answers in place of the port
	key    []byte                   // of the running port; nil: none runs
	starts int
	execs  int // execs that run now
}

func soundFake() (*fakeBackend, *soundDen) {
	f := seedImages(newFake())
	d := &soundDen{helpers: make(chan net.Conn, 4*MaxListeners)}
	f.execHook, f.dialHook = d.exec, d.dial
	return f, d
}

func (d *soundDen) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

func (d *soundDen) exec(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	if !slices.Contains(opts.Cmd, soundPortProgram) {
		return backend.ExecResult{}, nil
	}
	d.set(func() { d.starts++; d.execs++ })
	defer d.set(func() { d.execs-- })
	time.Sleep(20 * time.Millisecond) // other listeners come in the meantime
	key, err := io.ReadAll(opts.Stdin)
	if err != nil || len(key) != 32 {
		return backend.ExecResult{}, errors.New("no key on stdin")
	}
	for _, arg := range opts.Cmd {
		if strings.Contains(arg, string(key)) {
			return backend.ExecResult{}, errors.New("the key is an argument")
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.answer != "" {
		_, err := io.WriteString(opts.Stdout, d.answer+"\n")
		return backend.ExecResult{}, err
	}
	d.key = key
	_, _ = io.WriteString(opts.Stdout, "ok\n")
	return backend.ExecResult{}, nil
}

func (d *soundDen) dial(_ context.Context, port int) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.other != nil {
		return d.other()
	}
	if d.key == nil || port != soundPort {
		return nil, errors.New("connection refused")
	}
	key, status := d.key, d.status
	node, den := net.Pipe()
	go func() {
		ours := bytes.Repeat([]byte{7}, 32)
		_, _ = den.Write(ours)
		r := bufio.NewReader(den)
		msg := make([]byte, 96)
		if _, err := io.ReadFull(r, msg); err != nil || !bytes.Equal(msg[64:], soundProof(key, "node", append(ours, msg[:64]...))) {
			den.Close()
			return
		}
		_, _ = den.Write(soundProof(key, "den", append(ours, msg[:64]...)))
		if status == "" {
			status = "ok " + strings.TrimSpace(string(msg[32:64]))
		}
		_, _ = io.WriteString(den, status+"\n")
		d.helpers <- den
	}()
	return node, nil
}

func runningDesktop(t *testing.T, r *Runner) model.Den {
	t.Helper()
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop})
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

func TestSpeakerNeedsARunningVisibleDesktop(t *testing.T) {
	f, _ := soundFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	shell, desk := runningShell(t, r), runningDesktop(t, r)
	if err := r.CheckSpeaker(ctx, shell.ID); Code(err) != model.ErrConflict {
		t.Fatalf("shell den: %v", err)
	}
	if _, _, err := r.OpenSpeaker(ctx, shell.ID, CodecOpus); Code(err) != model.ErrConflict {
		t.Fatalf("open on a shell den: %v", err)
	}
	// The den is local: a link of the node does not see it.
	if _, _, err := r.OpenSpeaker(WithLink(ctx, "link-1"), desk.ID, CodecOpus); Code(err) != model.ErrNotFound {
		t.Fatalf("den of another link: %v", err)
	}
	if _, err := r.Stop(ctx, desk.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.CheckSpeaker(ctx, desk.ID); Code(err) != model.ErrConflict {
		t.Fatalf("stopped den: %v", err)
	}
	if r.Running(ctx, desk.ID) {
		t.Fatal("a stopped den runs")
	}
}

func TestSpeakerStopsWithTheDen(t *testing.T) {
	f, d := soundFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	desk := runningDesktop(t, r)
	c, codec, err := r.OpenSpeaker(ctx, desk.ID, CodecOpus)
	if err != nil || codec != CodecOpus {
		t.Fatalf("open: %q %v", codec, err)
	}
	if cur, err := r.MetricsCurrent(ctx); err != nil || cur.Dens[0].PortConns != 0 {
		t.Fatalf("the sound counts as a port connection: %+v %v", cur, err)
	}
	if _, err := r.Stop(ctx, desk.ID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c, ReasonStopped)
	helper := <-d.helpers
	_ = helper.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := helper.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the helper stays after the stop of the den: %v", err)
	}
}

func TestSpeakerLimit(t *testing.T) {
	f, _ := soundFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	desk, other := runningDesktop(t, r), runningDesktop(t, r)
	var open []PortConn
	for range MaxListeners {
		c, _, err := r.OpenSpeaker(ctx, desk.ID, CodecPCM)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
	}
	if _, _, err := r.OpenSpeaker(ctx, desk.ID, CodecPCM); !errors.Is(err, ErrTooManyListeners) {
		t.Fatalf("one more: %v", err)
	}
	if _, _, err := r.OpenSpeaker(ctx, other.ID, CodecPCM); err != nil {
		t.Fatalf("another den: %v", err)
	}
	open[0].Close()
	open[0].Close() // a second close must not free a second place
	if _, _, err := r.OpenSpeaker(ctx, desk.ID, CodecPCM); err != nil {
		t.Fatalf("after a close: %v", err)
	}
	if _, _, err := r.OpenSpeaker(ctx, desk.ID, CodecPCM); !errors.Is(err, ErrTooManyListeners) {
		t.Fatalf("a close freed two places: %v", err)
	}
}

// Listeners at the same moment need one start, no exec stays open, and the node starts the port again only after its end.
func TestSpeakerStartsThePortOnce(t *testing.T) {
	f, d := soundFake()
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	desk := runningDesktop(t, r)
	listen := func(r *Runner, starts int) {
		t.Helper()
		var wg sync.WaitGroup
		for range MaxListeners {
			wg.Go(func() {
				c, _, err := r.OpenSpeaker(ctx, desk.ID, CodecOpus)
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				d.set(func() {
					if d.execs != 0 {
						t.Errorf("%d execs are open", d.execs)
					}
				})
			})
		}
		wg.Wait()
		d.set(func() {
			if d.starts != starts {
				t.Errorf("%d starts, want %d", d.starts, starts)
			}
		})
	}
	listen(r, 1)
	listen(r, 1)
	d.set(func() { d.key = nil }) // the port ended
	listen(r, 2)
	r.Close()
	listen(newTestRunner(t, home, f, Config{}), 3) // a new node process has no key
}

func TestSpeakerProblemsOfThePort(t *testing.T) {
	f, d := soundFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	desk := runningDesktop(t, r)
	for name, tc := range map[string]struct {
		change func()
		want   error
		text   string
	}{
		"busy":               {func() { d.answer = "busy" }, ErrSoundPortBusy, ""},
		"no python3":         {func() { d.answer = "none" }, ErrNoSoundServer, ""},
		"error":              {func() { d.answer = "err no space" }, nil, "no space"},
		"hostile answer":     {func() { d.answer = strings.Repeat("\x01", 2000) }, nil, `\x01`},
		"endless answer":     {func() { d.answer = strings.Repeat("\x01", 1<<20) }, nil, "more than 4 KiB"},
		"no sound server":    {func() { d.status = "none" }, ErrNoSoundServer, ""},
		"helper error":       {func() { d.status = "err no start" }, nil, "no start"},
		"no codec":           {func() { d.status = "ok " }, nil, "ok"},
		"another codec":      {func() { d.status = "ok mp3" }, nil, "mp3"},
		"more words":         {func() { d.status = "ok opus pcm" }, nil, "opus pcm"},
		"status without end": {func() { d.status = strings.Repeat("x", 1<<20) }, nil, "no status"},
	} {
		t.Run(name, func(t *testing.T) {
			d.set(func() { d.answer, d.status, d.key = "", "", nil; tc.change() })
			for range MaxListeners + 1 { // each one gives its place back
				_, _, err := r.OpenSpeaker(t.Context(), desk.ID, CodecOpus)
				if err == nil || tc.want != nil && !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) || len(err.Error()) > 1200 {
					t.Fatalf("got %.300v", err)
				}
			}
		})
	}
}

// After "ok" the port is open. So in a den without a published port, each failed connection means that the node has no way,
// also when another computer answers at the address of the container. A new den has a way, so its client tries again.
func TestSpeakerWithoutAWayToThePort(t *testing.T) {
	answer := func(b []byte) func() (net.Conn, error) {
		return func() (net.Conn, error) {
			node, other := net.Pipe()
			go func() {
				defer other.Close()
				_, _ = other.Write(b)
				_ = other.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
				_, _ = io.Copy(io.Discard, other)
				_ = other.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
				_, _ = other.Write(b)
			}()
			return node, nil
		}
	}
	for name, other := range map[string]func() (net.Conn, error){
		"no answer":        func() (net.Conn, error) { return nil, errors.New("i/o timeout") },
		"ends at once":     answer(nil),
		"another protocol": answer([]byte("HTTP/1.1 400 Bad Request\r\n\r\n....")),
	} {
		t.Run(name, func(t *testing.T) {
			f, d := soundFake()
			r := newTestRunner(t, tempHome(t), f, Config{})
			desk := runningDesktop(t, r)
			d.set(func() { d.other = other })
			if _, _, err := r.OpenSpeaker(t.Context(), desk.ID, CodecOpus); err == nil || errors.Is(err, ErrNoSoundPort) {
				t.Errorf("a new den: %v", err)
			}
			f.mu.Lock()
			for _, c := range f.conts {
				c.spec.LoopbackPorts = []int{vncPort}
			}
			f.mu.Unlock()
			if _, _, err := r.OpenSpeaker(t.Context(), desk.ID, CodecOpus); !errors.Is(err, ErrNoSoundPort) {
				t.Errorf("an old den: %v", err)
			}
		})
	}
}

// The start reads some KiB of the den, and then the node gives it up.
func TestSoundStartReadsALimit(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			f := newFake()
			f.addContainer(backend.Container{ID: "c", Running: true})
			f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
				w := opts.Stdout
				if stream == "stderr" {
					w = opts.Stderr
				}
				if w == nil {
					t.Error("the engine discards it without a limit")
					return backend.ExecResult{}, nil
				}
				for n := 0; n < 1<<20; n += 1024 {
					if _, err := w.Write(make([]byte, 1024)); err != nil {
						return backend.ExecResult{}, err
					}
				}
				t.Error("the node reads more than 1 MiB")
				return backend.ExecResult{}, nil
			}
			if err := startSound(t.Context(), f, "c", "", make([]byte, 32)); err == nil {
				t.Error("no error")
			}
		})
	}
}

// teeConn is a connection that reads from r.
type teeConn struct {
	net.Conn
	r io.Reader
}

func (c teeConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// Another program can have the port. It gets no key, and the node believes nothing that it says.
func TestSoundPortOfAnotherProgram(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	for name, program := range map[string]func(c net.Conn){
		"gives the proof back": func(c net.Conn) {
			_, _ = c.Write(make([]byte, 32))
			msg := make([]byte, 96)
			_, _ = io.ReadFull(c, msg)
			_, _ = c.Write(msg[64:])
		},
		"makes a proof up": func(c net.Conn) {
			_, _ = c.Write(make([]byte, 32))
			_, _ = io.ReadFull(c, make([]byte, 96))
			_, _ = c.Write(make([]byte, 32))
		},
		"says nothing": func(c net.Conn) { _, _ = io.Copy(io.Discard, c) },
		"ends":         func(net.Conn) {},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.addContainer(backend.Container{ID: "c", Running: true})
			var got bytes.Buffer
			done := make(chan struct{})
			f.dialHook = func(context.Context, int) (net.Conn, error) {
				node, den := net.Pipe()
				go func() {
					defer close(done)
					defer den.Close()
					program(teeConn{den, io.TeeReader(den, &got)})
				}()
				return node, nil
			}
			c, err := dialSound(t.Context(), f, "c", key, "opus", 200*time.Millisecond)
			if err == nil {
				c.Close()
				t.Fatal("the node takes the program for the sound port")
			}
			<-done
			if bytes.Contains(got.Bytes(), key) {
				t.Fatal("the program got the key")
			}
		})
	}
}

// A clone keeps the files of its source, but its container has the ports of a new den.
func TestCloneOfAnOldDenHasTheSoundPort(t *testing.T) {
	r := newTestRunner(t, tempHome(t), newFake(), Config{})
	spec := r.containerSpec(store.Record{Den: model.Den{ID: "b", Kind: model.KindDesktop, Display: &model.Display{}}, Managed: true, ContainerImage: "knoll/clone:b"})
	if spec.Image != "knoll/clone:b" || !slices.Contains(spec.LoopbackPorts, soundPort) {
		t.Fatalf("image %q, ports %v", spec.Image, spec.LoopbackPorts)
	}
}

// soundDriver runs sound.py with libraries that open no sound, so it needs no sound server.
const soundDriver = `import ctypes, sys
class Lib:
    def __getattr__(self, name):
        f = type("F", (), {"__call__": lambda *a: None})()
        setattr(self, name, f)
        return f
ctypes.CDLL = lambda name: Lib()
exec(sys.argv.pop(1))`

// A custom image often has no /run/user/<uid>. The helper makes it, and does not say that the den has no sound server.
func TestSoundHelperMakesTheRuntimeFolder(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs python3")
	}
	bin, dir := t.TempDir(), filepath.Join(t.TempDir(), "user", "1000")
	if err := os.WriteFile(filepath.Join(bin, "pactl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-c", soundDriver, soundProgram, CodecPCM, images.SoundConfig)
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "XDG_RUNTIME_DIR=" + dir}
	if _, err := cmd.StdinPipe(); err != nil { // the helper ends with its stdin
		t.Fatal(err)
	}
	out, _ := cmd.CombinedOutput()
	if string(out) != "err no sound\n" {
		t.Fatalf("status %q", out)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime folder: %v %v", fi, err)
	}
}

// echoHelper is a sound helper that sends its arguments, then its stdin back.
const echoHelper = `import os, sys
os.write(1, ("ok " + sys.argv[1] + "\n").encode())
while b := os.read(0, 100):
    os.write(1, b)`

// realPort runs soundport.py on this computer.
type realPort struct {
	*fakeBackend
	t         *testing.T
	port, dir string
	program   string
	path      string                    // PATH of an exec; "": the one of the test
	way       func(c net.Conn) net.Conn // what is between the node and the port
	execs     atomic.Int32              // execs that did not end
}

func newRealPort(t *testing.T, times ...string) *realPort {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil || runtime.GOOS != "linux" {
		t.Skip("needs Linux and python3")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	program := strings.NewReplacer(times...).Replace(soundPortProgram)
	p := &realPort{fakeBackend: newFake(), t: t, port: port, dir: t.TempDir(), program: program}
	t.Cleanup(func() {
		if pid := p.pid(); pid > 1 {
			if proc, err := os.FindProcess(pid); err == nil {
				_ = proc.Kill()
			}
		}
	})
	return p
}

// Exec is like the one of an engine: the end of ctx ends only the call, and not the program.
func (p *realPort) Exec(ctx context.Context, _ string, opts backend.ExecOptions) (backend.ExecResult, error) {
	args := slices.Clone(opts.Cmd)
	args[3], args[4], args[5] = p.program, p.port, echoHelper
	if opts.Timeout > 0 {
		args = docker.TimeoutCmd(args, opts.Timeout)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "XDG_RUNTIME_DIR="+p.dir)
	if p.path != "" {
		cmd.Env = append(cmd.Env, "PATH="+p.path)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opts.Stdin, opts.Stdout, opts.Stdout
	p.execs.Add(1)
	done := make(chan error, 1)
	go func() {
		err := cmd.Run() // it waits until nobody has stdout and stderr
		p.execs.Add(-1)
		done <- err
	}()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return backend.ExecResult{ExitCode: exit.ExitCode()}, nil
		}
		return backend.ExecResult{}, err
	case <-ctx.Done():
		return backend.ExecResult{}, ctx.Err()
	}
}

func (p *realPort) Dial(ctx context.Context, _ string, _ int) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", "127.0.0.1:"+p.port)
	if err == nil && p.way != nil {
		c = p.way(c)
	}
	return c, err
}

func (p *realPort) pid() int {
	b, _ := os.ReadFile(filepath.Join(p.dir, "knoll-sound.pid"))
	n, _ := strconv.Atoi(string(b))
	return n
}

func (p *realPort) start(key []byte) {
	p.t.Helper()
	old := p.pid()
	if err := startSound(p.t.Context(), p, "c", "", key); err != nil {
		p.t.Fatal(err)
	}
	p.until("the server has no pid", func() bool { return p.pid() > 1 && p.pid() != old })
}

func (p *realPort) until(what string, ok func() bool) {
	p.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatal(what)
		}
	}
}

// talk checks that the connection reaches a helper.
func (p *realPort) talk(c *soundConn, text string) {
	p.t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, text); err != nil {
		p.t.Fatal(err)
	}
	got := make([]byte, len(text))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != text {
		p.t.Fatalf("the helper sent %q, %v; want %q", got, err, text)
	}
}

func (p *realPort) dial(key []byte) *soundConn {
	p.t.Helper()
	c, err := dialSound(p.t.Context(), p, "c", key, "opus", 10*time.Second)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { c.Conn.Close() })
	if line, err := c.r.ReadString('\n'); err != nil || line != "ok opus\n" {
		p.t.Fatalf("status %q %v", line, err)
	}
	return c
}

func running(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && !strings.Contains(string(b), ") Z ")
}

func TestSoundPortLeavesTheExec(t *testing.T) {
	p := newRealPort(t, "IDLE = 60", "IDLE = 1")
	key := []byte("a key that no other text contains")[:32]
	p.start(key)
	pid := p.pid()
	c := p.dial(key)
	p.talk(c, "hello")

	proc := "/proc/" + strconv.Itoa(pid)
	for fd := range 3 {
		if to, err := os.Readlink(proc + "/fd/" + strconv.Itoa(fd)); err != nil || to != "/dev/null" {
			t.Errorf("file %d of the server is %q, %v", fd, to, err)
		}
	}
	stat, _ := os.ReadFile(proc + "/stat")
	if f := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); f[3] != strconv.Itoa(pid) { // state, parent, group, session
		t.Errorf("the server is in session %s, want its own one %d", f[3], pid)
	}
	for _, name := range []string{"/cmdline", "/environ"} {
		if b, err := os.ReadFile(proc + name); err != nil || bytes.Contains(b, key) {
			t.Errorf("%s has the key, or an error: %v", name, err)
		}
	}
	files, _ := os.ReadDir(p.dir)
	for _, f := range files {
		if b, _ := os.ReadFile(filepath.Join(p.dir, f.Name())); bytes.Contains(b, key) {
			t.Errorf("the file %s has the key", f.Name())
		}
	}

	time.Sleep(2500 * time.Millisecond)
	if !running(pid) {
		t.Fatal("the server ended while a helper runs")
	}
	c.Conn.Close()
	p.until("the server stays after its last helper", func() bool { return !running(pid) })
}

func limitSoundStart(t *testing.T, d time.Duration) {
	old := soundStart
	t.Cleanup(func() { soundStart = old })
	soundStart = d
}

// A start that the node gives up leaves no program and no exec in the den, also when the program ignores SIGTERM.
func TestSoundStartEndsInTheDen(t *testing.T) {
	p := newRealPort(t)
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("needs timeout")
	}
	limitSoundStart(t, time.Second)
	p.program = "import signal, time\nsignal.signal(signal.SIGTERM, signal.SIG_IGN)\ntime.sleep(60)"
	if err := startSound(t.Context(), p, "c", "", make([]byte, 32)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	p.until("the program stays in the den", func() bool { return p.execs.Load() == 0 })
}

// The limit in the den and the one of the node end at the same moment, so the engine can report the first one.
func TestSoundStartThatTimedOutInTheDen(t *testing.T) {
	f := newFake()
	f.addContainer(backend.Container{ID: "c", Running: true})
	f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
		return backend.ExecResult{ExitCode: 124, TimedOut: true}, nil
	}
	if err := startSound(t.Context(), f, "c", "", make([]byte, 32)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

// The limit is for the start only: the port and its helpers go on after it.
func TestSoundPortOutlivesTheLimitOfItsStart(t *testing.T) {
	p := newRealPort(t)
	limitSoundStart(t, 2*time.Second)
	key := bytes.Repeat([]byte{6}, 32)
	p.start(key)
	if n := p.execs.Load(); n != 0 {
		t.Fatalf("%d execs are open", n)
	}
	pid, c := p.pid(), p.dial(key)
	time.Sleep(soundStart + 3*time.Second) // timeout kills 2 s after the limit
	if !running(pid) {
		t.Fatal("the port ended with the limit of its start")
	}
	p.talk(c, "old")
	p.talk(p.dial(key), "new")
}

// A custom image can have no timeout and no python3.
func TestSoundStartWithFewPrograms(t *testing.T) {
	for name, tc := range map[string]struct {
		programs []string
		want     error
	}{
		"no timeout":             {[]string{"python3"}, nil},
		"no python3":             {[]string{"timeout"}, ErrNoSoundServer},
		"no timeout, no python3": {nil, ErrNoSoundServer},
	} {
		t.Run(name, func(t *testing.T) {
			p := newRealPort(t)
			p.path = t.TempDir()
			for _, name := range tc.programs {
				file, err := exec.LookPath(name)
				if err != nil {
					t.Skip("needs " + name)
				}
				if err := os.Symlink(file, filepath.Join(p.path, name)); err != nil {
					t.Fatal(err)
				}
			}
			key := bytes.Repeat([]byte{7}, 32)
			if err := startSound(t.Context(), p, "c", "", key); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				p.talk(p.dial(key), "hello")
			}
		})
	}
}

func TestSoundPortWantsAProof(t *testing.T) {
	p := newRealPort(t, "WAIT = 5", "WAIT = 1")
	key := bytes.Repeat([]byte{3}, 32)
	p.start(key)
	silent := make([]net.Conn, 40) // more than the server keeps
	for i := range silent {
		c, err := p.Dial(t.Context(), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		silent[i] = c
	}
	p.talk(p.dial(key), "in between") // they take no place of the node

	for name, send := range map[string]func(c net.Conn){
		"missing": func(net.Conn) {},
		"wrong":   func(c net.Conn) { _, _ = c.Write(make([]byte, 96)) },
		"long":    func(c net.Conn) { _, _ = c.Write(make([]byte, 1<<20)) },
		"short":   func(c net.Conn) { _, _ = c.Write(make([]byte, 95)) },
		"slow": func(c net.Conn) {
			for range 95 {
				_, _ = c.Write([]byte{0})
				time.Sleep(50 * time.Millisecond)
			}
		},
		"the key itself": func(c net.Conn) { _, _ = c.Write(append(make([]byte, 64), key...)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := p.Dial(t.Context(), "", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			begin := time.Now()
			go send(c)
			got, err := io.ReadAll(c)
			var ne net.Error
			if len(got) != 32 || errors.As(err, &ne) && ne.Timeout() {
				t.Fatalf("got %d bytes, %v; want 32 random bytes and the end", len(got), err)
			}
			if d := time.Since(begin); d > 4*time.Second {
				t.Fatalf("the end came after %s", d)
			}
		})
	}
}

// changedConn changes the word opus on the way to the den.
type changedConn struct{ net.Conn }

func (c changedConn) Write(p []byte) (int, error) {
	return c.Conn.Write(bytes.ReplaceAll(p, []byte("opus"), []byte("evil")))
}

func TestSoundPortRefusesChangedWords(t *testing.T) {
	p := newRealPort(t)
	key := bytes.Repeat([]byte{4}, 32)
	p.start(key)
	p.way = func(c net.Conn) net.Conn { return changedConn{c} }
	if c, err := dialSound(t.Context(), p, "c", key, "opus", 10*time.Second); err == nil {
		c.Conn.Close()
		t.Fatal("the port takes words that the node did not send")
	}
	p.way = nil
	p.talk(p.dial(key), "good words")
}

// "ok" is a promise: a program that cannot write its number, for example on a full disk, says so and does not run.
func TestSoundPortSaysOkLast(t *testing.T) {
	p := newRealPort(t, "os.pwrite(lock,", "os.pwrite(9999,")
	if err := startSound(t.Context(), p, "c", "", make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "Bad file descriptor") {
		t.Fatalf("got %v", err)
	}
	p.until("the port is open after the error", func() bool { // the kernel can close it a moment after the exec
		c, err := p.Dial(t.Context(), "", 0)
		if err == nil {
			c.Close()
		}
		return err != nil
	})
	p.program = soundPortProgram
	key := bytes.Repeat([]byte{5}, 32)
	p.start(key)
	p.talk(p.dial(key), "space again")
}

// A node that restarted has no key: its new server takes the port from the old one, and a helper that runs goes on.
func TestSoundPortTakesOver(t *testing.T) {
	p := newRealPort(t)
	first, second := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	p.start(first)
	old, c := p.pid(), p.dial(first)
	p.start(second)
	if running(old) {
		t.Fatal("two servers run")
	}
	p.talk(p.dial(second), "new")
	p.talk(c, "old")
	if _, err := dialSound(t.Context(), p, "c", first, "opus", 2*time.Second); err == nil {
		t.Fatal("the old key works")
	}
}

func TestSoundPortBusy(t *testing.T) {
	p := newRealPort(t)
	l, err := net.Listen("tcp", ":"+p.port)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := startSound(t.Context(), p, "c", "", make([]byte, 32)); !errors.Is(err, ErrSoundPortBusy) {
		t.Fatalf("got %v", err)
	}
}
