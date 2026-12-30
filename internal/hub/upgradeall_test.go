package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeOps records the order of the upgrades. A target in failStart or failWait fails there; while gate is
// open (not closed), every wait blocks.
type fakeOps struct {
	mu        sync.Mutex
	events    []string // "start <id>" and "end <id>"
	running   int
	maxNodes  int
	failStart map[string]bool
	failWait  map[string]bool
	gate      chan struct{}
}

func (f *fakeOps) start(_ context.Context, t model.UpgradeAllTarget) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "start "+t.ID)
	if f.failStart[t.ID] {
		return "", "", errors.New("refused: " + t.ID)
	}
	if phaseOf(t) == phaseNodes {
		f.running++
		f.maxNodes = max(f.maxNodes, f.running)
	}
	return "job-" + t.ID, "", nil
}

func (f *fakeOps) wait(ctx context.Context, t model.UpgradeAllTarget, _ string, progress func(*model.Progress)) error {
	progress(&model.Progress{Step: "Downloading", Percent: 50})
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
		}
	} else {
		time.Sleep(5 * time.Millisecond) // lets the other nodes of the phase start
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if phaseOf(t) == phaseNodes {
		f.running--
	}
	f.events = append(f.events, "end "+t.ID)
	if f.failWait[t.ID] {
		return errors.New("rolled back: " + t.ID)
	}
	return nil
}

func (f *fakeOps) index(ev string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Index(f.events, ev)
}

func pendingTarget(id, kind string, restartsRelay bool) model.UpgradeAllTarget {
	return model.UpgradeAllTarget{ID: id, Kind: kind, Name: id, To: "0.2.31", RestartsRelay: restartsRelay, State: model.UpgradeAllPending}
}

func mixedTargets() []model.UpgradeAllTarget {
	return []model.UpgradeAllTarget{
		pendingTarget("local", model.UpgradeAllLocal, false), // the plan order does not matter: local still runs last
		pendingTarget("relay:a", model.UpgradeAllRelay, true),
		pendingTarget("node:1", model.UpgradeAllNode, false),
		pendingTarget("node:2", model.UpgradeAllNode, false),
		pendingTarget("node:svc", model.UpgradeAllNode, true), // restarts a relay service: with the relays
		pendingTarget("node:3", model.UpgradeAllNode, false),
		pendingTarget("relay:b", model.UpgradeAllRelay, true),
		pendingTarget("node:4", model.UpgradeAllNode, false),
		{ID: "node:old", Kind: model.UpgradeAllNode, Name: "old", State: model.UpgradeAllSkipped, Reason: reasonOffline},
	}
}

func targetByID(run *model.UpgradeAll, id string) model.UpgradeAllTarget {
	for _, t := range run.Targets {
		if t.ID == id {
			return t
		}
	}
	return model.UpgradeAllTarget{}
}

// Nodes first, three at a time; then relay hosts and nodes that restart a relay, one at a time; this machine last.
func TestUpgradeAllOrder(t *testing.T) {
	ops := &fakeOps{}
	a := newAllRunner(ops)
	if _, err := a.begin(mixedTargets()); err != nil {
		t.Fatal(err)
	}
	a.wait()
	run := a.current()
	if run.State != model.UpgradeAllRunDone {
		t.Fatalf("run %+v", run)
	}
	lastNodeEnd := 0
	for _, id := range []string{"node:1", "node:2", "node:3", "node:4"} {
		lastNodeEnd = max(lastNodeEnd, ops.index("end "+id))
	}
	for _, id := range []string{"relay:a", "relay:b", "node:svc"} {
		if s := ops.index("start " + id); s < lastNodeEnd {
			t.Errorf("%s started before the nodes ended: %v", id, ops.events)
		}
	}
	// One relay at a time: each relay-phase target ends before the next one starts.
	var relayEvents []string
	for _, ev := range ops.events {
		if id := ev[strings.Index(ev, " ")+1:]; id == "relay:a" || id == "relay:b" || id == "node:svc" {
			relayEvents = append(relayEvents, ev)
		}
	}
	for i := 0; i+1 < len(relayEvents); i += 2 {
		if !strings.HasPrefix(relayEvents[i], "start ") || !strings.HasPrefix(relayEvents[i+1], "end ") {
			t.Fatalf("relays overlap: %v", relayEvents)
		}
	}
	if ops.index("start local") != len(ops.events)-2 {
		t.Errorf("this machine did not run last: %v", ops.events)
	}
	if ops.maxNodes != allParallel {
		t.Errorf("at most %d nodes ran at once, want %d", ops.maxNodes, allParallel)
	}
	if ops.index("start node:old") >= 0 || targetByID(run, "node:old").State != model.UpgradeAllSkipped {
		t.Errorf("a skipped target ran: %v", ops.events)
	}
	for _, tg := range run.Targets {
		if tg.State != model.UpgradeAllSkipped && (tg.State != model.UpgradeAllDone || tg.Job != "job-"+tg.ID || tg.Progress == nil) {
			t.Errorf("target %+v", tg)
		}
	}
}

// A target that fails does not stop the others; Try again runs it once more.
func TestUpgradeAllFailureDoesNotStopTheOthers(t *testing.T) {
	ops := &fakeOps{failStart: map[string]bool{"node:2": true}, failWait: map[string]bool{"relay:a": true}}
	a := newAllRunner(ops)
	if _, err := a.begin(mixedTargets()); err != nil {
		t.Fatal(err)
	}
	a.wait()
	run := a.current()
	if got := targetByID(run, "node:2"); got.State != model.UpgradeAllFailed || got.Reason != "refused: node:2" {
		t.Fatalf("node:2 %+v", got)
	}
	if got := targetByID(run, "relay:a"); got.State != model.UpgradeAllFailed || got.Reason != "rolled back: relay:a" {
		t.Fatalf("relay:a %+v", got)
	}
	for _, id := range []string{"node:1", "node:3", "node:4", "node:svc", "relay:b", "local"} {
		if got := targetByID(run, id); got.State != model.UpgradeAllDone {
			t.Errorf("%s after a failure of another target: %+v", id, got)
		}
	}
	if _, err := a.retry("node:1"); err == nil {
		t.Fatal("a target that is done ran again")
	}
	ops.mu.Lock()
	ops.failStart = nil
	ops.mu.Unlock()
	if _, err := a.retry("node:2"); err != nil {
		t.Fatal(err)
	}
	a.wait()
	if got := targetByID(a.current(), "node:2"); got.State != model.UpgradeAllDone || got.Reason != "" {
		t.Fatalf("node:2 after Try again: %+v", got)
	}
	if got := targetByID(a.current(), "relay:a"); got.State != model.UpgradeAllFailed {
		t.Fatalf("Try again of node:2 ran relay:a too: %+v", got)
	}
}

// Cancel stops the targets that did not start; the ones that run go on to their end.
func TestUpgradeAllCancel(t *testing.T) {
	ops := &fakeOps{gate: make(chan struct{})}
	a := newAllRunner(ops)
	if _, err := a.begin(mixedTargets()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "three running nodes", func() bool {
		n := 0
		for _, tg := range a.current().Targets {
			if tg.State == model.UpgradeAllRunning {
				n++
			}
		}
		return n == allParallel
	})
	run, err := a.stop()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"relay:a", "relay:b", "node:svc", "local"} {
		if got := targetByID(run, id); got.State != model.UpgradeAllCanceled {
			t.Errorf("%s after cancel: %+v", id, got)
		}
	}
	close(ops.gate)
	a.wait()
	run = a.current()
	if run.State != model.UpgradeAllRunCanceled {
		t.Fatalf("run %+v", run)
	}
	done, canceled := 0, 0
	for _, tg := range run.Targets {
		switch tg.State {
		case model.UpgradeAllDone:
			done++
		case model.UpgradeAllCanceled:
			canceled++
		}
	}
	if done != allParallel || canceled != 5 {
		t.Fatalf("done %d canceled %d: %+v", done, canceled, run.Targets)
	}
	for _, id := range []string{"relay:a", "relay:b", "local"} {
		if ops.index("start "+id) >= 0 {
			t.Errorf("%s started after cancel", id)
		}
	}
}

// An installed version is the end only when no update runs: the update of the version that mode Auto installed can go back.
func TestUpgradeAllWaitsForTheUpdateOfAnInstalledVersion(t *testing.T) {
	for state, want := range map[string]bool{model.UpdateDownloading: false, model.UpdateInstalling: false, model.UpdateReady: true} {
		for _, command := range []string{"", "knoll restart"} {
			st := model.UpdateStatus{Current: "0.2.30", State: state, Installed: true, Command: command}
			done, err := statusDone(st, model.UpgradeAllTarget{Kind: model.UpgradeAllLocal, To: "0.2.31"}, "", func(*model.Progress) {})
			if done != (want && command == "") || (err != nil) != (want && command != "") {
				t.Errorf("%s, command %q: done %v, %v", state, command, done, err)
			}
		}
	}
}

func TestUpgradeAllPlan(t *testing.T) {
	st := func(latest string) *model.UpdateStatus {
		return &model.UpdateStatus{Current: "0.2.30", Latest: latest, Channel: model.UpdateChannelStable, State: model.UpdateAvailable, Method: model.UpdateMethodSelf}
	}
	node := func(id, profile string, mod func(n *model.NodeSummary)) model.NodeSummary {
		n := model.NodeSummary{ID: id, Ref: "p:" + id, Name: id, Profile: profile, Online: true, Via: "relay", Version: "0.2.30", Update: st("0.2.31"),
			Allowed: []string{model.ActionView, model.ActionUpgrade}}
		if mod != nil {
			mod(&n)
		}
		return n
	}
	in := planInput{
		localID: "me", localName: "MacBook",
		local:  st("0.2.31"),
		latest: model.LatestReleases{Stable: "0.2.31"},
		nodes: []model.NodeSummary{
			{ID: "me", Name: "MacBook", Via: "local", Local: true, Online: true, Version: "0.2.30", Update: st("0.2.31")},
			node("me", "ops", func(n *model.NodeSummary) { n.Via = "self" }), // this machine through a relay: not a second target
			node("web", "ops", nil),
			node("web", "lab", nil), // the same node through a second profile: one target
			node("off", "ops", func(n *model.NodeSummary) { n.Online = false }),
			node("ro", "ops", func(n *model.NodeSummary) { n.Allowed = []string{model.ActionView} }),
			node("new", "ops", func(n *model.NodeSummary) { n.Version, n.Update = "0.2.31", st("0.2.31") }),
			node("old", "ops", func(n *model.NodeSummary) { n.Version, n.APIFeatures = "0.2.2", nil }),
			node("box", "ops", func(n *model.NodeSummary) { n.Update.Method = model.UpdateMethodImage }),
			node("mini", "ops", func(n *model.NodeSummary) { n.Update.RelayHost = true }),
			node("wsl", "lab", func(n *model.NodeSummary) { n.Update.RelayHost = true }),
		},
		relays: []relayIn{
			{url: "https://ops.example", profiles: []string{"ops"}, profile: "ops", operator: true,
				info:   &model.RelayInfo{Version: "0.2.30", Latest: "0.2.31", APIFeatures: model.RelayFeatures()},
				status: &model.UpdateStatus{Current: "0.2.30", Latest: "0.2.31", Method: model.UpdateMethodService, RelayHost: true, Node: "mini"}},
			{url: "https://lab.example", profiles: []string{"lab"}, profile: "lab",
				info: &model.RelayInfo{Version: "0.2.30", Latest: "0.2.31"}},
		},
	}
	got := planUpgradeAll(in)
	var ids []string
	for _, tg := range got {
		ids = append(ids, tg.ID)
	}
	want := []string{"node:box", "node:new", "node:off", "node:old", "node:ro", "node:web", "relay:https://lab.example", "relay:https://ops.example", "node:wsl", "local"}
	if !slices.Equal(ids, want) {
		t.Fatalf("plan order %v, want %v", ids, want)
	}
	byID := map[string]model.UpgradeAllTarget{}
	for _, tg := range got {
		byID[tg.ID] = tg
	}
	reasons := map[string]string{
		"node:box":                  reasonContainer,
		"node:new":                  "Already on v0.2.31, the newest version.",
		"node:off":                  reasonOffline,
		"node:old":                  "Knoll v0.2.2 cannot upgrade from here. Upgrade it once on that machine.",
		"node:ro":                   reasonNotAllowed,
		"relay:https://lab.example": reasonNotOperator,
		"node:wsl":                  reasonHostNode,
	}
	for id, reason := range reasons {
		if tg := byID[id]; tg.State != model.UpgradeAllSkipped || tg.Reason != reason {
			t.Errorf("%s = %s %q, want skipped %q", id, tg.State, tg.Reason, reason)
		}
	}
	if tg := byID["node:web"]; tg.State != model.UpgradeAllPending || tg.To != "0.2.31" || tg.Ref != "p:web" {
		t.Errorf("web %+v", tg)
	}
	if tg := byID["relay:https://ops.example"]; tg.State != model.UpgradeAllPending || tg.Node != "mini" || !tg.RestartsRelay || tg.Profile != "ops" {
		t.Errorf("the relay with its node %+v", tg)
	}
	if tg := byID["local"]; tg.State != model.UpgradeAllPending || tg.Name != "MacBook" || tg.To != "0.2.31" {
		t.Errorf("this machine %+v", tg)
	}

	// This machine runs the relay of the operator: it upgrades once, as the relay.
	in.local.RelayHost = true
	in.relays[0].status.Node = "me"
	in.nodes = in.nodes[:3]
	got = planUpgradeAll(in)
	if last := got[len(got)-1]; last.Kind != model.UpgradeAllRelay || last.Node != "MacBook" {
		t.Fatalf("relay host on this machine: %+v", got)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// This machine upgrades last and restarts the process: the new process shows the end of the run.
func TestUpgradeAllAfterThisMachineRestarts(t *testing.T) {
	path := t.TempDir() + "/updates/upgrade-all.json"
	ops := &fakeOps{gate: make(chan struct{})}
	a := newAllRunner(ops)
	a.path = path
	targets := []model.UpgradeAllTarget{pendingTarget("node:1", model.UpgradeAllNode, false), pendingTarget("local", model.UpgradeAllLocal, false)}
	targets[0].State = model.UpgradeAllDone
	if _, err := a.begin(targets); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "this machine upgrades", func() bool { return targetByID(a.current(), "local").State == model.UpgradeAllRunning })

	// The process ends here; the next one runs v0.2.31.
	b := newAllRunner(&fakeOps{})
	b.path = path
	b.load("0.2.31")
	run := b.current()
	if run == nil || run.State != model.UpgradeAllRunDone || targetByID(run, "local").State != model.UpgradeAllDone || targetByID(run, "node:1").State != model.UpgradeAllDone {
		t.Fatalf("after the restart: %+v", run)
	}
	c := newAllRunner(&fakeOps{})
	c.path = t.TempDir() + "/x.json"
	if err := os.WriteFile(c.path, mustJSON(t, model.UpgradeAll{State: model.UpgradeAllRunRunning, Targets: []model.UpgradeAllTarget{pendingTarget("local", model.UpgradeAllLocal, false)}}), 0o600); err != nil {
		t.Fatal(err)
	}
	c.load("0.2.30")
	if got := targetByID(c.current(), "local"); got.State != model.UpgradeAllCanceled {
		t.Fatalf("a target that never started: %+v", got)
	}
	close(ops.gate)
	a.wait()
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A node that goes back to its old version ends its part of the run with the reason, not after allWait. An error of the
// job list for a moment does not hide a cancel.
func TestUpgradeAllFollowsTheJobOfANode(t *testing.T) {
	const back = "Update failed, back on v0.2.30: v0.2.31 did not answer within 2m0s"
	job := func(state, text string) []model.Job { return []model.Job{{ID: "j1", State: state, Error: text}} }
	node := func(version string, run *model.UpdateRun) *model.NodeInfo {
		return &model.NodeInfo{ID: "n1", Version: version, Update: &model.UpdateStatus{Current: version, State: model.UpdateIdle, Run: run}}
	}
	run := func(id, state, result string) *model.UpdateRun {
		return &model.UpdateRun{ID: id, State: state, Result: result}
	}
	old := node("0.2.30", run("j0", model.UpdateRunRolledBack, "older"))
	running := job(model.JobRunning, "")
	type poll struct {
		jobs []model.Job     // nil: no answer
		node *model.NodeInfo // nil: no answer
	}
	for name, tc := range map[string]struct {
		polls []poll
		want  string
	}{
		"goes back":                            {[]poll{{running, old}, {nil, old}, {}, {running, old}, {job(model.JobFailed, back), old}}, back},
		"only the status has the result":       {[]poll{{running, old}, {}, {[]model.Job{}, node("0.2.30", run("j1", model.UpdateRunRolledBack, back))}}, back},
		"canceled after an error":              {[]poll{{running, old}, {}, {job(model.JobCanceled, ""), old}}, "The upgrade canceled."},
		"canceled by the restart, new version": {[]poll{{running, old}, {job(model.JobCanceled, ""), node("0.2.30", run("j1", model.UpdateRunRunning, ""))}, {}, {[]model.Job{}, node("0.2.31", nil)}}, ""},
		"canceled by the restart, goes back": {[]poll{{running, old}, {job(model.JobCanceled, ""), nil}, {job(model.JobCanceled, ""), node("0.2.30", run("j1", model.UpdateRunRunning, ""))}, {},
			{job(model.JobFailed, back), old}}, back},
		"new version": {[]poll{{running, old}, {}, {[]model.Job{}, old}, {[]model.Job{}, node("0.2.31", nil)}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
			var now poll // the runner sends one request after the other
			next := func() {
				now = tc.polls[0]
				if len(tc.polls) > 1 {
					tc.polls = tc.polls[1:]
				}
			}
			jobsRead := false // in this look: a look is the jobs, the node, or first the jobs and then the node
			fr.api = func(string) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/jobs":
						next()
						jobsRead = true
						if now.jobs != nil {
							writeJSON(w, 200, now.jobs)
							return
						}
					case "/api/v1/node":
						if !jobsRead {
							next()
						}
						jobsRead = false
						if now.node != nil {
							writeJSON(w, 200, now.node)
							return
						}
					}
					writeError(w, http.StatusBadGateway, model.ErrUnavailable, "node did not answer")
				})
			}
			e.addProfile("p1", fr, "s1")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			target := model.UpgradeAllTarget{Kind: model.UpgradeAllNode, Name: "box", Ref: NodeRef("p1", "t1", "n1"), To: "0.2.31"}
			err := hubOps{h: e.h, poll: time.Millisecond}.wait(ctx, target, "j1", func(*model.Progress) {})
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want || len(tc.polls) != 1 {
				t.Errorf("got %q with %d polls left, want %q with 1", got, len(tc.polls), tc.want)
			}
		})
	}
}

// A relay host shows the run of its upgrade: the way back is the end, and the run of an earlier upgrade is not.
func TestUpgradeAllReadsTheRunOfARelay(t *testing.T) {
	st := model.UpdateStatus{Current: "0.2.30", State: model.UpdateIdle, Run: &model.UpdateRun{ID: "j1", State: model.UpdateRunRolledBack, Result: "back"}}
	target := model.UpgradeAllTarget{Kind: model.UpgradeAllRelay, To: "0.2.31"}
	for job, want := range map[string]string{"j1": "back", "j2": ""} {
		done, err := statusDone(st, target, job, func(*model.Progress) {})
		if done || (err != nil) != (want != "") || err != nil && err.Error() != want {
			t.Errorf("job %s: done %v, %v", job, done, err)
		}
	}
}
