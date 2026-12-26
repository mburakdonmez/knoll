package runner

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
)

// While a link is removed, no path stores a new den of it, and a refused call leaves nothing. Other links and
// local dens are free.
func TestLinkGateOnEachPath(t *testing.T) {
	ctx := context.Background()
	f, gate := cloneFake(), &LinkGate{}
	r := newTestRunner(t, tempHome(t), f, Config{LinkGate: gate})
	src := linkDen(t, r, "l1", model.CreateDenRequest{Name: "dev"})
	archive := exportArchive(t, r, src.ID, true)
	l1 := WithLink(ctx, "l1")
	manifest := func(id string) model.CloneManifest {
		return model.CloneManifest{CloneID: id, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
			Den: model.Den{Name: "in-" + id[10:], Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	}
	clone := func(ctx context.Context) error {
		res, err := r.Clone(ctx, src.ID, model.CloneRequest{})
		if err == nil {
			waitJob(t, r, res.Job.ID) // a den is the source of one clone at a time
		}
		return err
	}
	paths := map[string]func() error{
		"create": func() error {
			_, err := r.Create(l1, model.CreateDenRequest{Kind: model.KindShell})
			return err
		},
		"clone through the link": func() error { return clone(l1) },
		"clone by the local hub": func() error { return clone(ctx) },
		"clone from another node": func() error {
			_, err := r.PrepareCloneIn(WithCloneGrant(l1, "aaaaaaaaaab0"), manifest("aaaaaaaaaab0"))
			return err
		},
		"import": func() error {
			_, err := r.ImportDen(l1, bytes.NewReader(archive), model.ImportDenRequest{})
			return err
		},
	}
	imgs := cloneImages(f)
	gate.Close("l1")
	for name, call := range paths {
		if err := call(); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "this link is being removed") {
			t.Errorf("%s = %v", name, err)
		}
		archiveLeftNothing(t, r, f, 1, imgs)
	}
	if _, err := r.Create(WithLink(ctx, "l2"), model.CreateDenRequest{Kind: model.KindShell}); err != nil {
		t.Errorf("create through another link = %v", err)
	}
	if _, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{}); err != nil {
		t.Errorf("local import = %v", err)
	}
	gate.Open("l1")
	for name, call := range paths {
		if err := call(); err != nil {
			t.Errorf("%s with an open gate = %v", name, err)
		}
	}
}

// Close returns after the inserts that passed the gate.
func TestLinkGateWaitsForInserts(t *testing.T) {
	g := &LinkGate{}
	entered, release, stored := make(chan struct{}), make(chan struct{}), false
	go func() {
		_ = g.Insert("l1", func() error { close(entered); <-release; stored = true; return nil })
	}()
	<-entered
	time.AfterFunc(20*time.Millisecond, func() { close(release) })
	if opened := g.Close("l1", "l2"); !stored || len(opened) != 2 {
		t.Fatalf("stored %v, closed %v", stored, opened)
	}
	if opened := g.Close("l1"); len(opened) != 0 {
		t.Fatalf("closed again: %v", opened)
	}
	if err := g.Insert("l1", func() error { t.Error("the insert ran"); return nil }); Code(err) != model.ErrConflict {
		t.Fatalf("insert = %v", err)
	}
	var none *LinkGate
	if err := none.Insert("l1", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
