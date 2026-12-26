package runner

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// waitingBackend is the fake engine. When it is armed, its next RemoveVolumes or ListImages answers when the context
// ends, or after free.
type waitingBackend struct {
	*fakeBackend
	armed    atomic.Bool
	in, free chan struct{}
}

func newWaitingBackend() *waitingBackend {
	return &waitingBackend{fakeBackend: cloneFake(), in: make(chan struct{}), free: make(chan struct{})}
}

func (b *waitingBackend) wait(ctx context.Context) {
	if b.armed.CompareAndSwap(true, false) {
		close(b.in)
		select {
		case <-ctx.Done():
		case <-b.free:
		}
	}
}

func (b *waitingBackend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	b.wait(ctx)
	return b.fakeBackend.RemoveVolumes(ctx, labels)
}

func (b *waitingBackend) ListImages(ctx context.Context, repository string) ([]backend.Image, error) {
	b.wait(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.fakeBackend.ListImages(ctx, repository)
}

// recovers starts a recovery that waits in the engine, for a clone of src that did not finish. It returns the clone id.
func (b *waitingBackend) recovers(t *testing.T, r *Runner, src string) string {
	t.Helper()
	id := newID()
	d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker}
	if err := r.store.PutClone(context.Background(), store.Clone{ID: id, SourceID: src, Direction: store.CloneLocal, Phase: phaseStarted, Data: mustJSON(t, d)}); err != nil {
		t.Fatal(err)
	}
	b.armed.Store(true)
	r.recoverClonesSoon()
	within(t, "the call of the recovery", b.in)
	return id
}

// ends waits for the end of f. When f does not end, it lets the engine answer and fails the test.
func (b *waitingBackend) ends(t *testing.T, what string, f func()) {
	t.Helper()
	end := make(chan struct{})
	go func() { f(); close(end) }()
	select {
	case <-end:
	case <-time.After(10 * time.Second):
		close(b.free)
		within(t, "the end of "+what, end)
		t.Fatal(what + " waits for the engine")
	}
}

// A closed queue cancels a new clone in the call, and its cleanup waits for a recovery. Close ends the recovery, then
// waits for the cleanup: no partial clone stays.
func TestCloseCleansACloneAfterARecovery(t *testing.T) {
	ctx := context.Background()
	b, q, home := newWaitingBackend(), jobs.New("node"), tempHome(t)
	// No Close at the end of the test: a call that keeps the lock stops it too.
	r, err := newRunner(ctx, Config{Home: home, MetricsOff: true, Jobs: q}, twoEngines(nil, b))
	if err != nil {
		t.Fatal(err)
	}
	src := cloneSourceDen(t, r, b.fakeBackend, "dev")
	b.recovers(t, r, src.ID)
	q.Close()
	cloned := make(chan model.CloneResponse, 1)
	go func() {
		res, err := r.Clone(ctx, src.ID, model.CloneRequest{Live: true})
		if err != nil {
			t.Error(err)
		}
		cloned <- res
	}()
	for deadline := time.Now().Add(10 * time.Second); len(q.List()) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no clone job")
		}
	}
	b.ends(t, "Close", func() { r.Close() })
	res := within(t, "the answer of the clone", cloned)
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Get(ctx, res.Clone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the partial clone stays: %v", err)
	}
}

// The cleanup of a job that a closed queue cancels in the call does not stop other calls. Close ends the work of the
// runner first, then waits for the cleanup.
func TestCloseWaitsForACleanup(t *testing.T) {
	q := jobs.New("node")
	r := newTestRunner(t, tempHome(t), seedImages(newFake()), Config{Jobs: q})
	q.Close()
	cleans := make(chan struct{})
	var cleaned atomic.Int32
	first := make(chan error, 1)
	go func() {
		_, err := r.enqueue(jobs.Spec{Kind: model.JobRecording, OnCancel: func() {
			close(cleans)
			<-r.ctx.Done()
			time.Sleep(20 * time.Millisecond) // a Close that does not wait ends first
			cleaned.Add(1)
		}})
		first <- err
	}()
	within(t, "the cleanup", cleans)
	b := &waitingBackend{free: make(chan struct{})}
	go func() { // only for a test that fails: the cleanup ends
		<-b.free
		r.cancel()
	}()
	b.ends(t, "another call", func() {
		if _, err := r.enqueue(jobs.Spec{Kind: model.JobRecording}); err != nil {
			t.Error(err)
		}
	})
	b.ends(t, "Close", func() { r.Close() })
	if n := cleaned.Load(); n != 1 {
		t.Fatalf("%d cleanups at the end of Close", n)
	}
	if err := within(t, "the answer of the first call", first); err != nil {
		t.Fatal(err)
	}
	close(b.free)
}

// The cleanup of a clone waits for another recovery only as long as its context.
func TestRecoverCloneEndsWithItsContext(t *testing.T) {
	b := newWaitingBackend()
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, b), Config{})
	id := b.recovers(t, r, cloneSourceDen(t, r, b.fakeBackend, "dev").ID)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	b.ends(t, "the cleanup", func() {
		if err := r.recoverCloneID(ctx, id); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err %v", err)
		}
	})
	close(b.free)
	if err := r.recoverCloneID(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if rows, err := r.store.Clones(context.Background()); err != nil || len(rows) != 0 {
		t.Fatalf("journal %+v %v", rows, err)
	}
}

// Close ends the check for an auto image update while the engine does not answer.
func TestCloseEndsAnImageCheck(t *testing.T) {
	home := tempHome(t)
	if err := configfile.Set(home, configImageUpdateMode, imageUpdateAuto); err != nil {
		t.Fatal(err)
	}
	b := newWaitingBackend()
	b.armed.Store(true)
	r := newEngineTestRunner(t, home, twoEngines(nil, b), Config{Version: testRelease})
	within(t, "the image check", b.in)
	b.ends(t, "Close", func() { r.Close() })
	if got := recorded(t, r); len(got) != 0 {
		t.Fatalf("a check that did not end is recorded: %v", got)
	}
}

// The cancel of a download also cancels the load that waits for it. Close writes no warning about this load.
func TestCloseCancelsALoadWithItsDownload(t *testing.T) {
	var warned atomic.Bool
	oldLog := slog.Default()
	slog.SetDefault(slog.New(hookHandler{fn: func(rec slog.Record) {
		if rec.Message == "cancel job at close" {
			warned.Store(true)
		}
	}}))
	t.Cleanup(func() { slog.SetDefault(oldLog) })
	q := jobs.New("node")
	t.Cleanup(q.Close)
	r := newTestRunner(t, tempHome(t), seedImages(newFake()), Config{Jobs: q})
	started := make(chan struct{})
	download, err := r.enqueue(jobs.Spec{Kind: model.JobImageDownload, Title: "Download",
		Run: func(ctx context.Context, _ func(*model.Progress)) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}})
	if err != nil {
		t.Fatal(err)
	}
	load, err := r.enqueue(jobs.Spec{Kind: model.JobImageLoad, Title: "Load", After: []string{download.ID},
		Run: func(context.Context, func(*model.Progress)) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	r.Close()
	for _, id := range []string{download.ID, load.ID} {
		if j, _ := q.Get(id); j.State != model.JobCanceled {
			t.Fatalf("job after Close %+v", j)
		}
	}
	if warned.Load() {
		t.Fatal("Close wrote a warning about a job that ended with its download")
	}
}
