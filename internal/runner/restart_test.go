package runner

import (
	"context"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A runsc den of the built-in engine that started before the runsc
// arguments changed needs a restart; after the restart it does not.
func TestRestartNeededAfterRunscArgsChange(t *testing.T) {
	builtinBE := seedImages(newFake())
	eng := &fakeEngine{status: model.EngineRunning}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, builtinBE, eng), Config{})
	ctx := context.Background()

	gv, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "gv", Engine: model.EngineBuiltin, Isolation: model.RuntimeRunsc})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "rc", Engine: model.EngineBuiltin, Isolation: model.RuntimeRunc})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, gv.ID, model.StateRunning)
	waitState(t, r, rc.ID, model.StateRunning)

	if got, _ := r.Get(ctx, gv.ID); got.RestartNeeded != "" {
		t.Fatalf("unknown change time: no flag, got %q", got.RestartNeeded)
	}
	eng.setArgsSince(time.Now().Add(time.Second))
	if got, _ := r.Get(ctx, gv.ID); got.RestartNeeded != msgRestartRunsc {
		t.Fatalf("runsc den started before the change: got %q", got.RestartNeeded)
	}
	if got, _ := r.Get(ctx, rc.ID); got.RestartNeeded != "" {
		t.Fatalf("a runc den never needs it: got %q", got.RestartNeeded)
	}

	stopped, err := r.Stop(ctx, gv.ID)
	if err != nil || stopped.RestartNeeded != "" {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	eng.setArgsSince(time.Now().Add(-time.Second))
	if _, err := r.Start(ctx, gv.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Get(ctx, gv.ID); got.State != model.StateRunning || got.RestartNeeded != "" {
		t.Fatalf("after the restart: %+v", got)
	}
}
