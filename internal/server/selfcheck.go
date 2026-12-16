package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
)

// SelfCheck probes the local listener of this process with a real request
// on a new connection, so a listener that stopped accepting (the kernel then
// queues connections until its backlog is full) counts as down.
type SelfCheck struct {
	URL      string        // base URL of the local listener
	Interval time.Duration // between probes
	Timeout  time.Duration // of one probe
	Failures int           // consecutive failed probes before Stuck
	DumpDir  string        // the goroutine dump goes here (the logs folder)
	Log      *slog.Logger
	// Stuck runs once, after Failures consecutive failed probes, with the
	// path of the goroutine dump ("" when it could not be written).
	Stuck func(dump string)
}

// Self-check defaults: a hub that does not answer /healthz for 2 minutes is stuck.
const (
	SelfCheckInterval = 30 * time.Second
	SelfCheckTimeout  = 10 * time.Second
	SelfCheckFailures = 4
	selfCheckDumpKeep = 5 // newest dumps kept in DumpDir
	selfCheckDumpGlob = "hub-stuck-*.txt"
)

// Run probes every Interval until ctx ends or Stuck has run.
func (c SelfCheck) Run(ctx context.Context) {
	client := &http.Client{
		Timeout:   c.Timeout,
		Transport: &http.Transport{DisableKeepAlives: true}, // every probe goes through accept; no proxy
	}
	defer client.CloseIdleConnections()
	t := time.NewTicker(c.Interval)
	defer t.Stop()
	failed := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		err := probe(ctx, client, c.URL)
		if ctx.Err() != nil {
			return
		}
		// Logs go on their own goroutines: a log writer that blocks must not stop the check.
		if err == nil {
			if failed > 0 {
				go c.Log.Info("hub self-check: the local listener answers again", "failed_probes", failed)
			}
			failed = 0
			continue
		}
		failed++
		if failed < c.Failures {
			go c.Log.Warn("hub self-check failed", "url", c.URL, "failed_probes", failed, "err", err)
			continue
		}
		dump, derr := writeGoroutineDump(c.DumpDir, failed, err)
		go c.Log.Error("hub self-check: the local listener does not answer; restarting", "url", c.URL,
			"failed_probes", failed, "err", err, "goroutine_dump", dump, "dump_err", derr)
		c.Stuck(dump)
		return
	}
}

func probe(ctx context.Context, client *http.Client, base string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
		return fmt.Errorf("healthz: %s %q", resp.Status, body)
	}
	return nil
}

// writeGoroutineDump writes the stacks of every goroutine to dir/hub-stuck-<time>.txt
// and keeps only the newest selfCheckDumpKeep dumps.
func writeGoroutineDump(dir string, failed int, cause error) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	now := time.Now()
	path := filepath.Join(dir, "hub-stuck-"+now.Format("20060102-150405.000")+".txt")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(f, "Knoll %s: the local listener did not answer %d probes in a row (last error: %v) at %s.\n\n",
		buildinfo.Version, failed, cause, now.Format(time.RFC3339))
	err = errors.Join(pprof.Lookup("goroutine").WriteTo(f, 2), f.Close())
	pruneDumps(dir)
	return path, err
}

func pruneDumps(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, selfCheckDumpGlob))
	if len(old) <= selfCheckDumpKeep {
		return
	}
	slices.Sort(old) // the names sort by time
	for _, p := range old[:len(old)-selfCheckDumpKeep] {
		os.Remove(p)
	}
}
