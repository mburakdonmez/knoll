package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeAllHub is a local hub with an upgrade of all: each GET of the run answers the next snapshot; after the
// last one the hub restarts (503) and comes back with the new version.
type fakeAllHub struct {
	mu      sync.Mutex
	plan    model.UpgradeAll
	runs    []model.UpgradeAll
	started bool
	version string               // GET /api/v1/updates after the restart
	updates []model.UpdateStatus // the first answers of GET /api/v1/updates, before version
}

func (f *fakeAllHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/me":
		j(200, model.Me{Context: "local", Version: "0.2.31", APIFeatures: []string{model.HubFeatureUpgradeAll}})
	case "GET /api/v1/updates/all/plan":
		j(200, f.plan)
	case "POST /api/v1/updates/all":
		var req model.UpgradeAllRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Confirm {
			j(400, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrBadRequest, Message: "confirm"}})
			return
		}
		f.started = true
		run := f.plan
		run.State = model.UpgradeAllRunRunning
		j(202, run)
	case "GET /api/v1/updates/all":
		if len(f.runs) == 0 {
			j(503, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrUnavailable, Message: "restarting"}})
			return
		}
		run := f.runs[0]
		f.runs = f.runs[1:]
		j(200, run)
	case "GET /api/v1/updates":
		if len(f.updates) > 0 {
			j(200, f.updates[0])
			f.updates = f.updates[1:]
			return
		}
		j(200, model.UpdateStatus{Current: f.version})
	default:
		j(404, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrNotFound, Message: "no such endpoint"}})
	}
}

func allTarget(id, kind, name, state string, mod func(t *model.UpgradeAllTarget)) model.UpgradeAllTarget {
	t := model.UpgradeAllTarget{ID: id, Kind: kind, Name: name, From: "0.2.30", To: "0.2.31", State: state}
	if mod != nil {
		mod(&t)
	}
	return t
}

func TestUpgradeAllCLI(t *testing.T) {
	old := upgradeAllPoll
	upgradeAllPoll = time.Millisecond
	t.Cleanup(func() { upgradeAllPoll = old })

	off := allTarget("node:off", model.UpgradeAllNode, "off", model.UpgradeAllSkipped, func(t *model.UpgradeAllTarget) { t.Reason = "Offline." })
	targets := func(web, relay, local string, mod func(ts []model.UpgradeAllTarget)) []model.UpgradeAllTarget {
		ts := []model.UpgradeAllTarget{
			allTarget("node:web", model.UpgradeAllNode, "web", web, nil),
			off,
			allTarget("relay:ops", model.UpgradeAllRelay, "ops.example", relay, func(t *model.UpgradeAllTarget) { t.Node, t.RestartsRelay = "mini", true }),
			allTarget("local", model.UpgradeAllLocal, "MacBook", local, nil),
		}
		if mod != nil {
			mod(ts)
		}
		return ts
	}
	p := model.UpgradeAllPending
	running := model.UpgradeAll{State: model.UpgradeAllRunRunning}
	snap := func(ts []model.UpgradeAllTarget) model.UpgradeAll { r := running; r.Targets = ts; return r }
	hub := &fakeAllHub{
		plan: model.UpgradeAll{Targets: targets(p, p, p, nil)},
		runs: []model.UpgradeAll{
			snap(targets(model.UpgradeAllRunning, p, p, func(ts []model.UpgradeAllTarget) { ts[0].Progress = &model.Progress{Step: "Downloading"} })),
			snap(targets(model.UpgradeAllDone, model.UpgradeAllRunning, p, nil)),
			snap(targets(model.UpgradeAllDone, model.UpgradeAllFailed, model.UpgradeAllRunning, func(ts []model.UpgradeAllTarget) { ts[2].Reason = "Rolled back: no start" })),
		},
		version: "0.2.31",
	}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)

	r := runCLI(t, tempDir(t), "", "upgrade", "--all", "--yes", "--url", srv.URL, "--token", "tok")
	if !hub.started {
		t.Fatalf("the run did not start: %v\n%s", r.err, r.stderr)
	}
	for _, want := range []string{
		"Nodes, three at a time:\n  web: v0.2.30 -> v0.2.31\n  off: skipped. Offline.\n",
		"Relay hosts, one at a time:\n  ops.example (with node mini): v0.2.30 -> v0.2.31\n",
		"This machine:\n  MacBook: v0.2.30 -> v0.2.31\n",
		"Upgraded 2, skipped 1, failed 1, canceled 0.\n",
		"  Skipped off: Offline.\n",
		"  Failed ops.example (with node mini): Rolled back: no start\n",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("stdout has no %q:\n%s", want, r.stdout)
		}
	}
	lines := []string{"web: Downloading", "web: upgraded to v0.2.31", "ops.example: upgrading to v0.2.31", "ops.example: failed. Rolled back: no start",
		"MacBook: upgrading to v0.2.31", "MacBook: Knoll restarts", "MacBook: upgraded to v0.2.31"}
	rest := r.stderr
	for _, l := range lines {
		i := strings.Index(rest, l+"\n")
		if i < 0 {
			t.Fatalf("stderr has no %q after the lines before it:\n%s", l, r.stderr)
		}
		rest = rest[i+len(l):]
	}
	var ee *exitError
	if !errors.As(r.err, &ee) || ee.code != 1 || !strings.Contains(ee.Error(), "ops.example") {
		t.Fatalf("a failed target must exit 1: %v", r.err)
	}
}

// Without --yes and without a terminal, nothing starts.
func TestUpgradeAllCLINeedsConfirm(t *testing.T) {
	hub := &fakeAllHub{plan: model.UpgradeAll{Targets: []model.UpgradeAllTarget{allTarget("node:web", model.UpgradeAllNode, "web", model.UpgradeAllPending, nil)}}}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	r := runCLI(t, tempDir(t), "", "upgrade", "--all", "--url", srv.URL, "--token", "tok")
	if r.err == nil || !strings.Contains(r.err.Error(), "--yes") || hub.started {
		t.Fatalf("upgrade without confirm: %v (started %v)", r.err, hub.started)
	}
}

// The Knoll of this machine can go back to its old version. The answers of the process before the restart, and of the
// old version while the updater still works, are not the end. The end has the reason.
func TestUpgradeAllCLIThisMachineGoesBack(t *testing.T) {
	old := upgradeAllPoll
	upgradeAllPoll = time.Millisecond
	t.Cleanup(func() { upgradeAllPoll = old })
	const back = "Update failed, back on v0.2.30: v0.2.31 did not answer within 2m0s"
	local := allTarget("local", model.UpgradeAllLocal, "MacBook", model.UpgradeAllPending, nil)
	running := local
	running.State = model.UpgradeAllRunning
	run := func(state, result string) *model.UpdateRun {
		return &model.UpdateRun{ID: "r1", From: "0.2.30", To: "0.2.31", State: state, Result: result}
	}
	hub := &fakeAllHub{
		plan:    model.UpgradeAll{Targets: []model.UpgradeAllTarget{local}},
		runs:    []model.UpgradeAll{{State: model.UpgradeAllRunRunning, Targets: []model.UpgradeAllTarget{running}}},
		version: "0.2.30",
		updates: []model.UpdateStatus{
			{Current: "0.2.30", State: model.UpdateDownloading},
			{Current: "0.2.30", State: model.UpdateInstalling, Run: run(model.UpdateRunRunning, "")},
			{Current: "0.2.30", State: model.UpdateIdle, Run: run(model.UpdateRunRolledBack, back)},
		},
	}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	r := runCLI(t, tempDir(t), "", "upgrade", "--all", "--yes", "--url", srv.URL, "--token", "tok")
	if r.err == nil || !strings.Contains(r.stdout, "  Failed MacBook: "+back+"\n") {
		t.Fatalf("got %+v", r)
	}
}
