package server

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testSelfCheck(url, dir string, stuck func(string)) SelfCheck {
	return SelfCheck{URL: url, Interval: 10 * time.Millisecond, Timeout: 200 * time.Millisecond, Failures: 3,
		DumpDir: dir, Log: slog.New(slog.DiscardHandler), Stuck: stuck}
}

// The incident state: the port listens, the kernel completes handshakes, but nothing calls accept.
func TestSelfCheckFindsListenerThatDoesNotAccept(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dir := t.TempDir()
	dumps := make(chan string, 2)
	done := make(chan struct{})
	go func() {
		testSelfCheck("http://"+ln.Addr().String(), dir, func(d string) { dumps <- d }).Run(t.Context())
		close(done)
	}()
	var dump string
	select {
	case dump = <-dumps:
	case <-time.After(10 * time.Second):
		t.Fatal("Stuck did not run for a listener that does not accept")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Stuck")
	}
	if len(dumps) != 0 {
		t.Fatal("Stuck ran twice")
	}
	if filepath.Dir(dump) != dir {
		t.Fatalf("dump %q is not in %s", dump, dir)
	}
	b, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"did not answer 3 probes in a row", "goroutine ", "TestSelfCheckFindsListenerThatDoesNotAccept"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("dump has no %q:\n%.400s", want, b)
		}
	}
}

func TestSelfCheckNeedsConsecutiveFailures(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1)%2 == 0 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok\n")
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var stuck atomic.Bool
	done := make(chan struct{})
	go func() {
		c := testSelfCheck(srv.URL, t.TempDir(), func(string) { stuck.Store(true) })
		c.Failures = 2
		c.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for n.Load() < 20 && time.Now().Before(deadline) && !stuck.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if stuck.Load() {
		t.Fatal("Stuck ran although no two probes in a row failed")
	}
	if n.Load() < 20 {
		t.Fatalf("only %d probes in 10 s", n.Load())
	}
}

func TestGoroutineDumpKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"hub-stuck-20250101-000000.000.txt", "hub-stuck-20250102-000000.000.txt", "hub-stuck-20250103-000000.000.txt",
		"hub-stuck-20250104-000000.000.txt", "hub-stuck-20250105-000000.000.txt", "desktop.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dump, err := writeGoroutineDump(dir, 4, io.EOF)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"hub-stuck-20250101-000000.000.txt"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s stays: %v", gone, err)
		}
	}
	for _, kept := range []string{"hub-stuck-20250102-000000.000.txt", "hub-stuck-20250105-000000.000.txt", "desktop.log", filepath.Base(dump)} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Errorf("%s is gone: %v", kept, err)
		}
	}
}
