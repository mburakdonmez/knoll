package mcp_test

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestCloneDen(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{{Kind: model.KindDesktop, Status: model.ImageMissing}})

	res := call(t, ctx, cs, "clone_den", map[string]any{"den": "desk", "root_fs": "drop"})
	if !res.IsError || !strings.Contains(text(res), `image_missing`) ||
		!strings.Contains(text(res), `Call prepare_node with node "n1", runtime "docker", images ["desktop"]`) {
		t.Fatalf("blocked: %s", text(res))
	}
	if n := len(hub.CloneRequests()); n != 0 {
		t.Fatalf("a blocked clone must not call the node: %d calls", n)
	}

	res = call(t, ctx, cs, "clone_den", map[string]any{"den": "desk", "name": "desk-2"})
	if res.IsError || !strings.Contains(text(res), `"name": "desk-2"`) || !strings.Contains(text(res), `"state": "running"`) ||
		!strings.Contains(text(res), "no forwards, entrances, routes or secrets") || strings.Contains(text(res), "hunter2") {
		t.Fatalf("clone: %s", text(res))
	}

	hub.FailNextJob(model.JobDenClone, "disk full")
	res = call(t, ctx, cs, "clone_den", map[string]any{"den": "desk", "name": "desk-3"})
	if !res.IsError || !strings.Contains(text(res), "ended failed: disk full") {
		t.Fatalf("failed job: %s", text(res))
	}
	res = call(t, ctx, cs, "clone_den", map[string]any{"den": "desk", "wait": false})
	if res.IsError || !strings.Contains(text(res), `"kind": "den_clone"`) || !strings.Contains(text(res), `"name": "desk-copy"`) {
		t.Fatalf("no wait: %s", text(res))
	}
}

func TestCloneDenDeleteOnStop(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "temp", Kind: model.KindShell, State: model.StateRunning,
		Engine: model.EngineDocker, Isolation: model.RuntimeRunc, Image: "knoll/shell:1", DeleteOnStop: true})

	res := call(t, ctx, cs, "clone_den", map[string]any{"den": "temp", "name": "temp-2"})
	if res.IsError || strings.Contains(text(res), `"delete_on_stop": true`) {
		t.Fatalf("a clone of a temporary den is not temporary: %s", text(res))
	}
	res = call(t, ctx, cs, "clone_den", map[string]any{"den": "temp", "name": "temp-3", "delete_on_stop": true})
	if res.IsError || !strings.Contains(text(res), `"delete_on_stop": true`) {
		t.Fatalf("clone with delete_on_stop: %s", text(res))
	}
	reqs := hub.CloneRequests()
	if len(reqs) != 2 || reqs[0].DeleteOnStop || reqs[0].Live || !reqs[1].DeleteOnStop {
		t.Fatalf("requests: %+v", reqs)
	}
}
