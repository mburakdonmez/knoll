package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func cloneHub(t *testing.T) *apiclienttest.Hub {
	hub := imageHub(t)
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "work", Online: true, Profile: "p", TeamID: "t2"})
	hub.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning,
		Engine: model.EngineDocker, Isolation: model.RuntimeRunsc, Image: "knoll/desktop:1"})
	return hub
}

func TestCloneDryRunAndConfirm(t *testing.T) {
	hub := cloneHub(t)

	r := run(t, hub, "", "clone", "desk", "--dry-run")
	if r.err != nil || !strings.Contains(r.stdout, "Clone desk (node laptop) to desk-copy on node laptop, runtime docker, isolation runsc.") ||
		!strings.Contains(r.stdout, "desk stops for about 45 s.") || !strings.Contains(r.stdout, "Steps: stop, commit, home, start-source, create") {
		t.Fatalf("dry run: %+v", r)
	}
	r = run(t, hub, "", "clone", "desk", "--to", "work", "--dry-run")
	var ee *exitError
	if !errors.As(r.err, &ee) || ee.code != 1 || !strings.Contains(r.stdout, "Blocked: other_team") {
		t.Fatalf("dry run with a blocker exits 1: %+v", r)
	}
	// A stop copy asks first; without a terminal it needs --yes and changes nothing.
	if r = run(t, hub, "", "clone", "desk"); r.err == nil || !strings.Contains(r.err.Error(), "add --yes to confirm: desk stops for about 45 s") {
		t.Fatalf("confirm: %+v", r)
	}
	if n := len(hub.CloneRequests()); n != 0 {
		t.Fatalf("clone calls without --yes: %d", n)
	}
	// A live copy does not stop the source: nothing to confirm.
	if r = run(t, hub, "", "clone", "desk", "--live", "--dry-run"); r.err != nil || !strings.Contains(r.stdout, "desk does not stop.") {
		t.Fatalf("live: %+v", r)
	}
}

func TestCloneFollowsJob(t *testing.T) {
	hub := cloneHub(t)
	r := run(t, hub, "", "clone", "desk", "--yes", "--name", "desk-2", "--cpus", "1", "--memory", "2g")
	if r.err != nil || r.stdout != "Clone desk-2 (000000000001) runs on node laptop, runtime docker, isolation runsc. It has no forwards, entrances, routes or secrets.\n" {
		t.Fatalf("clone: %+v", r)
	}
	if !strings.Contains(r.stderr, "Clone desk to desk-2: running - 60%") || !strings.Contains(r.stderr, "Note: The clone gets no forwards") {
		t.Fatalf("progress: %q", r.stderr)
	}
	reqs := hub.CloneRequests()
	if len(reqs) != 1 || reqs[0] != (model.CloneRequest{Name: "desk-2", Resources: model.Resources{CPUs: 1, MemoryMB: 2048}}) {
		t.Fatalf("request: %+v", reqs)
	}
	if r = run(t, hub, "", "clone", "desk", "--name", "desk-2", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "name_taken") || !strings.Contains(r.err.Error(), "Next: choose another --name") {
		t.Fatalf("name taken: %+v", r)
	}
	hub.FailNextJob(model.JobDenClone, "disk full")
	var ee *exitError
	if r = run(t, hub, "", "clone", "desk", "--yes"); !errors.As(r.err, &ee) || ee.code != exitJobFailed {
		t.Fatalf("failed job: %+v", r)
	}
}

func TestCloneDropPreparesImage(t *testing.T) {
	hub := cloneHub(t)
	answerDownload(t, nil)
	r := run(t, hub, "", "clone", "desk", "--root-fs", "drop", "--live")
	if r.err == nil || !strings.Contains(r.err.Error(), "image_missing") || !strings.Contains(r.err.Error(), "add --prepare, or run: knoll image prepare desktop --node n1") {
		t.Fatalf("missing image: %+v", r)
	}
	r = run(t, hub, "", "clone", "desk", "--root-fs", "drop", "--live", "--prepare")
	if r.err != nil || !strings.Contains(r.stdout, "Clone desk-copy") || !strings.Contains(r.stderr, "Preparing the desktop image on runtime docker of node laptop first") {
		t.Fatalf("prepare, then clone: %+v", r)
	}
}

// A node without a runtime names no engine: the next step must not print an empty --runtime.
func TestCloneEngineNotReadyNextStep(t *testing.T) {
	dst := &model.NodeSummary{ID: "n2", Name: "work"}
	got := problemLine(model.CloneProblem{Code: model.CloneProblemEngineNotReady, Message: "No runtime on this node."}, dst)
	if !strings.HasSuffix(got, "Next: knoll node prepare --node n2") {
		t.Fatalf("no engine: %q", got)
	}
	got = problemLine(model.CloneProblem{Code: model.CloneProblemEngineNotReady, Message: "not ready", Engine: model.EngineBuiltin}, dst)
	if !strings.HasSuffix(got, "Next: knoll node prepare --runtime builtin --node n2") {
		t.Fatalf("builtin: %q", got)
	}
}

func TestCloneTemporarySource(t *testing.T) {
	hub := cloneHub(t)
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "temp", Kind: model.KindShell, State: model.StateRunning,
		Engine: model.EngineDocker, Isolation: model.RuntimeRunc, Image: "knoll/shell:1", DeleteOnStop: true})

	// A stop would delete the source: the plan copies it while it runs, so nothing asks.
	r := run(t, hub, "", "clone", "temp", "--dry-run")
	if r.err != nil || !strings.Contains(r.stdout, "temp does not stop.") || strings.Contains(r.stdout, "Steps: stop") ||
		!strings.Contains(r.stdout, "a stop would delete it") {
		t.Fatalf("dry run of a temporary source: %+v", r)
	}
	r = run(t, hub, "", "clone", "temp")
	if r.err != nil || strings.Contains(r.stdout, "deleted when it stops") {
		t.Fatalf("clone without --yes: %+v", r)
	}
	r = run(t, hub, "", "clone", "temp", "--rm", "--name", "temp-2")
	if r.err != nil || !strings.Contains(r.stdout, "It is deleted when it stops (Delete when stopped).") {
		t.Fatalf("clone --rm: %+v", r)
	}
	reqs := hub.CloneRequests()
	if len(reqs) != 2 || reqs[0].DeleteOnStop || !reqs[1].DeleteOnStop {
		t.Fatalf("requests: %+v", reqs)
	}
}
