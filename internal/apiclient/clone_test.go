package apiclient_test

import (
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func codes(ps []model.CloneProblem) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}

func TestPlanCloneClientBlockers(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	clone := []string{model.FeatureClone}
	a := model.NodeSummary{ID: "na", Name: "mac", Online: true, Profile: "p", TeamID: "t1", Arch: "arm64", APIFeatures: clone}
	b := model.NodeSummary{ID: "nb", Name: "mac-2", Online: true, Profile: "p", TeamID: "t1", Arch: "arm64", APIFeatures: clone}
	other := model.NodeSummary{ID: "nc", Name: "work", Online: true, Profile: "p", TeamID: "t2", Arch: "arm64", APIFeatures: clone}
	old := model.NodeSummary{ID: "nd", Name: "old", Online: true, Profile: "p", TeamID: "t1", Version: "0.2.27"}
	for _, n := range []model.NodeSummary{a, b, other, old} {
		hub.AddNode(n)
	}
	hub.AddDen("na", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning, Engine: "docker", Isolation: "runc"})
	src, _ := apiclient.New(hub.URL(), "tok").ResolveNode(t.Context(), "na", apiclient.EffectOther)
	bur := &model.Den{ID: "aaaaaaaaaaaa", Name: "dev"}
	tg := apiclient.NewTarget(apiclient.New(hub.URL(), "tok"))
	plan := func(dst model.NodeSummary) *apiclient.PlannedClone {
		t.Helper()
		pc, err := tg.PlanClone(t.Context(), src, bur, &dst, model.CloneRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return pc
	}

	pc := plan(a)
	if len(pc.Plan.Blockers) != 0 || pc.Request.Node != "" || pc.Plan.Name != "dev-copy" || pc.Plan.DowntimeSec == 0 || pc.Source == nil {
		t.Fatalf("same node: %+v", pc)
	}
	if pc = plan(other); !slices.Equal(codes(pc.Plan.Blockers), []string{model.CloneProblemOtherTeam}) || pc.Source != nil {
		t.Fatalf("other team: %+v", pc.Plan.Blockers)
	}
	if pc = plan(old); !slices.Contains(codes(pc.Plan.Blockers), model.CloneProblemNeedsUpgrade) {
		t.Fatalf("old target node: %+v", pc.Plan.Blockers)
	}
	// The relay reports no clone feature: a clone to another node needs a newer relay.
	if pc = plan(b); !slices.Equal(codes(pc.Plan.Blockers), []string{model.CloneProblemNeedsUpgrade}) {
		t.Fatalf("old relay: %+v", pc.Plan.Blockers)
	}
	hub.SetRelayFeatures([]string{model.RelayFeatureClone})
	if pc = plan(b); len(pc.Plan.Blockers) != 0 || pc.Request.Node != "nb" || !slices.Contains(pc.Plan.Steps, "send-image") {
		t.Fatalf("other node: %+v %+v", pc.Request, pc.Plan)
	}
	// A den without a link clones only on its node.
	hub.SetCloneSource("aaaaaaaaaaaa", model.CloneSource{LinkScoped: false, HomeVolume: true})
	if pc = plan(b); !slices.Equal(codes(pc.Plan.Blockers), []string{model.CloneProblemNeedsRelay}) {
		t.Fatalf("local den: %+v", pc.Plan.Blockers)
	}
	// A source node that does not report a version: the 404 of the old endpoint becomes needs_upgrade.
	hub.SetNodeVersion("na", "0.2.27")
	if pc = plan(a); !slices.Equal(codes(pc.Plan.Blockers), []string{model.CloneProblemNeedsUpgrade}) {
		t.Fatalf("old source node: %+v", pc.Plan.Blockers)
	}
}
