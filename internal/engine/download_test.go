package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func serve(t *testing.T, body []byte) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var hits atomic.Int32
	var lastRange atomic.Value
	lastRange.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastRange.Store(r.Header.Get("Range"))
		http.ServeContent(w, r, "blob", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &lastRange
}

func sum256(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func sum512(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }

// throttled serves files by path at bytesPerSec per connection, with range
// requests. It records the ranges and the most connections at one time.
type throttled struct {
	files       map[string][]byte
	bytesPerSec int
	mu          sync.Mutex
	active, max int
	ranges      []string
}

func (s *throttled) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, ok := s.files[strings.TrimPrefix(r.URL.Path, "/")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	s.active++
	s.max = max(s.max, s.active)
	if rg := r.Header.Get("Range"); rg != "" {
		s.ranges = append(s.ranges, r.URL.Path+" "+rg)
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}()
	http.ServeContent(&slowWriter{ResponseWriter: w, ctx: r.Context(), rate: s.bytesPerSec}, r, "f", time.Time{}, bytes.NewReader(body))
}

type slowWriter struct {
	http.ResponseWriter
	ctx  context.Context
	rate int
}

func (w *slowWriter) Write(p []byte) (int, error) {
	const chunk = 16 << 10
	n := 0
	for len(p) > 0 {
		k := min(chunk, len(p))
		if _, err := w.ResponseWriter.Write(p[:k]); err != nil {
			return n, err
		}
		w.ResponseWriter.(http.Flusher).Flush()
		n += k
		p = p[k:]
		select {
		case <-w.ctx.Done():
			return n, w.ctx.Err()
		case <-time.After(time.Duration(float64(k) / float64(w.rate) * float64(time.Second))):
		}
	}
	return n, nil
}

// blobs returns n artifacts of size bytes each, served by a throttled server.
func blobs(t *testing.T, n, size, rate int) (*throttled, []fetchItem, []stepSpec) {
	t.Helper()
	s := &throttled{files: map[string][]byte{}, bytesPerSec: rate}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	var items []fetchItem
	var specs []stepSpec
	for i := range n {
		body := bytes.Repeat([]byte{byte('a' + i)}, size)
		name := fmt.Sprintf("blob%d", i)
		s.files[name] = body
		id := fmt.Sprintf("b%d", i)
		items = append(items, fetchItem{id, artifact{Name: name, URL: srv.URL + "/" + name, SHA256: sum256(body), Size: int64(size)}})
		specs = append(specs, stepSpec{id: id, label: name, bytes: int64(size)})
	}
	return s, items, specs
}

func TestFetchVerifies(t *testing.T) {
	body := bytes.Repeat([]byte("knoll"), 100000)
	srv, hits, _ := serve(t, body)
	dir := t.TempDir()
	a := artifact{Name: "blob", URL: srv.URL, SHA512: sum512(body), Size: int64(len(body))}
	tr := newTracker([]stepSpec{{id: "blob", label: "blob", bytes: a.Size}})
	p, err := fetch(context.Background(), a, dir, tr, "blob")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, body) || tr.snapshot().BytesDone != int64(len(body)) {
		t.Fatalf("content or progress wrong (progress %d)", tr.snapshot().BytesDone)
	}
	// A verified file is reused without a request.
	if _, err := fetch(context.Background(), a, dir, nil, ""); err != nil || hits.Load() != 1 {
		t.Fatalf("reuse: err %v, hits %d", err, hits.Load())
	}
}

func TestFetchChecksumMismatch(t *testing.T) {
	body := []byte("tampered")
	srv, _, _ := serve(t, body)
	dir := t.TempDir()
	a := artifact{Name: "blob", URL: srv.URL, SHA256: sum256([]byte("original"))}
	_, err := fetch(context.Background(), a, dir, nil, "")
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want checksum error, got %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("bad download left files: %v", entries)
	}
}

func TestFetchResumes(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789"), 5000)
	srv, _, lastRange := serve(t, body)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "blob.part"), body[:12345], 0o644); err != nil {
		t.Fatal(err)
	}
	a := artifact{Name: "blob", URL: srv.URL, SHA256: sum256(body), Size: int64(len(body))}
	p, err := fetch(context.Background(), a, dir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if lastRange.Load() != "bytes=12345-" {
		t.Fatalf("range %q", lastRange.Load())
	}
	if got, _ := os.ReadFile(p); !bytes.Equal(got, body) {
		t.Fatal("resumed file differs")
	}
}

func TestFetchCanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := fetch(ctx, artifact{Name: "x", URL: srv.URL, SHA256: sum256(nil)}, t.TempDir(), nil, ""); err == nil {
		t.Fatal("want error on cancel")
	}
}

// Four downloads run three at a time; a cancel keeps the parts and the next
// run resumes them with range requests and verifies the checksums.
func TestFetchAllParallelCancelResume(t *testing.T) {
	const size = 4 << 20
	s, items, specs := blobs(t, 4, size, 4<<20) // 1 s per file
	dir := t.TempDir()
	tr := newTracker(specs)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := fetchAll(ctx, items, dir, tr)
		done <- err
	}()
	for tr.snapshot().BytesPerSec == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	p := tr.snapshot()
	active := 0
	for _, st := range p.Steps {
		if st.State == model.StepActive {
			active++
		}
	}
	if active != 3 || p.BytesPerSec <= 0 || p.EtaSec <= 0 {
		t.Fatalf("want 3 active downloads with a speed and an ETA: %+v", p)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fetchAll: %v", err)
	}
	parts, _ := filepath.Glob(filepath.Join(dir, "*.part"))
	if len(parts) != 3 {
		t.Fatalf("a cancel keeps the partial downloads, got %v", parts)
	}
	// The server notices the closed connections a little after the client:
	// wait for that, so the count below sees only the resumed run.
	for deadline := time.Now().Add(5 * time.Second); ; {
		s.mu.Lock()
		n := s.active
		if n == 0 {
			s.max = 0
		}
		s.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server still serves %d canceled downloads", n)
		}
		time.Sleep(5 * time.Millisecond)
	}

	tr2 := newTracker(specs)
	paths, err := fetchAll(context.Background(), items, dir, tr2)
	if err != nil {
		t.Fatal(err)
	}
	for i, path := range paths {
		if got, _ := os.ReadFile(path); !bytes.Equal(got, s.files[fmt.Sprintf("blob%d", i)]) {
			t.Fatalf("%s differs", path)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.max != 3 {
		t.Fatalf("want at most 3 connections at a time, saw %d", s.max)
	}
	if len(s.ranges) != 3 {
		t.Fatalf("want 3 resumed downloads, got ranges %v", s.ranges)
	}
	if p := tr2.snapshot(); p.Percent < 99.9 || p.BytesDone != 4*size {
		t.Fatalf("after resume: %+v", p)
	}
}

func TestFetchAllFirstErrorWins(t *testing.T) {
	_, items, specs := blobs(t, 3, 256<<10, 1<<20)
	items[1].a.SHA256 = sum256([]byte("other"))
	_, err := fetchAll(context.Background(), items, t.TempDir(), newTracker(specs))
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("want the checksum error, got %v", err)
	}
}

// Parallel downloads beat one at a time when each connection is slow, as
// with the upstream hosts. Logs the numbers.
func TestFetchAllSpeedup(t *testing.T) {
	if testing.Short() {
		t.Skip("timing test")
	}
	const size, rate = 2 << 20, 4 << 20 // 0.5 s per file
	timeIt := func(parallel int) time.Duration {
		_, items, specs := blobs(t, 4, size, rate)
		old := fetchParallel
		fetchParallel = parallel
		defer func() { fetchParallel = old }()
		start := time.Now()
		if _, err := fetchAll(context.Background(), items, t.TempDir(), newTracker(specs)); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	one, three := timeIt(1), timeIt(3)
	mbps := func(d time.Duration) float64 { return 4 * size / d.Seconds() / (1 << 20) }
	t.Logf("4 x 2 MB at 4 MB/s per connection: one at a time %v (%.1f MB/s), three at a time %v (%.1f MB/s)",
		one.Round(time.Millisecond), mbps(one), three.Round(time.Millisecond), mbps(three))
	if three > one*3/4 {
		t.Fatalf("parallel %v is not faster than serial %v", three, one)
	}
}

// KNOLL_DOWNLOAD_BENCH=dir downloads the real pinned Linux x86_64
// artifacts one at a time and three at a time, and logs the speeds.
func TestDownloadBench(t *testing.T) {
	dir := os.Getenv("KNOLL_DOWNLOAD_BENCH")
	if dir == "" {
		t.Skip("set KNOLL_DOWNLOAD_BENCH to a scratch directory")
	}
	vm, _ := debianArtifact("x86_64")
	da, _ := dockerArtifact("x86_64")
	ga, _ := gvisorArtifact("x86_64")
	items := []fetchItem{{"image", vm}, {"docker", da}, {"gvisor", ga}, {"alpine", alpineArtifact()}}
	var specs []stepSpec
	var total int64
	for _, it := range items {
		specs = append(specs, stepSpec{id: it.id, label: it.id, bytes: it.a.Size})
		total += it.a.Size
	}
	for _, parallel := range []int{1, 3} {
		d := filepath.Join(dir, fmt.Sprint(parallel))
		os.RemoveAll(d)
		fetchParallel = parallel
		start := time.Now()
		if _, err := fetchAll(context.Background(), items, d, newTracker(specs)); err != nil {
			t.Fatal(err)
		}
		el := time.Since(start)
		t.Logf("parallel=%d: %d MB in %v = %.1f MB/s", parallel, total>>20, el.Round(time.Second), float64(total)/el.Seconds()/(1<<20))
		os.RemoveAll(d)
	}
	fetchParallel = 3

	// Cancel after a few seconds, then resume: the parts stay and the second
	// run asks only for the rest.
	d := filepath.Join(dir, "resume")
	os.RemoveAll(d)
	defer os.RemoveAll(d)
	tr := newTracker(specs)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	_, err := fetchAll(ctx, items, d, tr)
	cancel()
	p := tr.snapshot()
	t.Logf("canceled after 8 s: %v, %d MB on disk, speed %.1f MB/s, %d s left", err, p.BytesDone>>20, float64(p.BytesPerSec)/(1<<20), p.EtaSec)
	parts, _ := filepath.Glob(filepath.Join(d, "*.part"))
	for _, part := range parts {
		st, _ := os.Stat(part)
		t.Logf("  kept %s: %d MB", filepath.Base(part), st.Size()>>20)
	}
	tr = newTracker(specs)
	start := time.Now()
	if _, err := fetchAll(context.Background(), items, d, tr); err != nil {
		t.Fatal(err)
	}
	t.Logf("resumed: the rest in %v, all checksums verified", time.Since(start).Round(time.Second))
}
