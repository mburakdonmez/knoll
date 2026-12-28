package runner

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// An older Knoll does not know late_containers. It adopted a late container, and there the user removed the den from Knoll
// only, or kept it. The den is not deleted, so Knoll never removes its container, and no row stays.
func TestLateContainerThatAnOlderKnollAdopted(t *testing.T) {
	for _, tc := range []string{"removed from Knoll only", "kept"} {
		t.Run(tc, func(t *testing.T) {
			shortLate(t)
			ctx := context.Background()
			f := seedImages(newFake())
			d := twoEngines(nil, f)
			home := tempHome(t)
			r := newEngineTestRunner(t, home, d, Config{})
			b := shellDen(t, r, "dev")
			rec := stored(t, r, b.ID)
			r.Close()
			s, err := store.Open(home + "/knoll.db")
			if err != nil {
				t.Fatal(err)
			}
			steps := []error{s.DeleteLate(ctx, b.ID), s.Insert(ctx, rec)}
			if tc == "removed from Knoll only" { // the old Forget leaves the row of late_containers
				steps = append(steps, s.Forget(ctx, b.ID), s.Insert(ctx, rec), s.DeleteLate(ctx, b.ID))
			}
			if err := errors.Join(append(steps, s.Close())...); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				r = newEngineTestRunner(t, home, d, Config{})
				r.lateSoon()
				time.Sleep(5 * lateFirst) // for some looks, which must do nothing
				if got := getDen(t, r, b.ID); got.State != model.StateRunning {
					t.Fatalf("the den shows %s %q", got.State, got.Error)
				}
				if got := leftIn(f); got != "1 containers, 1 volumes" {
					t.Fatal(got)
				}
				r.Close()
			}
			r = newEngineTestRunner(t, home, d, Config{})
			if err := r.Delete(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			if waits, err := r.store.Forgotten(ctx, b.ID); err != nil || waits {
				t.Fatalf("the id waits after the delete: %v, %v", waits, err)
			}
			wantNothing(t, r, d, f)
		})
	}
}

func lists(f *fakeBackend) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

// The look for volumes costs one engine call for each den. An old den gets it one time after a start of Knoll, and a new
// delete does not repeat it.
func TestLooksForOldVolumes(t *testing.T) {
	shortLate(t)
	old := lateVolumes
	lateVolumes = 0
	t.Cleanup(func() { lateVolumes = old })
	ctx := context.Background()
	f := seedImages(newFake())
	e := newLateEngine(f)
	e.holds = false
	home := tempHome(t)
	r := newEngineTestRunner(t, home, twoEngines(nil, e), Config{})
	rec := stored(t, r, shellDen(t, r, "dev").ID)
	wait := func(id string) {
		rec.ID, rec.Name, rec.ContainerID = id, "den-"+id, ""
		if err := errors.Join(r.store.Insert(ctx, rec), r.store.DeleteLate(ctx, id)); err != nil {
			t.Fatal(err)
		}
	}
	calls := func() (n int) { e.set(func() { n = e.volumes }); return n }
	for _, id := range []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc"} {
		wait(id)
	}
	for _, want := range []int{3, 4} {
		if want == 4 {
			wait("dddddddddddd")
		}
		for range 3 {
			r.lateSoon()
			from := lists(f)
			waitFor(t, "two more looks", func() bool { return lists(f) >= from+2 })
		}
		if got := calls(); got != want {
			t.Fatalf("%d looks for volumes, want %d", got, want)
		}
	}
}

// Knoll tries a removal that failed again, and never adopts the container meanwhile.
func TestFailedLateRemovalIsTriedAgain(t *testing.T) {
	shortLate(t)
	ctx := context.Background()
	f := seedImages(newFake())
	e := newLateEngine(f)
	d := twoEngines(nil, e)
	home := tempHome(t)
	r := newEngineTestRunner(t, home, d, Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the create call", e.in)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	e.set(func() { e.removeErr = errors.New("the disk is busy") })
	e.finish(t)
	r.Close()
	r = newEngineTestRunner(t, home, d, Config{})
	for range 3 {
		if dens, err := r.List(ctx); err != nil || len(dens) != 0 {
			t.Fatalf("dens %+v, %v", dens, err)
		}
		r.lateSoon()
	}
	if f.count() != 1 || lateRows(t, r) != 1 {
		t.Fatalf("%d containers, %d rows", f.count(), lateRows(t, r))
	}
	e.set(func() { e.removeErr = nil })
	waitFor(t, "the removal", func() bool { return f.count() == 0 })
	wantNothing(t, r, d, f)
}

// The create call made the volume and no container.
func TestLateVolume(t *testing.T) {
	shortLate(t)
	lateLast = time.Hour
	ctx := context.Background()
	f := seedImages(newFake())
	e := newLateEngine(f)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, e), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the create call", e.in)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	e.set(func() {
		f.set(func() { f.volumes["knoll-"+b.ID+"-home"] = e.specs[0].Labels })
	})
	waitFor(t, "the removal of the volume", func() bool { return leftIn(f) == "0 containers, 0 volumes" })
	if lateRows(t, r) != 1 { // the container can still come
		t.Fatal("Knoll does not wait for the container any more")
	}
}

// A clone or an import that ends during its create call has the same rule, and its id stays reserved.
func TestLateContainerOfAClone(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*Runner, *lateEngine, deps) {
		shortLate(t)
		e := newLateEngine(cloneFake())
		e.holds = false
		d := twoEngines(nil, e)
		return newEngineTestRunner(t, tempHome(t), d, Config{}), e, d
	}
	t.Run("on this node", func(t *testing.T) {
		r, e, _ := setup(t)
		src := cloneSourceDen(t, r, e.fakeBackend, "dev")
		e.set(func() { e.holds = true })
		res, err := r.Clone(ctx, src.ID, model.CloneRequest{Name: "copy"})
		if err != nil {
			t.Fatal(err)
		}
		within(t, "the create call", e.in)
		if err := r.Delete(ctx, res.Clone.ID); err != nil {
			t.Fatal(err)
		}
		// The engine still has the image of the clone while it makes the container.
		ref := e.specs[0].Image
		e.set(func() { e.fakeBackend.setImage(ref, shellTree()) })
		e.finish(t)
		waitFor(t, "the removal of the late container", func() bool {
			return lateRows(t, r) == 0 && leftIn(e.fakeBackend) == "1 containers, 1 volumes" && len(cloneImages(e.fakeBackend)) == 0
		})
		if dens, err := r.List(ctx); err != nil || len(dens) != 1 || dens[0].ID != src.ID || dens[0].State != model.StateRunning {
			t.Fatalf("dens %+v, %v", dens, err)
		}
	})
	t.Run("from another node", func(t *testing.T) {
		r, e, d := setup(t)
		e.set(func() { e.holds = true })
		const cid = "dddddddddddd"
		m := model.CloneManifest{CloneID: cid, Source: "eeeeeeeeeeee", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
			Den: model.Den{Name: "copy", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
		in := WithCloneGrant(WithLink(ctx, "l1"), cid)
		if _, err := r.PrepareCloneIn(in, m); err != nil {
			t.Fatal(err)
		}
		body, done := zstdOf(t, nil), make(chan error, 1)
		go func() {
			_, err := r.ReceiveCloneSection(in, cid, model.CloneSectionHome, body)
			done <- err
		}()
		within(t, "the create call", e.in)
		if err := r.Delete(WithLink(ctx, "l1"), cid); err != nil {
			t.Fatal(err)
		}
		if err := within(t, "the end of the clone", done); err == nil {
			t.Fatal("the clone worked")
		}
		if _, err := r.PrepareCloneIn(in, m); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "can still come") {
			t.Fatalf("a new clone with the id of a late container: %v", err)
		}
		e.finish(t)
		wantNothing(t, r, d, e.fakeBackend)
	})
}
