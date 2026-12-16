package engine

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// artifact is a pinned download. Exactly one of SHA256 and SHA512 is set.
type artifact struct {
	Name   string // file name in the download directory
	URL    string
	SHA256 string
	SHA512 string
	Size   int64 // expected size, for progress
}

func (a artifact) hasher() (hash.Hash, string) {
	if a.SHA512 != "" {
		return sha512.New(), strings.ToLower(a.SHA512)
	}
	return sha256.New(), strings.ToLower(a.SHA256)
}

var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
		ReadBufferSize:        256 << 10,
	},
}

// fetchParallel is how many artifacts download at the same time.
var fetchParallel = 3

// copyBuffer is the read and write size of a download.
const copyBuffer = 1 << 20

// verifyFile checks the checksum of a file.
func verifyFile(path string, a artifact) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h, want := a.hasher()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", a.Name, got, want)
	}
	return nil
}

// fetch downloads a to dir and verifies it. A verified file is reused and a
// partial download (".part") is resumed with an HTTP range request; a
// canceled download keeps its ".part". t (may be nil) gets the bytes of
// step id.
func fetch(ctx context.Context, a artifact, dir string, t *tracker, id string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	final := filepath.Join(dir, a.Name)
	if _, err := os.Stat(final); err == nil {
		if err := verifyFile(final, a); err == nil {
			return final, nil
		}
		os.Remove(final)
	}
	part := final + ".part"
	var offset int64
	if st, err := os.Stat(part); err == nil {
		offset = st.Size()
	}
	if a.Size > 0 && offset > a.Size {
		os.Remove(part)
		offset = 0
	}
	t.resumed(id, offset)
	if err := download(ctx, a, part, offset, t, id); err != nil {
		return "", err
	}
	if err := verifyFile(part, a); err != nil {
		os.Remove(part)
		return "", err
	}
	if err := os.Rename(part, final); err != nil {
		return "", err
	}
	return final, nil
}

func download(ctx context.Context, a artifact, part string, offset int64, t *tracker, id string) error {
	if a.Size > 0 && offset == a.Size {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", a.Name, err)
	}
	defer resp.Body.Close()
	flags := os.O_CREATE | os.O_WRONLY
	switch {
	case resp.StatusCode == http.StatusPartialContent && offset > 0:
		flags |= os.O_APPEND
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0:
		return nil // the part file is complete; verification decides
	case resp.StatusCode == http.StatusOK:
		flags |= os.O_TRUNC
		if offset > 0 {
			t.resumed(id, 0) // the server ignored the range
		}
	default:
		return fmt.Errorf("download %s: %s", a.Name, resp.Status)
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	_, err = io.CopyBuffer(f, &countingReader{r: resp.Body, t: t, id: id}, make([]byte, copyBuffer))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("download %s: %w", a.Name, err)
	}
	return nil
}

// countingReader reports every read to the tracker.
type countingReader struct {
	r  io.Reader
	t  *tracker
	id string
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.t.received(c.id, int64(n))
	}
	return n, err
}

// fetchItem is one artifact for fetchAll, with its progress step.
type fetchItem struct {
	id string
	a  artifact
}

// fetchAll downloads fetchParallel artifacts at a time and returns their paths in order.
// The first error cancels the other downloads.
func fetchAll(ctx context.Context, items []fetchItem, dir string, t *tracker) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	paths := make([]string, len(items))
	errs := make([]error, len(items))
	sem := make(chan struct{}, fetchParallel)
	var wg sync.WaitGroup
	for i, it := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-sem }()
			t.begin(it.id)
			p, err := fetch(ctx, it.a, dir, t, it.id)
			if err != nil {
				errs[i] = err
				cancel()
				return
			}
			t.done(it.id)
			paths[i] = p
		}()
	}
	wg.Wait()
	// Report the cause, not the cancellations it caused.
	var first error
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return nil, err
		}
		if first == nil {
			first = err
		}
	}
	if first != nil {
		return nil, first
	}
	return paths, nil
}
