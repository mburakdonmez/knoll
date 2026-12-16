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
