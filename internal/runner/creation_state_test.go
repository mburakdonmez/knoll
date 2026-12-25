package runner

import (
	"context"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
)

// holdCreation makes the next creation stop after it saved the state of its den, until release or a cancel. Call it
// before the runner starts.
func holdCreation(t *testing.T) (saved chan struct{}, release func()) {
	t.Helper()
	saved, block := make(chan struct{}), make(chan struct{})
	old := creationSaved
	t.Cleanup(func() { creationSaved = old }) // after the runner closed
	creationSaved = func(ctx context.Context, _ string) {
		close(saved)
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	return saved, sync.OnceFunc(func() { close(block) })
}

// A creation saves the state of its den, and ends after some log lines. From the save on, the den shows what the
// engine says.
func TestEndOfACreationDoesNotHideTheState(t *testing.T) {
	noSweep(t)
	ctx := context.Background()
	for _, removed := range []bool{true, false} {
		for _, temporary := range []bool{false, true} {
			name, state, msg, reason := "ended", model.StateStopped, "", "its main process ended (exit code 3)"
			if removed {
				name, state, msg, reason = "removed", model.StateError, msgContainerGone, msgContainerGone
			}
			if temporary {
				name += ", temporary"
			}
			t.Run(name, func(t *testing.T) {
				saved, release := holdCreation(t)
				f := seedImages(newFake())
				r := newTestRunner(t, tempHome(t), f, Config{})
				b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary})
				if err != nil {
					t.Fatal(err)
				}
				<-saved
				c := denContainer(f, b.ID)
				if removed {
					if err := f.Remove(ctx, c.ID); err != nil {
						t.Fatal(err)
					}
				} else {
					f.set(func() { c.Running, c.ExitCode = false, 3 })
				}
				if temporary {
					wantGone(t, r, f, b.ID, reason)
				} else if got := getDen(t, r, b.ID); got.State != state || got.Error != msg {
					t.Fatalf("the den shows %s %q, want %s %q", got.State, got.Error, state, msg)
				}
				release()
				waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
				if temporary {
					if !isGone(r, b.ID) {
						t.Fatal("the end of the creation wrote the record again")
					}
				} else if got := stored(t, r, b.ID); got.State != state || got.Error != msg {
					t.Fatalf("the end of the creation saved %s %q, want %s %q", got.State, got.Error, state, msg)
				}
			})
		}
	}
}

// Another engine comes into use at the end of a creation. The den is elsewhere like each other den.
func TestEndOfACreationElsewhere(t *testing.T) {
	ctx := context.Background()
	for _, forget := range []bool{false, true} {
		name := "delete"
		if forget {
			name = "forget"
		}
		t.Run(name, func(t *testing.T) {
			saved, release := holdCreation(t)
			defer release()
			own, other := seedImages(newFake()), secondEngine()
			r := newEngineTestRunner(t, tempHome(t), twoEngines(other, own), Config{})
			b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
			if err != nil {
				t.Fatal(err)
			}
			<-saved
			before := stored(t, r, b.ID)
			if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
				t.Fatal(err)
			}
			wantElsewhere(t, r, before)
			_, err = r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"})
			wantDetail(t, "exec", err, model.DetailEngineOther)
			if forget {
				if err := r.Forget(ctx, b.ID); err != nil {
					t.Fatalf("forget: %v", err)
				}
				return
			}
			// The creation ended before the delete canceled it: the den keeps its state.
			wantDetail(t, "delete", r.Delete(ctx, b.ID), model.DetailEngineOther)
			sameRecord(t, r, before)
		})
	}
}

// A failed creation of a temporary den deletes the den itself. A sweep and a list at the same time leave it alone.
func TestFailedCreationDeletesItsTemporaryDenOnce(t *testing.T) {
	noSweep(t)
	ctx := context.Background()
	saved, release := holdCreation(t)
	defer release()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "temp", Image: "example/missing:1", DeleteOnStop: true})
	if err != nil {
		t.Fatal(err)
	}
	<-saved
	r.sweepDeleteOnStop(ctx)
	if got := getDen(t, r, b.ID); got.State != model.StateError {
		t.Fatalf("the den shows %s %q", got.State, got.Error)
	}
	release()
	waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
	wantGone(t, r, f, b.ID, "its creation failed: ")
	r.act.Flush()
	page, err := r.act.Query(ctx, b.ID, activity.Query{Groups: []string{model.ActivityGroupLifecycle}})
	if err != nil {
		t.Fatal(err)
	}
	deletes := 0
	for _, e := range page.Events {
		if e.Action == "den.delete" {
			deletes++
		}
	}
	if deletes != 1 {
		t.Fatalf("%d delete entries: %+v", deletes, page.Events)
	}
}
