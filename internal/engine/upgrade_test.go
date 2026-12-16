package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const oldDaemonJSON = `{"runtimes":{"runsc":{"path":"/opt/knoll-engine/bin/runsc","runtimeArgs":["--platform=systrap"]}}}`

// fakeDockerd is the Docker API of an engine: GET /info, /containers/json and /_ping.
type fakeDockerd struct {
	mu         sync.Mutex
	args       []string
	now        time.Time
	containers int
}

func (d *fakeDockerd) set(args []string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.args, d.now = args, now
}

func (d *fakeDockerd) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch r.URL.Path {
		case "/_ping":
			w.Write([]byte("OK"))
		case "/info":
			json.NewEncoder(w).Encode(map[string]any{
				"SystemTime": d.now.Format(time.RFC3339Nano),
				"Runtimes": map[string]any{
					"runc":  map[string]any{"path": "runc"},
					"runsc": map[string]any{"path": "/opt/knoll-engine/bin/runsc", "runtimeArgs": d.args},
				},
			})
		case "/containers/json":
			w.Write([]byte("[" + strings.TrimSuffix(strings.Repeat("{},", d.containers), ",") + "]"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return "tcp://" + strings.TrimPrefix(srv.URL, "http://")
}

func shortReload(t *testing.T) {
	old := reloadWait
	reloadWait = 300 * time.Millisecond
	t.Cleanup(func() { reloadWait = old })
}

// An engine that already runs when Knoll starts gets the new runsc
// arguments once, by a reload of dockerd: no restart.
func TestStartupReloadsRunningEngineOnce(t *testing.T) {
	boot := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	reloaded := boot.Add(96 * time.Hour)
	d := &fakeDockerd{args: []string{"--platform=systrap"}, now: boot, containers: 2}
	f := &fakePlatform{status: model.EngineRunning, endpoint: d.serve(t), config: []byte(oldDaemonJSON)}
	f.onReload = func() error {
		d.set(slices.Clone(runscArgs), reloaded)
		return nil
	}
	b := newBuiltin(f)
	ctx := context.Background()
	b.Info(ctx)
	b.wait()
	b.invalidateLocked()
	b.Info(ctx)
	if _, err := b.DockerHost(ctx); err != nil {
		t.Fatal(err)
	}
	b.wait()
	if f.upgrades != 1 || f.writes != 1 || f.reloads != 1 || f.restarts != 0 {
		t.Fatalf("upgrades %d writes %d reloads %d restarts %d", f.upgrades, f.writes, f.reloads, f.restarts)
	}
	if _, changed, _ := fixDaemonJSON(f.config); changed {
		t.Fatalf("daemon.json still old: %s", f.config)
	}
	if got := b.RunscArgsSince(); !got.Equal(reloaded) {
		t.Fatalf("RunscArgsSince = %v, want the engine time of the reload %v", got, reloaded)
	}
}

// A file that is right and a dockerd that uses it: nothing to do, and the
// arguments date from the last change of daemon.json.
func TestUpgradeCurrentConfig(t *testing.T) {
	mtime := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	d := &fakeDockerd{args: slices.Clone(runscArgs), now: mtime.Add(time.Hour)}
	f := &fakePlatform{status: model.EngineRunning, mtime: mtime}
	since, err := upgradeRunsc(context.Background(), f, d.serve(t), "")
	if err != nil || !since.Equal(mtime) {
		t.Fatalf("since %v err %v, want %v", since, err, mtime)
	}
	if f.writes != 0 || f.reloads != 0 || f.restarts != 0 {
		t.Fatalf("writes %d reloads %d restarts %d", f.writes, f.reloads, f.restarts)
	}
}

// daemon.json is right but dockerd never read it (fixed by hand): a reload.
func TestUpgradeReloadsWithoutWrite(t *testing.T) {
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	d := &fakeDockerd{args: []string{"--platform=systrap"}, now: now}
	f := &fakePlatform{status: model.EngineRunning, mtime: now.Add(-time.Hour)}
	f.onReload = func() error { d.set(slices.Clone(runscArgs), now); return nil }
	since, err := upgradeRunsc(context.Background(), f, d.serve(t), "")
	if err != nil || !since.Equal(now) || f.writes != 0 || f.reloads != 1 {
		t.Fatalf("since %v err %v writes %d reloads %d", since, err, f.writes, f.reloads)
	}
}

func TestUpgradeFallsBackToRestart(t *testing.T) {
	shortReload(t)
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)

	// The reload does not take and no container runs: dockerd restarts.
	d := &fakeDockerd{args: []string{"--platform=systrap"}, now: now}
	f := &fakePlatform{status: model.EngineRunning, config: []byte(oldDaemonJSON)}
	f.onRestart = func() error { d.set(slices.Clone(runscArgs), now); return nil }
	since, err := upgradeRunsc(context.Background(), f, d.serve(t), "")
	if err != nil || !since.Equal(now) || f.reloads != 1 || f.restarts != 1 {
		t.Fatalf("since %v err %v reloads %d restarts %d", since, err, f.reloads, f.restarts)
	}

	// The reload does not take and dens run: no restart, the next start applies them.
	d = &fakeDockerd{args: []string{"--platform=systrap"}, now: now, containers: 1}
	f = &fakePlatform{status: model.EngineRunning, config: []byte(oldDaemonJSON)}
	since, err = upgradeRunsc(context.Background(), f, d.serve(t), "")
	if err == nil || !since.IsZero() || f.reloads != 1 || f.restarts != 0 || f.writes != 1 {
		t.Fatalf("since %v err %v reloads %d restarts %d writes %d", since, err, f.reloads, f.restarts, f.writes)
	}
}

func TestParseStatCat(t *testing.T) {
	body, mtime, err := parseStatCat("warning: locale\n1793500000\n{\n  \"a\": 1\n}\n")
	if err != nil || string(body) != "{\n  \"a\": 1\n}" || mtime.Unix() != 1793500000 {
		t.Fatalf("%q %v %v", body, mtime, err)
	}
	if _, _, err := parseStatCat("stat: cannot stat\n"); err == nil {
		t.Fatal("output without a time must fail")
	}
}
