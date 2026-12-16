package runner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

func ids(t *testing.T, r *Runner, ctx context.Context) map[string]bool {
	t.Helper()
	list, err := r.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, b := range list {
		out[b.ID] = true
	}
	return out
}

func TestLinkScopeIsolation(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r := newTestRunner(t, home, f, Config{})
	local := context.Background()
	linkA := WithLink(local, "link-a")
	linkB := WithLink(local, "link-b")

	a, err := r.Create(linkA, model.CreateDenRequest{Kind: model.KindShell, Name: "via-a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Create(linkB, model.CreateDenRequest{Kind: model.KindShell, Name: "via-b"})
	if err != nil {
		t.Fatal(err)
	}
	l, err := r.Create(local, model.CreateDenRequest{Kind: model.KindShell, Name: "local"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID, l.ID} {
		waitState(t, r, id, model.StateRunning)
	}
	if a.Labels[backend.LabelLink] != "link-a" || b.Labels[backend.LabelLink] != "link-b" || l.Labels[backend.LabelLink] != "" {
		t.Fatalf("labels a=%v b=%v local=%v", a.Labels, b.Labels, l.Labels)
	}
	conts, _ := f.List(local, map[string]string{backend.LabelDen: a.ID})
	if len(conts) != 1 || conts[0].Labels[backend.LabelLink] != "link-a" {
		t.Fatalf("container labels %+v", conts)
	}

	if got := ids(t, r, linkA); len(got) != 1 || !got[a.ID] {
		t.Fatalf("link a sees %v", got)
	}
	if got := ids(t, r, linkB); len(got) != 1 || !got[b.ID] {
		t.Fatalf("link b sees %v", got)
	}
	if got := ids(t, r, local); len(got) != 3 {
		t.Fatalf("local sees %v", got)
	}

	// Every call on a den of another scope answers not_found.
	notFound := func(name string, err error) {
		t.Helper()
		if Code(err) != model.ErrNotFound {
			t.Fatalf("%s: err %v, want not_found", name, err)
		}
	}
	_, err = r.Get(linkB, a.ID)
	notFound("get", err)
	_, err = r.Get(linkA, l.ID)
	notFound("get local den through a link", err)
	_, err = r.Stop(linkB, a.ID)
	notFound("stop", err)
	_, err = r.Exec(linkB, a.ID, model.ExecRequest{Cmd: []string{"true"}})
	notFound("exec", err)
	notFound("delete", r.Delete(linkB, a.ID))
	if _, err := r.Get(linkA, a.ID); err != nil {
		t.Fatalf("own den: %v", err)
	}

	info, err := r.Info(linkA)
	if err != nil {
		t.Fatal(err)
	}
	if info.Dens.Total != 1 || info.Dens.Running != 1 {
		t.Fatalf("link a counts %+v", info.Dens)
	}
	if info, _ := r.Info(local); info.Dens.Total != 3 {
		t.Fatalf("local counts %+v", info.Dens)
	}
	if err := r.Delete(local, b.ID); err != nil {
		t.Fatalf("local hub deletes any den: %v", err)
	}
}

func TestLinkScopeSurvivesAdoption(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r1 := newTestRunner(t, home, f, Config{})
	a, err := r1.Create(WithLink(context.Background(), "link-a"), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r1, a.ID, model.StateRunning)
	r1.Close()

	// knoll.db lost: the container label alone must restore the scope.
	other := tempHome(t)
	node, err := os.ReadFile(filepath.Join(home, "node-id"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "node-id"), node, 0o600); err != nil {
		t.Fatal(err)
	}
	r2 := newTestRunner(t, other, f, Config{})
	if got := ids(t, r2, WithLink(context.Background(), "link-a")); !got[a.ID] {
		t.Fatalf("link a lost its den after adoption: %v", got)
	}
	if got := ids(t, r2, WithLink(context.Background(), "link-b")); len(got) != 0 {
		t.Fatalf("link b sees %v", got)
	}
}
