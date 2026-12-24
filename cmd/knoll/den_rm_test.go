package main

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestCreateRmStopRestartSet(t *testing.T) {
	hub := newHub(t)
	r := run(t, hub, "", "create", "--kind", "shell", "--name", "temp", "--rm")
	if r.err != nil || !strings.Contains(r.stdout, "deleted when it stops") {
		t.Fatalf("create --rm: %v %q", r.err, r.stdout)
	}
	if r = run(t, hub, "", "ls", "--json"); !strings.Contains(r.stdout, `"delete_on_stop": true`) {
		t.Fatalf("ls: %s", r.stdout)
	}
	// Without a terminal a stop that deletes needs --yes.
	if r = run(t, hub, "", "stop", "temp"); r.err == nil || !strings.Contains(r.err.Error(), "add --yes") {
		t.Fatalf("stop without --yes: %v", r.err)
	}
	if r = run(t, hub, "", "restart", "temp"); r.err != nil || !strings.HasPrefix(r.stdout, "Restarted temp") || len(hub.Restarts()) != 1 {
		t.Fatalf("restart: %v %q %v", r.err, r.stdout, hub.Restarts())
	}
	if r = run(t, hub, "", "set", "temp"); r.err == nil {
		t.Fatal("set without a setting must fail")
	}
	if r = run(t, hub, "", "set", "temp", "--rm=false"); r.err != nil || !strings.Contains(r.stdout, "stays when it stops") {
		t.Fatalf("set --rm=false: %v %q", r.err, r.stdout)
	}
	if r = run(t, hub, "", "stop", "temp"); r.err != nil || !strings.HasPrefix(r.stdout, "Stopped temp") {
		t.Fatalf("stop of a kept den: %v %q", r.err, r.stdout)
	}
	if r = run(t, hub, "", "set", "temp", "--rm"); r.err == nil {
		t.Fatal("turning on --rm of a stopped den must fail")
	}

	r = run(t, hub, "", "create", "--kind", "shell", "--name", "temp2", "--rm")
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r = run(t, hub, "", "stop", "temp2", "--yes"); r.err != nil || !strings.HasPrefix(r.stdout, "Stopped and deleted temp2") {
		t.Fatalf("stop --yes: %v %q", r.err, r.stdout)
	}
	if r = run(t, hub, "", "ls"); strings.Contains(r.stdout, "temp2") {
		t.Fatalf("the deleted den is listed: %s", r.stdout)
	}
}

// rm refuses a den whose container is in another engine, and --forget is only for such a den.
func TestRmForget(t *testing.T) {
	hub := newHub(t)
	const text = "the container is in another engine: knoll den rm --forget"
	for _, id := range []string{"aaaaaaaaaaaa", deskID} {
		hub.UpdateDen("n1", id, func(b *model.Den) { b.State, b.Error, b.EngineOther = model.StateStopped, text, true })
	}
	hub.AddDen("n1", model.Den{ID: jobID, Name: "job", Kind: model.KindShell, State: model.StateRunning})
	if r := run(t, hub, "", "ls"); strings.Count(r.stdout, "stopped: in another engine ") != 2 || strings.Contains(r.stdout, text) || strings.Count(r.stderr, text) != 1 {
		t.Fatalf("ls: %+v", r)
	}
	if r := run(t, hub, "", "rm", "dev"); r.err == nil || !strings.Contains(r.stderr, text) {
		t.Fatalf("rm: %+v", r)
	}
	// One den that Knoll can delete does not stop the others, and it stays.
	r := run(t, hub, "", "rm", "--forget", "dev", "job", "desk")
	if r.err == nil || !strings.Contains(r.err.Error(), "could not remove job") || !strings.Contains(r.stdout, "Removed dev (aaaaaaaaaaaa) from Knoll only") {
		t.Fatalf("rm --forget: %+v", r)
	}
	wantCalls(t, hub, "delete aaaaaaaaaaaa", "forget aaaaaaaaaaaa", "forget "+jobID, "forget "+deskID)
	if r = run(t, hub, "", "ls"); strings.Contains(r.stdout, "dev") || !strings.Contains(r.stdout, "job") {
		t.Fatalf("ls: %s", r.stdout)
	}

	onTerminal(t)
	r = run(t, hub, "n\n", "rm", "--forget", "job")
	if questions(r) != 1 {
		t.Fatalf("question: %+v", r)
	}
	for _, want := range []string{"from Knoll only", "not deleted", "secret values stay in the den",
		"If its engine is used again, the den comes back as a den of this computer only, not in the team."} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("the question has no %q: %s", want, r.stderr)
		}
	}
}

// An old node ignores forget and would delete the den: the CLI sends nothing.
func TestRmForgetOnAnOldNode(t *testing.T) {
	hub := newHub(t)
	hub.SetNodeVersion("n1", "0.3.1")
	r := run(t, hub, "", "rm", "--forget", "dev")
	if r.err == nil || !strings.Contains(r.stderr, "needs Knoll v"+model.NodeFeatureSince[model.FeatureDenForget]) {
		t.Fatalf("rm --forget on an old node: %+v", r)
	}
	wantCalls(t, hub)
}

// An old node would keep the den: the CLI refuses --rm and creates nothing.
func TestCreateRmOnAnOldNode(t *testing.T) {
	hub := newHub(t)
	hub.SetNodeVersion("n1", "0.2.28")
	r := run(t, hub, "", "create", "--kind", "shell", "--name", "temp", "--rm")
	if r.err == nil || !strings.Contains(r.err.Error(), "needs Knoll v"+model.NodeFeatureSince[model.FeatureDeleteOnStop]) {
		t.Fatalf("create --rm on an old node: %v", r.err)
	}
	if r = run(t, hub, "", "ls"); strings.Contains(r.stdout, "temp") {
		t.Fatalf("an old node got the den: %s", r.stdout)
	}
}
