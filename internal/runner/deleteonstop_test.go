package runner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// createEphemeral creates a running shell den with DeleteOnStop.
func createEphemeral(t *testing.T, r *Runner, name string) model.Den {
	t.Helper()
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Name: name, DeleteOnStop: true})
	if err != nil {
		t.Fatal(err)
	}
	if !b.DeleteOnStop {
		t.Fatalf("created den without delete_on_stop: %+v", b)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

// noSweep turns off the background sweep of temporary dens, for a test that reads one or sweeps itself: during the
// delete by a sweep, a list still has the den. Call it before the runner starts.
func noSweep(t *testing.T) {
	t.Helper()
	old := deleteOnStopPoll
	deleteOnStopPoll = time.Hour
	t.Cleanup(func() { deleteOnStopPoll = old })
}

// denContainer returns the container of den id, or nil.
func denContainer(f *fakeBackend, id string) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conts {
		if c.Labels[backend.LabelDen] == id {
			return c
		}
	}
	return nil
}

// wantGone checks that den id, its container and its home volume are gone,
// and that Get tells why with reason in the message.
func wantGone(t *testing.T, r *Runner, f *fakeBackend, id, reason string) {
	t.Helper()
	_, err := r.Get(context.Background(), id)
	if Code(err) != model.ErrNotFound || !strings.Contains(err.Error(), "deleted when it stopped") || !strings.Contains(err.Error(), reason) {
		t.Fatalf("get of a deleted den: %v, want not found with %q", err, reason)
	}
	if c := denContainer(f, id); c != nil {
		t.Fatalf("container left: %+v", c.Container)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.volumes["knoll-"+id+"-home"]; ok {
		t.Fatal("the home volume is left")
	}
}

func TestDeleteOnStopStop(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r, "temp")
	keep, _ := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "keep"})
	waitState(t, r, keep.ID, model.StateRunning)
	if c := denContainer(f, b.ID); c == nil || !c.spec.NoRestart || c.restart {
		t.Fatal("the container of a den with delete_on_stop must have no restart policy")
	}
	if c := denContainer(f, keep.ID); c == nil || c.spec.NoRestart {
		t.Fatal("a normal den keeps its restart policy")
	}

	st, err := r.Stop(ctx, b.ID)
	if err != nil || !st.Deleted || st.State != model.StateStopped {
		t.Fatalf("stop: %+v %v", st, err)
	}
	wantGone(t, r, f, b.ID, "")
	if _, err := r.Get(ctx, keep.ID); err != nil {
		t.Fatalf("the other den: %v", err)
	}
	st, err = r.Stop(ctx, keep.ID)
	if err != nil || st.Deleted || st.State != model.StateStopped {
		t.Fatalf("stop of a normal den: %+v %v", st, err)
	}
	if _, err := r.Get(ctx, keep.ID); err != nil {
		t.Fatalf("a normal den stays when it stops: %v", err)
	}
}

func TestDeleteOnStopMainProcessExit(t *testing.T) {
	old := deleteOnStopPoll
	deleteOnStopPoll = 20 * time.Millisecond
	t.Cleanup(func() { deleteOnStopPoll = old })
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r, "temp")
	keep, _ := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "keep"})
	waitState(t, r, keep.ID, model.StateRunning)

	f.exit(b.ID)
	f.exit(keep.ID) // the engine starts it again: its restart policy
	// No call: the node notices by itself.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := r.store.Get(ctx, b.ID); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the den is still there after its main process ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	wantGone(t, r, f, b.ID, "its main process ended")
	if got, err := r.Get(ctx, keep.ID); err != nil || got.State != model.StateRunning {
		t.Fatalf("the normal den: %+v %v", got, err)
	}
}

// hookHandler calls fn for each log record.
type hookHandler struct{ fn func(slog.Record) }

func (h hookHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h hookHandler) Handle(_ context.Context, rec slog.Record) error {
	h.fn(rec)
	return nil
}
func (h hookHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h hookHandler) WithGroup(string) slog.Handler      { return h }

// A Get right after the sweep deleted the row of a den tells why: there
// is no moment in which the den is gone without its reason.
func TestDeleteOnStopReasonWhenRowGone(t *testing.T) {
	old := deleteOnStopPoll
	deleteOnStopPoll = time.Hour // the test sweeps itself
	t.Cleanup(func() { deleteOnStopPoll = old })
	var r *Runner
	var id string
	var getErr error
	checked := false
	oldLog := slog.Default()
	// remove logs "deleted den" right after it deleted the row.
	slog.SetDefault(slog.New(hookHandler{fn: func(rec slog.Record) {
		if rec.Message != "deleted den" || id == "" {
			return
		}
		_, getErr = r.Get(context.Background(), id)
		checked = true
	}}))
	t.Cleanup(func() { slog.SetDefault(oldLog) })
	f := seedImages(newFake())
	r = newTestRunner(t, tempHome(t), f, Config{})
	b := createEphemeral(t, r, "temp")
	id = b.ID
	f.exit(b.ID)
	r.sweepDeleteOnStop(context.Background())
	if !checked {
		t.Fatal("the sweep did not delete the den")
	}
	if Code(getErr) != model.ErrNotFound || !strings.Contains(getErr.Error(), "its main process ended") {
		t.Fatalf("get right after the row was deleted: %v, want not found with the reason", getErr)
	}
	wantGone(t, r, f, b.ID, "its main process ended")
}

func TestDeleteOnStopRestartKeeps(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r, "temp")
	got, err := r.Restart(ctx, b.ID)
	if err != nil || got.State != model.StateRunning || got.Deleted || !got.DeleteOnStop {
		t.Fatalf("restart: %+v %v", got, err)
	}
	if got, err = r.Get(ctx, b.ID); err != nil || got.State != model.StateRunning {
		t.Fatalf("after restart: %+v %v", got, err)
	}
	if c := denContainer(f, b.ID); c == nil || !c.Running {
		t.Fatal("the container must run after a restart")
	}
	// A list during the next sweep keeps it.
	r.sweepDeleteOnStop(ctx)
	if _, err := r.Get(ctx, b.ID); err != nil {
		t.Fatalf("a sweep after the restart deleted it: %v", err)
	}
}

func TestDeleteOnStopReconcileAfterCrash(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r1 := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r1, "temp")
	keep, _ := r1.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "keep"})
	waitState(t, r1, keep.ID, model.StateRunning)
	r1.Close()

	// While Knoll is down the computer loses power: every container stops,
	// and the engine starts again only the ones with a restart policy.
	f.mu.Lock()
	for _, c := range f.conts {
		c.Running = c.restart
	}
	f.mu.Unlock()

	r2 := newTestRunner(t, home, f, Config{})
	list, err := r2.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != keep.ID {
		t.Fatalf("want only the normal den, got %+v", list)
	}
	wantGone(t, r2, f, b.ID, "its main process ended")
}

func TestDeleteOnStopToggle(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r, "temp")
	off, on := false, true

	got, changed, err := r.Update(ctx, b.ID, model.UpdateDenRequest{DeleteOnStop: &off})
	if err != nil || !changed || got.DeleteOnStop {
		t.Fatalf("turn off: %+v %v %v", got, changed, err)
	}
	if c := denContainer(f, b.ID); !c.restart {
		t.Fatal("a kept den gets its restart policy back")
	}
	st, err := r.Stop(ctx, b.ID)
	if err != nil || st.Deleted || st.State != model.StateStopped {
		t.Fatalf("stop of a kept den: %+v %v", st, err)
	}
	if _, err := r.Get(ctx, b.ID); err != nil {
		t.Fatalf("a kept den stays when it stops: %v", err)
	}
	if _, _, err := r.Update(ctx, b.ID, model.UpdateDenRequest{DeleteOnStop: &on}); Code(err) != model.ErrConflict {
		t.Fatalf("turn on while stopped: %v, want conflict", err)
	}
	if got, _ := r.Get(ctx, b.ID); got.DeleteOnStop {
		t.Fatal("a refused turn-on changed the setting")
	}
	if _, err := r.Start(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if got, changed, err = r.Update(ctx, b.ID, model.UpdateDenRequest{DeleteOnStop: &on}); err != nil || !changed || !got.DeleteOnStop {
		t.Fatalf("turn on while it runs: %+v %v %v", got, changed, err)
	}
	if c := denContainer(f, b.ID); c.restart {
		t.Fatal("turning on removes the restart policy")
	}
	if _, changed, _ = r.Update(ctx, b.ID, model.UpdateDenRequest{DeleteOnStop: &on}); changed {
		t.Fatal("the same value is no change")
	}
}

func TestDeleteOnStopFailedCreate(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Image: "example/missing:1", DeleteOnStop: true})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := r.Get(ctx, b.ID)
		if Code(err) == model.ErrNotFound {
			// The client that waits for the den learns why.
			if !strings.Contains(err.Error(), "its creation failed") || !strings.Contains(err.Error(), "pull access denied") {
				t.Fatalf("message %q", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a den with delete_on_stop whose creation failed is still there")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartOfStoppedEphemeralDeletes(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := createEphemeral(t, r, "temp")
	// Knoll stopped between the stop of the container and the delete.
	c := denContainer(f, b.ID)
	f.mu.Lock()
	c.Running = false
	f.mu.Unlock()
	if err := r.store.SetState(ctx, b.ID, model.StateStopped, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(ctx, b.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("start of a stopped den with delete_on_stop: %v, want not found", err)
	}
	wantGone(t, r, f, b.ID, "it stopped")
}

// A container adopted after knoll.db was lost keeps delete_on_stop as its
// restart policy tells: also after the setting was turned off, which a
// label cannot follow.
func TestDeleteOnStopSurvivesAdoption(t *testing.T) {
	home := tempHome(t)
	f := seedImages(newFake())
	r1 := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	temp := createEphemeral(t, r1, "temp")
	kept := createEphemeral(t, r1, "kept")
	off := false
	if _, _, err := r1.Update(ctx, kept.ID, model.UpdateDenRequest{DeleteOnStop: &off}); err != nil {
		t.Fatal(err)
	}
	normal, _ := r1.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "normal"})
	waitState(t, r1, normal.ID, model.StateRunning)
	if c := denContainer(f, temp.ID); c.Labels[backend.LabelDeleteOnStop] != "true" {
		t.Fatalf("labels %v", c.Labels)
	}
	r1.Close()
	for _, name := range []string{"knoll.db", "knoll.db-wal", "knoll.db-shm"} {
		_ = os.Remove(filepath.Join(home, name))
	}

	r2 := newTestRunner(t, home, f, Config{})
	list, err := r2.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, b := range list {
		got[b.Name] = b.DeleteOnStop
	}
	if len(list) != 3 || !got["temp"] || got["kept"] || got["normal"] {
		t.Fatalf("adopted delete_on_stop: %v", got)
	}
	if _, err := r2.Stop(ctx, temp.ID); err != nil {
		t.Fatal(err)
	}
	wantGone(t, r2, f, temp.ID, "")
}
