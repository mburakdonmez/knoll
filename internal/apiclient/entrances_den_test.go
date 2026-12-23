package apiclient_test

import (
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestDenEntrancesNodeAPI(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "db", Kind: model.KindShell, State: model.StateRunning})
	hub.AddDen("n1", model.Den{ID: "bbbbbbbbbbbb", Name: "app", Kind: model.KindShell, State: model.StateRunning})
	c := apiclient.New(hub.URL(), "tok")
	ctx := t.Context()

	e, err := c.CreateDenEntrance(ctx, "n1", "bbbbbbbbbbbb", model.EntranceRequest{Den: "aaaaaaaaaaaa", RemotePort: 5432})
	if err != nil || e.ListenDen != "bbbbbbbbbbbb" || e.Port != 5432 {
		t.Fatalf("create: %+v %v", e, err)
	}
	if l, err := c.NodeEntrances(ctx, "n1"); err != nil || len(l) != 1 {
		t.Fatalf("node list: %+v %v", l, err)
	}
	if l, err := c.DenEntrances(ctx, "n1", "aaaaaaaaaaaa"); err != nil || len(l) != 0 {
		t.Fatalf("den list of the target: %+v %v", l, err)
	}
	if got, err := c.UpdateDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID, model.EntrancePatch{Running: new(false)}); err != nil || got.State != model.ForwardStopped {
		t.Fatalf("update: %+v %v", got, err)
	}
	hold, err := c.HoldDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hold.Ended() {
		t.Fatal("an open hold did not end")
	}
	if err := c.RemoveDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID); err != nil {
		t.Fatal(err)
	}
	if <-hold.Done(); !hold.Ended() {
		t.Fatal("the node ended the entrance: Ended must be true")
	}
	if err := c.RemoveDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID); !apiclient.IsNotFound(err) {
		t.Fatalf("remove again: %v", err)
	}
	if _, err := c.HoldDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID); !apiclient.IsNotFound(err) {
		t.Fatalf("hold of a removed entrance: %v", err)
	}
	// A cut is not an end.
	if e, err = c.CreateDenEntrance(ctx, "n1", "bbbbbbbbbbbb", model.EntranceRequest{Den: "aaaaaaaaaaaa", RemotePort: 5432}); err != nil {
		t.Fatal(err)
	}
	if hold, err = c.HoldDenEntrance(ctx, "n1", "bbbbbbbbbbbb", e.ID); err != nil {
		t.Fatal(err)
	}
	for len(hub.HeldEntrances()) == 0 {
		time.Sleep(time.Millisecond)
	}
	hub.CutHolds()
	if <-hold.Done(); hold.Ended() {
		t.Fatal("a cut hold must not look like the end of the entrance")
	}
	// An old node answers 404 for the paths it does not know.
	hub.SetNodeVersion("n1", "0.2.20")
	if _, err := c.DenEntrances(ctx, "n1", "cccccccccccc"); !apiclient.IsNeedsUpgrade(err) {
		t.Fatalf("old node: %v", err)
	}
}
