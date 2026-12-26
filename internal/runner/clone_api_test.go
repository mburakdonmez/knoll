package runner_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// The Node API takes the clone grant only from a link-scoped request.
func TestCloneAPIGrant(t *testing.T) {
	a := newActHarness(t)
	cid := "0123456789ab"
	m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}

	a.hdr = http.Header{model.CloneGrantHeader: {cid}}
	if code := a.call("POST", "/api/v1/clones", m, nil); code != http.StatusForbidden {
		t.Fatalf("local request with a grant header: %d", code)
	}
	a.link, a.hdr = "l1", nil
	if code := a.call("POST", "/api/v1/clones", m, nil); code != http.StatusForbidden {
		t.Fatalf("link without the grant header: %d", code)
	}
	a.hdr = http.Header{model.CloneGrantHeader: {"0123456789ac"}}
	if code := a.call("POST", "/api/v1/clones", m, nil); code != http.StatusForbidden {
		t.Fatalf("grant of another clone: %d", code)
	}
	a.hdr = http.Header{model.CloneGrantHeader: {cid}}
	var b model.Den
	if code := a.call("POST", "/api/v1/clones", m, &b); code != http.StatusCreated || b.ID != cid || b.State != model.StateCreating ||
		b.Clone == nil || b.Clone.Role != model.CloneRoleTarget {
		t.Fatalf("prepare: %d %+v", code, b)
	}
	var st model.CloneState
	if code := a.call("GET", "/api/v1/clones/"+cid, nil, &st); code != http.StatusOK || st.State != model.CloneStateReceiving {
		t.Fatalf("state: %d %+v", code, st)
	}
	a.hdr = nil
	if code := a.call("DELETE", "/api/v1/clones/"+cid, nil, nil); code != http.StatusForbidden {
		t.Fatalf("abort without the grant: %d", code)
	}
	a.hdr = http.Header{model.CloneGrantHeader: {cid}}
	if code := a.call("DELETE", "/api/v1/clones/"+cid, nil, nil); code != http.StatusNoContent {
		t.Fatalf("abort: %d", code)
	}
	if code := a.call("GET", "/api/v1/clones/"+cid, nil, nil); code != http.StatusNotFound {
		t.Fatalf("state after the abort: %d", code)
	}
	if _, err := a.r.Get(runner.WithLink(context.Background(), "l1"), cid); runner.Code(err) != model.ErrNotFound {
		t.Fatalf("the aborted clone stays: %v", err)
	}
}

// A clone through a link to another node needs the relay grant.
func TestCloneAPIOtherNodeNeedsRelay(t *testing.T) {
	a := newActHarness(t)
	a.link = "l1"
	var b model.Den
	if code := a.call("POST", "/api/v1/dens", model.CreateDenRequest{Kind: model.KindShell, Name: "dev"}, &b); code != http.StatusCreated {
		t.Fatalf("create: %d", code)
	}
	runner.WaitState(t, a.r, b.ID, model.StateRunning)
	var src model.CloneSource
	if code := a.call("GET", "/api/v1/dens/"+b.ID+"/clone/source", nil, &src); code != http.StatusOK || src.Den.ID != b.ID || !src.LinkScoped {
		t.Fatalf("source: %d %+v", code, src)
	}
	var plan model.ClonePlan
	if code := a.call("POST", "/api/v1/clones/check", model.CloneCheckRequest{Source: src}, &plan); code != http.StatusOK || plan.Name != "dev-copy" {
		t.Fatalf("check: %d %+v", code, plan)
	}
	if code := a.call("POST", "/api/v1/dens/"+b.ID+"/clone", model.CloneRequest{Node: "other"}, nil); code != http.StatusForbidden {
		t.Fatalf("another node without the relay grant: %d", code)
	}
	a.link = ""
	if code := a.call("POST", "/api/v1/dens/"+b.ID+"/clone", model.CloneRequest{Node: "other"}, nil); code != http.StatusBadRequest {
		t.Fatalf("another node from a local request: %d", code)
	}
}
