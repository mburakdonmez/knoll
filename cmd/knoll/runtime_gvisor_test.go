package main

import (
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// `knoll runtime ls` tells which runtime does not answer, since when, and what to do.
func TestRuntimeLsNoAnswer(t *testing.T) {
	hub := newHub(t)
	at := time.Now().Add(-5*time.Minute - time.Second)
	hub.SetEngines("n1", []model.Engine{{ID: model.EngineDocker, Name: "Docker", Status: model.EngineNotFound, Endpoint: "unix:///run/docker.sock",
		Detail: "Wait, restart Docker, or select another endpoint.", NoAnswerSince: &at, Actions: []string{model.EngineActionRefresh}}})
	r := runRuntime(t, hub, "ls")
	for _, want := range []string{"does not answer", "endpoint: unix:///run/docker.sock", "Wait, restart Docker", "no answer for 5m"} {
		if r.err != nil || !strings.Contains(r.stdout, want) || strings.Contains(r.stdout, "not_found") {
			t.Errorf("ls without %q: %v\n%s", want, r.err, r.stdout)
		}
	}
}

func TestRuntimeGVisorCommands(t *testing.T) {
	fastPolls(t)
	hub := newHub(t)
	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineDocker, Name: "Docker", Status: model.EngineRunning, Isolations: []string{"runc"}, DefaultIsolation: "runc",
			Actions: []string{model.EngineActionRefresh, model.EngineActionAddGVisor},
			GVisor:  &model.EngineGVisor{Setup: model.GVisorOrbStack, Name: "OrbStack", Latest: "20261019.0", Running: 2}},
	})
	r := runRuntime(t, hub, "ls")
	if r.err != nil || !strings.Contains(r.stdout, "gvisor add") || !strings.Contains(r.stdout, "default isolation: runc") ||
		!strings.Contains(r.stdout, "gvisor: not in OrbStack. Add it: knoll runtime gvisor add") {
		t.Fatalf("ls: %+v", r)
	}
	if r = runRuntime(t, hub, "gvisor", "add"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") ||
		!strings.Contains(r.err.Error(), "2 running containers restart") {
		t.Fatalf("add needs a confirm with the container count: %+v", r)
	}
	if len(hub.EngineActions()) != 0 {
		t.Fatal("a request before the confirm")
	}
	r = runRuntime(t, hub, "gvisor", "add", "--yes")
	if r.err != nil || !strings.Contains(r.stdout, "gVisor on node laptop: done") {
		t.Fatalf("add: %+v", r)
	}
	if reqs := hub.EngineActions(); len(reqs) != 1 || reqs[0].Action != model.EngineActionAddGVisor {
		t.Fatalf("requests %+v", reqs)
	}
	if r = runRuntime(t, hub, "gvisor", "remove", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "cannot remove gVisor now") {
		t.Fatalf("remove not offered: %+v", r)
	}
	if r = runRuntime(t, hub, "gvisor", "fix"); r.err == nil {
		t.Fatal("unknown action")
	}

	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineDocker, Name: "Docker", Status: model.EngineRunning, Isolations: []string{"runc", "runsc"},
			Actions: []string{model.EngineActionRefresh, model.EngineActionSetIsolation},
			GVisor:  &model.EngineGVisor{Setup: model.GVisorLinux, Name: "Docker Engine", Present: true, Latest: "20261019.0"}},
	})
	if r = runRuntime(t, hub, "ls"); !strings.Contains(r.stdout, "already in Docker Engine, set up outside Knoll") {
		t.Fatalf("ls: %+v", r)
	}
	if r = runRuntime(t, hub, "isolation", "docker", "runsc"); r.err != nil || !strings.Contains(r.stdout, "new dens use runsc") {
		t.Fatalf("isolation: %+v", r)
	}
	if r = runRuntime(t, hub, "isolation", "docker", "kata"); r.err == nil {
		t.Fatal("unknown isolation")
	}
}
