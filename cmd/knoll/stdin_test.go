package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// signalContext is the context of main. send ends it as a signal does.
func signalContext(t *testing.T) (ctx context.Context, send func(os.Signal)) {
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	return ctx, func(s os.Signal) { cancel(errors.New(s.String() + " signal received")) }
}

// readsInput are the commands that send their input to a node. sent is what the node took. "": nothing.
var readsInput = map[string]struct {
	args []string
	sent func(h *importHub) string
}{
	"den input": {[]string{"den", "input", "desk", "type", "--file", "-"}, func(h *importHub) string {
		var s string
		for _, r := range h.node.Inputs() {
			s += r.Text
		}
		return s
	}},
	"den exec": {[]string{"den", "exec", "-i", "dev", "--", "cat"}, func(h *importHub) string {
		var s string
		for _, r := range h.node.Execs() {
			s += "cat: " + r.Stdin
		}
		return s
	}},
	"den cp":        {[]string{"den", "cp", "-", "dev:notes.txt"}, notes},
	"fs cp to root": {[]string{"fs", "cp", "--root", "-", "dev:notes.txt"}, notes},
	"den import": {[]string{"den", "import", "--local", "-"}, func(h *importHub) string {
		var s string
		for _, r := range h.node.Imports() {
			s += r.Body
		}
		return s
	}},
}

// inputArgs is a command of readsInput for the hub at url.
func inputArgs(args []string, url string) []string {
	return slices.Concat(args[:2], []string{"--url", url}, args[2:])
}

const oldNotes = "the old notes"

func notes(h *importHub) string {
	b, _ := h.node.File("n1", "aaaaaaaaaaaa", "/home/knoll/notes.txt")
	if string(b) == oldNotes {
		return ""
	}
	return string(b)
}

// inputHub is a real local hub before a fake node that has the file notes.txt in the den dev.
func inputHub(t *testing.T) *importHub {
	t.Helper()
	h := newImportHub(t, false)
	h.node.SetFile("n1", "aaaaaaaaaaaa", "/home/knoll/notes.txt", []byte(oldNotes))
	return h
}

// halfInput gives a text and then the end of the input, before the signal arrives.
type halfInput struct {
	io.Reader
	signal func()
}

func (in *halfInput) Read(p []byte) (int, error) {
	n, err := in.Reader.Read(p)
	if err != nil {
		time.AfterFunc(20*time.Millisecond, in.signal)
	}
	return n, err
}

// On a Windows console, Ctrl-C ends the input before the signal arrives. In a pipeline, Ctrl-C can end the program before
// knoll first. The half input never counts as a complete one.
func TestCtrlCThatEndsTheInputFirst(t *testing.T) {
	oldDelay, oldGap := signalDelay, inputGap
	t.Cleanup(func() { signalDelay, inputGap = oldDelay, oldGap })
	for kind, tty := range map[string]bool{"terminal": true, "pipe": false} {
		signalDelay, inputGap = time.Millisecond, time.Millisecond
		if tty {
			signalDelay = 10 * time.Second
		} else {
			inputGap = 10 * time.Second
		}
		for name, c := range readsInput {
			t.Run(kind+"/"+name, func(t *testing.T) {
				defer setTTY(tty, tty)()
				h := inputHub(t)
				ctx, send := signalContext(t)
				in := &halfInput{strings.NewReader("half"), func() { send(os.Interrupt) }}
				r := runCLIContext(t, ctx, h.home, "127.0.0.1:1", "", in, inputArgs(c.args, h.url)...)
				if ee, ok := errors.AsType[*exitError](r.err); !ok || ee.code != exitInterrupted {
					t.Errorf("got %+v, want the exit code %d", r, exitInterrupted)
				}
				if got := c.sent(h); got != "" {
					t.Errorf("the node took %q", got)
				}
			})
		}
	}
}

// An input without a signal arrives complete, also an empty and a large one.
func TestInputArrivesComplete(t *testing.T) {
	large := strings.Repeat("0123456789abcdef", 5<<16) // 5 MiB
	for name, c := range readsInput {
		inputs := map[string]string{"empty": "", "text": "a\n\nb", "large": large}
		if name == "den input" { // it takes no empty text and at most 10,000 characters
			inputs = map[string]string{"text": "a\n\nb"}
		}
		for size, text := range inputs {
			t.Run(name+"/"+size, func(t *testing.T) {
				h := inputHub(t)
				r := runCLIContext(t, t.Context(), h.home, "127.0.0.1:1", "", strings.NewReader(text), inputArgs(c.args, h.url)...)
				want := text
				if name == "den exec" {
					want = "cat: " + text
				}
				if got := c.sent(h); r.err != nil || got != want {
					t.Errorf("error %v, the node took %d bytes, want %d", r.err, len(got), len(want))
				}
			})
		}
	}
}

// The read that waits goes on after the signal. It never writes into the buffer of its caller, which another request can
// use then.
func TestReadAfterTheSignalKeepsItsBytes(t *testing.T) {
	ctx, send := signalContext(t)
	pr, pw := io.Pipe()
	cmd := askingCommand(ctx, pr)
	in := newInput(ctx, cmd)
	p := []byte("....")
	go func() { _, _ = pw.Write([]byte("ab")) }()
	if n, err := in.Read(p); n != 2 || err != nil || string(p) != "ab.." {
		t.Fatalf("read %d %v %q", n, err, p)
	}
	time.AfterFunc(10*time.Millisecond, func() { send(os.Interrupt) })
	wantExitCode(t, exitInterrupted, func() error { _, err := in.Read(p); return err })
	if _, err := pw.Write([]byte("late")); err != nil {
		t.Fatal(err)
	}
	wantExitCode(t, exitInterrupted, func() error { _, err := in.Read(p); return err })
	if !bytes.Equal(p, []byte("ab..")) {
		t.Errorf("the buffer has %q", p)
	}
}

// A signal after the end of the input: the hub has all of it, so the command does not say that nothing changed.
func TestSignalAfterTheInput(t *testing.T) {
	for name, what := range map[string]string{"den cp": "the new file", "fs cp to root": "the new file", "den import": "the den"} {
		for sig, code := range map[os.Signal]int{os.Interrupt: exitInterrupted, syscall.SIGTERM: exitTerminated} {
			t.Run(name+"/"+sig.String(), func(t *testing.T) {
				h := inputHub(t)
				hub, err := url.Parse(h.url)
				if err != nil {
					t.Fatal(err)
				}
				ctx, send := signalContext(t)
				proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(hub) }}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet || r.Method == http.MethodHead {
						proxy.ServeHTTP(w, r)
						return
					}
					if b, err := io.ReadAll(r.Body); err != nil || string(b) != "all of it" {
						t.Errorf("%s %s: the hub got %q, %v", r.Method, r.URL.Path, b, err)
					}
					send(sig)
					<-r.Context().Done()
				}))
				t.Cleanup(srv.Close)
				r := runCLIContext(t, ctx, h.home, "127.0.0.1:1", "", strings.NewReader("all of it"), inputArgs(readsInput[name].args, srv.URL)...)
				if ee, ok := errors.AsType[*exitError](r.err); !ok || ee.code != code {
					t.Fatalf("got %+v, want the exit code %d", r, code)
				}
				if want := "canceled, but the command sent all of the input: " + what + " can be there"; r.err.Error() != want {
					t.Errorf("error %q, want %q", r.err, want)
				}
			})
		}
	}
}
