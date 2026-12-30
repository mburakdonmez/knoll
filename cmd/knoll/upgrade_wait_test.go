package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

const (
	fromVersion = "0.3.90"
	toVersion   = "0.3.91"
	wentBack    = "Update failed, back on v0.3.90: v0.3.91 did not answer within 2m0s"
)

// upgradePoll is what a node or a relay answers from one look at it to the next one. nil: it does not answer.
type upgradePoll struct {
	jobs   []model.Job         // of a node
	node   *model.NodeInfo     // of a node
	status *model.UpdateStatus // of a relay
}

// upgradeTarget is the node box and a relay, on their old version until the upgrade starts. Then each look gives the
// next poll. The last one stays. A look at a node is the jobs, the node, or first the jobs and then the node.
type upgradeTarget struct {
	mu      sync.Mutex
	started bool
	jobs    bool // the jobs of this look were read
	polls   []upgradePoll
	now     upgradePoll
}

func (f *upgradeTarget) next() {
	f.now = f.polls[0]
	if len(f.polls) > 1 {
		f.polls = f.polls[1:]
	}
}

func (f *upgradeTarget) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := func(v any, ok bool) {
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusBadGateway)
			v = model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrUnavailable, Message: "no answer"}}
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	idle := &model.UpdateStatus{Current: fromVersion, Latest: toVersion, State: model.UpdateAvailable, Method: model.UpdateMethodSelf}
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/n1") {
	case "GET /api/v1/nodes":
		answer([]model.NodeSummary{{ID: "n1", Ref: "n1", Name: "box", Online: true, Version: fromVersion, APIFeatures: model.NodeFeatures(), Update: idle}}, true)
	case "GET /api/v1/relay/info":
		answer(model.RelayInfo{Name: "relay", Version: fromVersion, Latest: toVersion, APIFeatures: model.RelayFeatures()}, true)
	case "POST /api/v1/upgrade", "POST /api/v1/admin/upgrade":
		f.started = true
		st := *idle
		st.State = model.UpdateDownloading
		answer(model.UpgradeResponse{Status: st, Job: &model.Job{ID: "j1", Title: "Update Knoll to " + toVersion}}, true)
	case "GET /api/v1/jobs":
		if !f.started {
			answer([]model.Job{}, true)
			return
		}
		f.next()
		f.jobs = true
		answer(f.now.jobs, f.now.jobs != nil)
	case "GET /api/v1/node":
		if !f.started {
			answer(model.NodeInfo{ID: "n1", Name: "box", Version: fromVersion, Update: idle}, true)
			return
		}
		if !f.jobs {
			f.next()
		}
		f.jobs = false
		answer(f.now.node, f.now.node != nil)
	case "GET /api/v1/admin/update":
		if !f.started {
			answer(idle, true)
			return
		}
		f.next()
		answer(f.now.status, f.now.status != nil)
	default:
		http.NotFound(w, r)
	}
}

func upgradeStatus(version, state string, run *model.UpdateRun) *model.UpdateStatus {
	return &model.UpdateStatus{Current: version, State: state, Run: run}
}

func upgradeRun(id, state, result string) *model.UpdateRun {
	return &model.UpdateRun{ID: id, From: fromVersion, To: toVersion, State: state, Result: result}
}

// wantUpgradeEnd checks the end of an upgrade command: it comes in time, and only with the last poll.
func wantUpgradeEnd(t *testing.T, f *upgradeTarget, want string, command func() result) {
	t.Helper()
	fastPolls(t)
	done := make(chan result, 1)
	go func() { done <- command() }()
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the command waits after the end of the upgrade")
	}
	if len(f.polls) != 1 {
		t.Errorf("the command ended %d polls before the end of the upgrade", len(f.polls))
	}
	got := r.stdout
	if r.err != nil {
		got = r.err.Error()
	}
	if got != want {
		t.Errorf("got %q, want %q. Output: %q", got, want, r.stderr)
	}
}

func TestNodeUpgradeFollowsTheJobThroughTheRestart(t *testing.T) {
	job := func(state, text string) []model.Job {
		return []model.Job{{ID: "j0", State: model.JobFailed, Error: "older"}, {ID: "j1", State: state, Error: text}}
	}
	node := func(version string, run *model.UpdateRun) *model.NodeInfo {
		return &model.NodeInfo{ID: "n1", Name: "box", Version: version, Update: upgradeStatus(version, model.UpdateIdle, run)}
	}
	running, none := job(model.JobRunning, ""), []model.Job{}
	olderRun := node(fromVersion, upgradeRun("j0", model.UpdateRunFailed, "older"))
	const upgraded = "Node box runs Knoll v0.3.91.\n"
	for name, tc := range map[string]struct {
		polls []upgradePoll
		want  string
	}{
		"goes back": {[]upgradePoll{{running, olderRun, nil}, {}, {}, {running, olderRun, nil}, {job(model.JobFailed, wentBack), olderRun, nil}}, wentBack},
		"goes back, and the old process answers after an error": {[]upgradePoll{{running, olderRun, nil}, {nil, olderRun, nil}, {none, olderRun, nil},
			{running, olderRun, nil}, {}, {running, olderRun, nil}, {job(model.JobFailed, wentBack), olderRun, nil}}, wentBack},
		"goes back, and only the status has the result": {[]upgradePoll{{running, olderRun, nil}, {}, {none, node(fromVersion, upgradeRun("j1", model.UpdateRunRunning, "")), nil},
			{none, node(fromVersion, upgradeRun("j1", model.UpdateRunRolledBack, wentBack)), nil}}, wentBack},
		"new version":                    {[]upgradePoll{{running, olderRun, nil}, {}, {}, {none, node(toVersion, nil), nil}}, upgraded},
		"new version, the job goes away": {[]upgradePoll{{running, olderRun, nil}, {none, olderRun, nil}, {none, olderRun, nil}, {job(model.JobDone, ""), olderRun, nil}, {}, {none, node(toVersion, nil), nil}}, upgraded},
		"canceled after an error":        {[]upgradePoll{{running, olderRun, nil}, {}, {job(model.JobCanceled, ""), olderRun, nil}}, "upgrade canceled: -"},
		"canceled by the restart, new version": {[]upgradePoll{{running, olderRun, nil}, {job(model.JobCanceled, ""), node(fromVersion, upgradeRun("j1", model.UpdateRunRunning, "")), nil},
			{}, {none, node(toVersion, nil), nil}}, upgraded},
		"canceled by the restart, goes back": {[]upgradePoll{{running, olderRun, nil}, {job(model.JobCanceled, ""), nil, nil}, {job(model.JobCanceled, ""), node(fromVersion, upgradeRun("j1", model.UpdateRunRunning, "")), nil},
			{}, {job(model.JobFailed, wentBack), olderRun, nil}}, wentBack},
		"canceled, a node without a status": {[]upgradePoll{{running, olderRun, nil}, {job(model.JobCanceled, ""), &model.NodeInfo{ID: "n1", Name: "box", Version: fromVersion}, nil}}, "upgrade canceled: -"},
		"fails before the restart":          {[]upgradePoll{{running, olderRun, nil}, {job(model.JobFailed, "no space left on device"), olderRun, nil}}, "upgrade failed: no space left on device"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &upgradeTarget{polls: tc.polls}
			srv := httptest.NewServer(f)
			t.Cleanup(srv.Close)
			wantUpgradeEnd(t, f, tc.want, func() result {
				return runCLI(t, tempDir(t), "", "node", "--url", srv.URL, "--token", "tok", "upgrade", "box", "--yes")
			})
		})
	}
}

func TestRelayUpgradeEndsWhenTheRelayGoesBack(t *testing.T) {
	older := upgradeRun("j0", model.UpdateRunRolledBack, "older")
	at := func(version, state string, run *model.UpdateRun) upgradePoll {
		return upgradePoll{status: upgradeStatus(version, state, run)}
	}
	running := at(fromVersion, model.UpdateInstalling, upgradeRun("j1", model.UpdateRunRunning, ""))
	failed := at(fromVersion, model.UpdateError, nil) // a relay without a run
	failed.status.Error = "no space left on device"
	for name, tc := range map[string]struct {
		polls []upgradePoll
		want  string
	}{
		"goes back": {[]upgradePoll{at(fromVersion, model.UpdateDownloading, older), running, {}, {}, running,
			at(fromVersion, model.UpdateIdle, upgradeRun("j1", model.UpdateRunRolledBack, wentBack))}, wentBack},
		"new version":              {[]upgradePoll{at(fromVersion, model.UpdateDownloading, older), running, {}, at(toVersion, model.UpdateIdle, nil)}, "Relay URL runs Knoll v0.3.91.\n"},
		"fails before the restart": {[]upgradePoll{at(fromVersion, model.UpdateDownloading, nil), failed}, "upgrade failed: no space left on device"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &upgradeTarget{polls: tc.polls}
			srv := httptest.NewServer(f)
			t.Cleanup(srv.Close)
			home := tempDir(t)
			ps, err := profiles.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: "work", RelayURL: srv.URL, User: model.User{ID: "u1", Email: "ann@example.com"}}, Session: "s1"}); err != nil {
				t.Fatal(err)
			}
			wantUpgradeEnd(t, f, strings.Replace(tc.want, "URL", srv.URL, 1), func() result {
				return runCLI(t, home, "", "relay", "upgrade", "work", "--yes")
			})
		})
	}
}
