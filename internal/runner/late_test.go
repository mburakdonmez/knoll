package runner

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// lateEngine finishes a create call when the test says so (finish), also after the client ended the call.
type lateEngine struct {
	ctxBackend
	in chan struct{} // gets a value when a create call runs

	mu        sync.Mutex
	holds     bool
	specs     []backend.Spec
	volumes   int           // RemoveVolumes calls
	lost      chan struct{} // closed: the connection of the create call breaks
	removeErr error
}

func newLateEngine(f *fakeBackend) *lateEngine {
	return &lateEngine{ctxBackend: ctxBackend{f}, in: make(chan struct{}, 10), holds: true, lost: make(chan struct{})}
}

func (e *lateEngine) set(change func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	change()
}

func (e *lateEngine) Create(ctx context.Context, spec backend.Spec) (string, error) {
	e.mu.Lock()
	holds := e.holds
	if holds {
		e.specs = append(e.specs, spec)
	}
	e.mu.Unlock()
	if !holds {
		return e.fakeBackend.Create(ctx, spec)
	}
	e.in <- struct{}{}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-e.lost:
		return "", fmt.Errorf("%w: the connection closed", backend.ErrUnavailable)
	}
}

func (e *lateEngine) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.fakeBackend.List(ctx, labels)
}

func (e *lateEngine) Remove(ctx context.Context, id string) error {
	e.mu.Lock()
	err := e.removeErr
	e.mu.Unlock()
	if err != nil {
		return err
	}
	return e.fakeBackend.Remove(ctx, id)
}

func (e *lateEngine) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	e.set(func() { e.volumes++ })
	return e.fakeBackend.RemoveVolumes(ctx, labels)
}

// finish makes the containers of the create calls that ran.
func (e *lateEngine) finish(t *testing.T) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, spec := range e.specs {
		if _, err := e.fakeBackend.Create(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	e.specs, e.holds = nil, false
}

func shortLate(t *testing.T) {
	t.Helper()
	first, last := lateFirst, lateLast
	lateFirst, lateLast = 5*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { lateFirst, lateLast = first, last })
}

func lateRows(t *testing.T, r *Runner) int {
	t.Helper()
	rows, err := r.store.LateContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func leftIn(f *fakeBackend) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fmt.Sprintf("%d containers, %d volumes", len(f.conts), len(f.volumes))
}

// wantNothing checks that no den, no container and no volume is left, now and after a restart of Knoll.
func wantNothing(t *testing.T, r *Runner, d deps, f *fakeBackend) {
	t.Helper()
	ctx := context.Background()
	for _, when := range []string{"after the delete", "after a restart of Knoll"} {
		waitFor(t, "the end of the late containers "+when, func() bool { return lateRows(t, r) == 0 })
		if dens, err := r.List(ctx); err != nil || len(dens) != 0 {
			t.Fatalf("%s: dens %+v, %v", when, dens, err)
		}
		if got := leftIn(f); got != "0 containers, 0 volumes" {
			t.Fatalf("%s: %s", when, got)
		}
		r.Close()
		r = newEngineTestRunner(t, r.cfg.Home, d, Config{})
	}
}

// The user deletes a den during the create call, and the engine finishes the call after that. The den never comes back,
// also when no other den exists in that engine.
func TestDeletedDenDoesNotComeBack(t *testing.T) {
	for _, temporary := range []bool{false, true} {
		for _, when := range []string{"in the same process", "while Knoll does not run", "after a restart", "with a stop of Knoll before the delete"} {
			t.Run(fmt.Sprintf("%s, temporary %v", when, temporary), func(t *testing.T) {
				shortLate(t)
				ctx := context.Background()
				f := seedImages(newFake())
				e := newLateEngine(f)
				d := twoEngines(nil, e)
				home := tempHome(t)
				r := newEngineTestRunner(t, home, d, Config{})
				restart := func() {
					r.Close()
					r = newEngineTestRunner(t, home, d, Config{})
				}
				b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary})
				if err != nil {
					t.Fatal(err)
				}
				within(t, "the create call", e.in)
				if when == "with a stop of Knoll before the delete" {
					restart()
				}
				if err := r.Delete(ctx, b.ID); err != nil {
					t.Fatalf("delete: %v", err)
				}
				if !isGone(r, b.ID) {
					t.Fatal("the record stays after the delete")
				}
				switch when {
				case "while Knoll does not run":
					r.Close()
					e.finish(t)
					r = newEngineTestRunner(t, home, d, Config{})
				case "after a restart":
					restart()
					e.finish(t)
				default:
					e.finish(t)
				}
				waitFor(t, "the removal of the late container", func() bool { return leftIn(f) == "0 containers, 0 volumes" })
				wantNothing(t, r, d, f)
			})
		}
	}
}

// A lost connection is no answer of the engine: an empty list does not prove that no container comes.
func TestLostCreateCall(t *testing.T) {
	for _, tc := range []string{"the user deletes the den", "a temporary den", "the den stays"} {
		t.Run(tc, func(t *testing.T) {
			shortLate(t)
			ctx := context.Background()
			f := seedImages(newFake())
			e := newLateEngine(f)
			d := twoEngines(nil, e)
			r := newEngineTestRunner(t, tempHome(t), d, Config{})
			b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: tc == "a temporary den"})
			if err != nil {
				t.Fatal(err)
			}
			within(t, "the create call", e.in)
			close(e.lost)
			waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
			if tc == "a temporary den" {
				wantGone(t, r, f, b.ID, "its creation failed")
				e.finish(t)
				wantNothing(t, r, d, f)
				return
			}
			if rec := stored(t, r, b.ID); rec.State != model.StateError || homeIdentity(rec) != f.info.Identity {
				t.Fatalf("the record: %s %q, home engine %q", rec.State, rec.Error, rec.HomeEngine)
			}
			if tc == "the den stays" {
				e.finish(t)
				getDen(t, r, b.ID)
				if _, err := r.Start(ctx, b.ID); err != nil {
					t.Fatalf("start of the den with its late container: %v", err)
				}
				if got := leftIn(f); got != "1 containers, 1 volumes" {
					t.Fatal(got)
				}
				return
			}
			if err := r.Delete(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			e.finish(t)
			wantNothing(t, r, d, f)
		})
	}
}

// An engine that refuses the container answered the call: nothing comes, and Knoll waits for nothing.
func TestRefusedCreateLeavesNoLateContainer(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, failingCreate{f}), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateError)
	if h := stored(t, r, b.ID).HomeEngine; h != homeNone {
		t.Fatalf("home engine %q", h)
	}
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	// A den with a container leaves nothing either.
	ok := newTestRunner(t, tempHome(t), f, Config{})
	c := shellDen(t, ok, "dev")
	if err := ok.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if a, b := lateRows(t, r), lateRows(t, ok); a+b != 0 {
		t.Fatalf("%d and %d late containers", a, b)
	}
}

// Knoll removes only the container of the den that the user deleted. Each other container without a record keeps its rule.
func TestLateRemovalTouchesNothingElse(t *testing.T) {
	shortLate(t)
	ctx := context.Background()
	f := seedImages(newFake())
	e := newLateEngine(f)
	e.holds = false
	d := twoEngines(nil, e)
	home := tempHome(t)
	r := newEngineTestRunner(t, home, d, Config{})
	keep, forgotten, unknown, back := shellDen(t, r, "keep"), shellDen(t, r, "forgotten"), shellDen(t, r, "unknown"), shellDen(t, r, "back")

	e.set(func() { e.holds = true })
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	within(t, "the create call", e.in)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	r.Close()

	// While Knoll does not run: the user removed one den from Knoll only, knoll.db lost another one, and an older Knoll
	// adopted the container of a den that has a row here.
	s, err := store.Open(home + "/knoll.db")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.Get(ctx, back.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{s.Forget(ctx, forgotten.ID), s.Delete(ctx, unknown.ID), s.DeleteLate(ctx, back.ID), s.Insert(ctx, rec), s.Close()} {
		if err != nil {
			t.Fatal(err)
		}
	}
	e.finish(t)
	r = newEngineTestRunner(t, home, d, Config{})
	waitFor(t, "the removal of the late container", func() bool { return denContainer(f, b.ID) == nil && lateRows(t, r) == 0 })
	for _, den := range []model.Den{keep, forgotten, unknown, back} {
		if got := getDen(t, r, den.ID); got.State != model.StateRunning {
			t.Errorf("den %s shows %s %q", den.Name, got.State, got.Error)
		}
	}
	if got := leftIn(f); got != "4 containers, 4 volumes" {
		t.Fatal(got)
	}
	// The den that came back has a row from before. A removal from Knoll only ends it: the den can come back again.
	r.Close()
	if s, err = store.Open(home + "/knoll.db"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Forget(ctx, back.ID), s.Close()); err != nil {
		t.Fatal(err)
	}
	r = newEngineTestRunner(t, home, d, Config{})
	getDen(t, r, back.ID)
}
