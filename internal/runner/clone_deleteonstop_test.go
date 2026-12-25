package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

func hasWarning(p model.ClonePlan, code string) bool {
	return slices.ContainsFunc(p.Warnings, func(x model.CloneProblem) bool { return x.Code == code })
}

func TestCloneOfTemporarySourceIsLive(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := createEphemeral(t, r, "temp")
	srcRec, _ := r.store.Get(ctx, src.ID)
	before := startedAt(f, srcRec.ContainerID)

	cs, err := r.CloneSource(ctx, src.ID)
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.planClone(ctx, cs, model.CloneRequest{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if p.stopCopy || p.plan.DowntimeSec != 0 || slices.Contains(p.plan.Steps, "stop") || !hasWarning(p.plan, model.CloneWarnTemporary) {
		t.Fatalf("the plan of a temporary source must copy it while it runs: %+v", p.plan)
	}

	res, j := runClone(t, r, src.ID, model.CloneRequest{})
	if j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	after, err := r.store.Get(ctx, src.ID)
	if err != nil || after.State != model.StateRunning || !after.DeleteOnStop || !startedAt(f, srcRec.ContainerID).Equal(before) {
		t.Fatalf("the temporary source must keep running, never stopped: %+v %v", after, err)
	}
	f.mu.Lock()
	commits := slices.Clone(f.commits)
	f.mu.Unlock()
	if len(commits) != 1 || !commits[0].Pause || !slices.Contains(commits[0].Changes, "LABEL "+backend.LabelDeleteOnStop+"=") {
		t.Fatalf("a temporary source is committed with a pause, as a live copy, and without its delete_on_stop label: %+v", commits)
	}
	clone, err := r.store.Get(ctx, res.Clone.ID)
	if err != nil || clone.State != model.StateRunning || clone.DeleteOnStop {
		t.Fatalf("the clone does not inherit delete_on_stop: %+v %v", clone, err)
	}
	if c := denContainer(f, clone.ID); c == nil || c.spec.NoRestart || c.Labels[backend.LabelDeleteOnStop] != "" {
		t.Fatal("the container of a clone without delete_on_stop keeps its restart policy")
	}
	if st, err := r.Stop(ctx, clone.ID); err != nil || st.Deleted {
		t.Fatalf("stop of the clone: %+v %v", st, err)
	}
	if _, err := r.Get(ctx, clone.ID); err != nil {
		t.Fatalf("the clone stays when it stops: %v", err)
	}
}

// The message proposes a command, and "-rf" is a valid den name.
func TestTemporarySourceWithSecretFilesProposesAPlainValue(t *testing.T) {
	src := model.CloneSource{Den: model.Den{ID: "aaaaaaaaaaaa", Name: "-rf", Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: true}, SecretFiles: 1}
	p, err := sourcePlan(src, model.CloneRequest{})
	if err != nil || len(p.plan.Blockers) != 1 || !strings.Contains(p.plan.Blockers[0].Message, "knoll den set aaaaaaaaaaaa --rm=false") {
		t.Fatalf("plan %+v, %v", p.plan, err)
	}
}

func TestCloneDeleteOnStopRequest(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	res, j := runClone(t, r, src.ID, model.CloneRequest{Live: true, DeleteOnStop: true})
	if j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	if !res.Clone.DeleteOnStop {
		t.Fatalf("the answer shows the clone with delete_on_stop: %+v", res.Clone)
	}
	clone, err := r.Get(ctx, res.Clone.ID)
	if err != nil || clone.State != model.StateRunning || !clone.DeleteOnStop {
		t.Fatalf("clone: %+v %v", clone, err)
	}
	if c := denContainer(f, clone.ID); c == nil || !c.spec.NoRestart || c.restart || c.Labels[backend.LabelDeleteOnStop] != "true" {
		t.Fatal("the container of a clone with delete_on_stop has no restart policy and the label")
	}
	if b, _ := r.Get(ctx, src.ID); b.DeleteOnStop {
		t.Fatal("the source got delete_on_stop")
	}
	st, err := r.Stop(ctx, clone.ID)
	if err != nil || !st.Deleted {
		t.Fatalf("stop of a clone with delete_on_stop: %+v %v", st, err)
	}
	wantGone(t, r, f, clone.ID, "")
	if b, err := r.Get(ctx, src.ID); err != nil || b.State != model.StateRunning {
		t.Fatalf("the source: %+v %v", b, err)
	}
}

func TestCloneCopyBlocksStopOfTemporarySource(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := createEphemeral(t, r, "temp")
	normal := cloneSourceDen(t, r, f, "dev")
	block := make(chan struct{})
	f.mu.Lock()
	f.commitBlock = block
	f.mu.Unlock()
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := r.Clone(ctx, normal.ID, model.CloneRequest{Live: true})
	if err != nil {
		t.Fatal(err)
	}
	waitCopying := func(id string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if b, _ := r.Get(ctx, id); b.Clone != nil && b.Clone.Role == model.CloneRoleSource {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the source never shows as being copied")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitCopying(src.ID)
	waitCopying(normal.ID)
	busy := func(name string, err error) {
		t.Helper()
		if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "being copied for a clone") {
			t.Errorf("%s during the copy: %v", name, err)
		}
	}
	_, err = r.Stop(ctx, src.ID)
	busy("stop of a temporary source", err)
	_, err = r.Restart(ctx, src.ID)
	busy("restart", err)
	on := true
	_, _, err = r.Update(ctx, normal.ID, model.UpdateDenRequest{DeleteOnStop: &on})
	busy("turn on delete_on_stop", err)
	if b, err := r.Get(ctx, src.ID); err != nil || b.State != model.StateRunning {
		t.Fatalf("the temporary source during the copy: %+v %v", b, err)
	}
	close(block)
	for _, id := range []string{res.Job.ID, res2.Job.ID} {
		if j := waitJob(t, r, id); j.State != model.JobDone {
			t.Fatalf("job %+v", j)
		}
	}
	if b, _ := r.Get(ctx, normal.ID); b.DeleteOnStop {
		t.Fatal("the refused update changed the source")
	}
	if st, err := r.Stop(ctx, src.ID); err != nil || !st.Deleted {
		t.Fatalf("stop after the copy deletes the temporary source: %+v %v", st, err)
	}
}

func TestCloneJobRefusesStopCopyOfTemporarySource(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	before := startedAt(f, src.ContainerID)
	// The plan makes a stop copy; the source turns temporary before the job takes its lock.
	unlock := r.lock(src.ID)
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{})
	if err != nil {
		unlock()
		t.Fatal(err)
	}
	rec, _ := r.store.Get(ctx, src.ID)
	rec.DeleteOnStop = true
	if err := r.store.Update(ctx, rec); err != nil {
		unlock()
		t.Fatal(err)
	}
	unlock()
	j := waitJob(t, r, res.Job.ID)
	if j.State != model.JobFailed || !strings.Contains(j.Error, "Delete when stopped") {
		t.Fatalf("job %+v", j)
	}
	after, err := r.store.Get(ctx, src.ID)
	if err != nil || after.State != model.StateRunning || !startedAt(f, src.ContainerID).Equal(before) {
		t.Fatalf("the source must not stop: %+v %v", after, err)
	}
	if _, err := r.store.Get(ctx, res.Clone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the failed clone is removed: %v", err)
	}
}

func TestDeleteOnStopSweepSkipsUnfinishedClone(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	// A clone with delete_on_stop whose container exists but does not run yet.
	partial := store.Record{Den: model.Den{ID: "cccccccccccc", Name: "dev-copy", Kind: model.KindShell, Engine: model.EngineDocker,
		Isolation: model.RuntimeRunc, Image: src.Image, State: model.StateStopped, CreatedAt: time.Now(), DeleteOnStop: true}, Managed: true}
	d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, Mode: "live", RootFS: model.RootFSKeep, HomeVolume: true}
	r.mu.Lock()
	r.cloneRuns[partial.ID] = &cloneRun{id: partial.ID, source: src.ID} // the recovery leaves an active clone alone
	r.mu.Unlock()
	if err := r.store.InsertClone(ctx, partial, nil, store.Clone{ID: partial.ID, SourceID: src.ID, Direction: store.CloneLocal, Phase: phaseVerified, Data: mustJSON(t, d)}); err != nil {
		t.Fatal(err)
	}
	if err := r.createCloneContainer(ctx, f, &partial, true); err != nil {
		t.Fatal(err)
	}
	r.sweepDeleteOnStop(ctx)
	if _, err := r.List(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Get(ctx, partial.ID); err != nil {
		t.Fatalf("the sweep deleted the target of an unfinished clone: %v", err)
	}
	// Without the journal row the same den is a stopped temporary den.
	r.mu.Lock()
	delete(r.cloneRuns, partial.ID)
	r.mu.Unlock()
	if err := r.store.DeleteClone(ctx, partial.ID); err != nil {
		t.Fatal(err)
	}
	r.sweepDeleteOnStop(ctx)
	if _, err := r.store.Get(ctx, partial.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a stopped temporary den outside a clone is deleted: %v", err)
	}
}

func TestCloneBetweenNodesTemporary(t *testing.T) {
	a, b, fa, fb, _ := cloneNodes(t)
	ctx := WithLink(context.Background(), "l1")
	src := createEphemeral(t, a, "temp")
	srcRec, _ := a.store.Get(ctx, src.ID)
	srcRec.LinkID = "l1"
	_ = a.store.Update(ctx, srcRec)
	before := startedAt(fa, srcRec.ContainerID)

	for i, want := range []bool{false, true} {
		cid := []string{"eeeeeeeeeeee", "ffffffffffff"}[i]
		res, err := a.Clone(WithCloneGrant(ctx, cid), src.ID, model.CloneRequest{Node: "node-b", Name: "copy-" + cid[:1], DeleteOnStop: want})
		if err != nil {
			t.Fatal(err)
		}
		if j := waitJob(t, a, res.Job.ID); j.State != model.JobDone {
			t.Fatalf("job %+v", j)
		}
		clone, err := b.store.Get(ctx, cid)
		if err != nil || clone.State != model.StateRunning || clone.DeleteOnStop != want {
			t.Fatalf("clone on node b with delete_on_stop %v: %+v %v", want, clone, err)
		}
		if c := denContainer(fb, cid); c == nil || c.spec.NoRestart != want {
			t.Fatalf("the restart policy of the clone container follows delete_on_stop %v", want)
		}
	}
	after, err := a.store.Get(ctx, src.ID)
	if err != nil || after.State != model.StateRunning || !startedAt(fa, srcRec.ContainerID).Equal(before) {
		t.Fatalf("the temporary source runs on, never stopped: %+v %v", after, err)
	}
	journalEmpty(t, a)
	journalEmpty(t, b)
}
