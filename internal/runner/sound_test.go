package runner

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// pipeConn is the stream of a sound helper.
type pipeConn struct{ net.Conn }

func (pipeConn) CloseWrite() error { return nil }

// soundFake is an engine whose dens have a sound server. The helper ends of the streams come on the channel.
func soundFake() (*fakeBackend, chan net.Conn) {
	f := seedImages(newFake())
	helpers := make(chan net.Conn, 2*MaxListeners)
	f.streamHook = func(opts backend.StreamOptions) (backend.Conn, string, error) {
		a, b := net.Pipe()
		helpers <- b
		return pipeConn{a}, "ok 42 " + opts.Cmd[4], nil
	}
	return f, helpers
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
	f, helpers := soundFake()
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
	helper := <-helpers
	_ = helper.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := helper.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timeout") {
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
	if string(out) != "knoll-snd err no sound\n" {
		t.Fatalf("status %q", out)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime folder: %v %v", fi, err)
	}
}

// A helper that does not start gives its place back. The status comes from the den, so any text can come.
func TestSpeakerHelperAnswers(t *testing.T) {
	f, _ := soundFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	desk := runningDesktop(t, r)
	for _, tc := range []struct {
		status string
		ran    bool
		none   bool
	}{
		{"none", false, true},
		{"err the sound server did not start", false, false},
		{"", false, false},
		{"ok 42", true, false},
		{"ok 42 mp3", true, false},
		{"ok 42 opus pcm", true, false},
	} {
		f.mu.Lock()
		f.streamHook = func(backend.StreamOptions) (backend.Conn, string, error) {
			if !tc.ran {
				return nil, tc.status, nil
			}
			a, _ := net.Pipe()
			return pipeConn{a}, tc.status, nil
		}
		f.mu.Unlock()
		for range MaxListeners + 1 {
			_, _, err := r.OpenSpeaker(ctx, desk.ID, CodecOpus)
			if err == nil || errors.Is(err, ErrNoSoundServer) != tc.none || errors.Is(err, ErrTooManyListeners) {
				t.Fatalf("status %q: %v", tc.status, err)
			}
		}
	}
}
