package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// streamFrame is one frame of an exec stream: 1 is stdout, 2 is stderr.
func streamFrame(stream byte, data string) []byte {
	b := binary.BigEndian.AppendUint32([]byte{stream, 0, 0, 0}, uint32(len(data)))
	return append(b, data...)
}

func TestStatusKeepsOnlySomeEarlyData(t *testing.T) {
	early := streamFrame(1, strings.Repeat("x", 32<<10))
	ok := streamFrame(2, "knoll-snd ok 7 opus\n")

	d := demux{r: bufio.NewReader(bytes.NewReader(bytes.Join([][]byte{early, early, ok}, nil)))}
	if s, err := d.status("knoll-snd "); err != nil || s != "ok 7 opus" {
		t.Fatalf("status %q %v", s, err)
	}
	if got, _ := io.ReadAll(&d); len(got) != 64<<10 {
		t.Fatalf("%d bytes after the status, want the 64 KiB before it", len(got))
	}

	d = demux{r: bufio.NewReader(bytes.NewReader(bytes.Repeat(early, 256)))}
	if s, err := d.status("knoll-snd "); err == nil || !strings.Contains(err.Error(), "before its status") {
		t.Fatalf("status %q %v", s, err)
	}
	if len(d.pending) > maxEarly {
		t.Fatalf("kept %d bytes", len(d.pending))
	}
}

// A program that ends without a status gives its last words, but not a log of its own.
func TestStatusErrorIsShort(t *testing.T) {
	text := streamFrame(2, strings.Repeat("\x01", 4000))
	d := demux{r: bufio.NewReader(bytes.NewReader(bytes.Join([][]byte{text, streamFrame(2, strings.Repeat("\x01", 32<<10))}, nil)))}
	_, err := d.status("knoll-snd ")
	if err == nil || !strings.Contains(err.Error(), "relay ended: \x01") || len(err.Error()) > 300 {
		t.Fatalf("an error of %d bytes", len(fmt.Sprint(err)))
	}
}

// The programs of Knoll write only some lines to stderr. More ends the stream, in frames of each size.
func TestStreamEndsAfterMuchStderr(t *testing.T) {
	ok := streamFrame(2, "knoll-fwd ok 7\n")
	for _, size := range []int{1, 64, 65, 32 << 10} {
		noise := streamFrame(2, strings.Repeat("e", size))
		many := bytes.Repeat(noise, 2*maxNoise/len(noise)+2)

		d := demux{r: bufio.NewReader(bytes.NewReader(slices.Concat(ok, many, streamFrame(1, "late"))))}
		if _, err := d.status("knoll-fwd "); err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(&d); err == nil || !strings.Contains(err.Error(), "stderr") || len(got) != 0 {
			t.Errorf("frames of %d bytes after the status: %q %v", size, got, err)
		}

		lines := bytes.Repeat(streamFrame(2, strings.Repeat("e", size-1)+"\n"), 2*maxNoise/len(noise)+2)
		d = demux{r: bufio.NewReader(bytes.NewReader(slices.Concat(lines, ok)))}
		if s, err := d.status("knoll-fwd "); err == nil || !strings.Contains(err.Error(), "stderr") {
			t.Errorf("lines of %d bytes before the status: %q %v", size, s, err)
		}
	}

	// A traceback and the end mark of a relay are no noise.
	d := demux{r: bufio.NewReader(bytes.NewReader(slices.Concat(ok, streamFrame(2, strings.Repeat("e", 4000)),
		streamFrame(1, "data"), streamFrame(2, "knoll-fwd eof 4\n"))))}
	if _, err := d.status("knoll-fwd "); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(&d); string(got) != "data" || err != nil {
		t.Fatalf("%q %v", got, err)
	}
}

// execEngine is an engine with one container. users gets the user of each exec. stream answers the start of an exec.
func execEngine(t *testing.T, stream func(n int32, c net.Conn)) (b *Backend, users chan string) {
	t.Helper()
	users = make(chan string, 8)
	var starts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Api-Version", "1.48")
		switch {
		case strings.HasSuffix(req.URL.Path, "/_ping"):
		case strings.HasSuffix(req.URL.Path, "/containers/c1/exec"):
			var body struct{ User string }
			_ = json.NewDecoder(req.Body).Decode(&body)
			users <- body.User
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"Id":"e1"}`)
		case strings.HasSuffix(req.URL.Path, "/start"):
			_, _ = io.Copy(io.Discard, req.Body)
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			stream(starts.Add(1), c)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	b, err := New(strings.Replace(srv.URL, "http://", "tcp://", 1))
	if err != nil {
		t.Fatal(err)
	}
	return b, users
}

const upgraded = "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"

// The container gives the pid of the kill, so the kill has only the rights of the program.
func TestStreamKillsAsItsUser(t *testing.T) {
	b, users := execEngine(t, func(n int32, c net.Conn) {
		_, _ = io.WriteString(c, upgraded)
		if n == 1 {
			_, _ = c.Write(streamFrame(2, "knoll-snd ok 42 opus\n"))
			_, _ = io.Copy(io.Discard, c)
		}
	})
	c, status, err := b.Stream(t.Context(), "c1", backend.StreamOptions{Name: "sound helper", Prefix: "knoll-snd ", User: "knoll", Cmd: []string{"x"}})
	if err != nil || status != "ok 42 opus" {
		t.Fatalf("%q %v", status, err)
	}
	_ = c.Close()
	for _, what := range []string{"program", "kill"} {
		select {
		case u := <-users:
			if u != "knoll" {
				t.Fatalf("the %s runs as %q", what, u)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no exec for the %s", what)
		}
	}
}

// An engine that hangs: the start gives up at the limit and closes its connection, so the exec has no stdin.
func TestStreamGivesUp(t *testing.T) {
	defer func(d time.Duration) { forwardHandshake = d }(forwardHandshake)
	forwardHandshake = 100 * time.Millisecond
	for name, first := range map[string]string{"before the start": "", "before the status": upgraded} {
		t.Run(name, func(t *testing.T) {
			closed := make(chan struct{})
			b, _ := execEngine(t, func(_ int32, c net.Conn) {
				_, _ = io.WriteString(c, first)
				_, _ = io.Copy(io.Discard, c)
				close(closed)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, _, err := b.Stream(ctx, "c1", backend.StreamOptions{Name: "sound helper", Prefix: "knoll-snd ", Cmd: []string{"x"}})
			if err == nil || !strings.Contains(err.Error(), "no answer in 100ms") {
				t.Fatalf("got %v", err)
			}
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("the connection to the engine stays open")
			}
		})
	}
}
