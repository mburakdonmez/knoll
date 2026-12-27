package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// stageBackend is the fake engine. The hooks run at the start of their calls. Set them before the calls.
type stageBackend struct {
	*fakeBackend
	create, copyTo, start, remove, pull func(ctx context.Context) error
	frozenStage                         atomic.Bool // the home of a clone gives no byte until its context ends
	frozenOpen                          atomic.Bool // the read of this home does not even start
}

type ctxReader struct{ ctx context.Context }

func (r ctxReader) Read([]byte) (int, error) { <-r.ctx.Done(); return 0, r.ctx.Err() }

func (b *stageBackend) CopyFrom(ctx context.Context, id, path string) (io.ReadCloser, error) {
	if b.frozenOpen.Load() && strings.HasPrefix(path, cloneStageDir) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if b.frozenStage.Load() && strings.HasPrefix(path, cloneStageDir) {
		return io.NopCloser(ctxReader{ctx}), nil
	}
	return b.fakeBackend.CopyFrom(ctx, id, path)
}

func stage(ctx context.Context, hook func(context.Context) error) error {
	if hook == nil {
		return nil
	}
	return hook(ctx)
}

func (b *stageBackend) Create(ctx context.Context, s backend.Spec) (string, error) {
	if err := stage(ctx, b.create); err != nil {
		return "", err
	}
	return b.fakeBackend.Create(ctx, s)
}

func (b *stageBackend) CopyTo(ctx context.Context, id, dir string, r io.Reader) error {
	if err := stage(ctx, b.copyTo); err != nil {
		return err
	}
	return b.fakeBackend.CopyTo(ctx, id, dir, r)
}

func (b *stageBackend) Start(ctx context.Context, id string) error {
	if err := stage(ctx, b.start); err != nil {
		return err
	}
	return b.fakeBackend.Start(ctx, id)
}

func (b *stageBackend) PullImage(ctx context.Context, ref string, progress func(backend.ImageProgress)) error {
	if err := stage(ctx, b.pull); err != nil {
		return err
	}
	return b.fakeBackend.PullImage(ctx, ref, progress)
}

func (b *stageBackend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	if err := stage(ctx, b.remove); err != nil {
		return err
	}
	return b.fakeBackend.RemoveVolumes(ctx, labels)
}

// cloneTarget is a node that receives clones through relay (link l1).
type cloneTarget struct {
	*Runner
	f     *stageBackend
	q     *jobs.Queue
	home  string
	relay *relayStub
}

func newCloneTarget(t *testing.T, cfg Config) *cloneTarget {
	t.Helper()
	c := &cloneTarget{f: &stageBackend{fakeBackend: cloneFake()}, q: jobs.New("node-b"), home: tempHome(t)}
	t.Cleanup(c.q.Close)
	cfg.Jobs = c.q
	c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), cfg)
	c.relay = &relayStub{b: c.Runner, link: "l1", sent: map[string]int64{}}
	return c
}

// closeQueue is the first part of a stop of knoll serve. Close is the second one.
func (c *cloneTarget) closeQueue() {
	c.CloseSoon()
	c.q.Close()
}

// homeClone is the manifest of a clone that has only a home.
func homeClone(cid string) model.CloneManifest {
	return model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true, Managed: true,
		Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: images.Tag(string(model.KindShell)),
			Labels: map[string]string{labelCloneFromName: "dev", labelCloneAutoName: "1"}}}
}

func (c *cloneTarget) prepare(t *testing.T, cid string) {
	t.Helper()
	if _, err := c.relay.Prepare(context.Background(), "l1", cid, homeClone(cid)); err != nil {
		t.Fatal(err)
	}
}

func (c *cloneTarget) sendHome(t *testing.T, cid string) model.CloneFinish {
	t.Helper()
	s, err := c.relay.Send(context.Background(), "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
	if err != nil {
		t.Fatal(err)
	}
	return model.CloneFinish{Sections: []model.CloneSection{s}}
}

// stalledHome starts the home section of clone cid. Its bytes stop in the middle. The channel gives its error.
func (c *cloneTarget) stalledHome(t *testing.T, cid string) <-chan error {
	t.Helper()
	raw, err := io.ReadAll(zstdOf(t, homeTar(t)))
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	sent := make(chan error, 1)
	go func() {
		_, err := c.ReceiveCloneSection(c.relay.ctx(context.Background(), cid), cid, model.CloneSectionHome, pr)
		sent <- err
	}()
	if _, err := pw.Write(raw[:len(raw)/2]); err != nil { // the section reads it
		t.Fatal(err)
	}
	return sent
}

// jobOf is the job of incoming clone cid.
func jobOf(q *jobs.Queue, cid string) (model.Job, error) {
	js := q.List()
	i := slices.IndexFunc(js, func(j model.Job) bool { return j.Kind == model.JobDenClone && j.Target == cid })
	if i < 0 {
		return model.Job{}, fmt.Errorf("the target node has no job for clone %s: %+v", cid, js)
	}
	return js[i], nil
}

func (c *cloneTarget) job(t *testing.T, cid string) model.Job {
	t.Helper()
	j, err := jobOf(c.q, cid)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// blocks checks that an update waits for the clone.
func blocks(q *jobs.Queue) error {
	release, by, ok := q.Hold(false)
	if ok {
		release()
		return errors.New("an update does not wait for the clone")
	}
	if got := jobs.Waiting(by); got != "A den clone runs" {
		return fmt.Errorf("the reason is %q", got)
	}
	return nil
}

// nothing checks that nothing of clone cid stays.
func (c *cloneTarget) nothing(t *testing.T, cid string) {
	t.Helper()
	waitCloneGone(t, c.Runner, cid)
	c.f.mu.Lock()
	conts, vols := len(c.f.conts), len(c.f.volumes)
	c.f.mu.Unlock()
	if conts != 0 || vols != 0 || len(cloneImages(c.f.fakeBackend)) != 0 {
		t.Fatalf("left: %d containers, %d volumes, images %v", conts, vols, cloneImages(c.f.fakeBackend))
	}
	if ents, _ := os.ReadDir(filepath.Join(c.home, "clones")); len(ents) != 0 {
		t.Fatalf("left files: %v", ents)
	}
}

// sourceNode is a node that clones to c, with a running den.
func (c *cloneTarget) sourceNode(t *testing.T) (a *Runner, fa *fakeBackend, src string) {
	t.Helper()
	fa = cloneFake()
	a = newTestRunner(t, tempHome(t), fa, Config{Clones: c.relay})
	rec := cloneSourceDen(t, a, fa, "dev")
	rec.LinkID = "l1"
	if err := a.store.MoveLink(context.Background(), "", "l1", []string{rec.ID}); err != nil {
		t.Fatal(err)
	}
	return a, fa, rec.ID
}

// leftOnSource checks that the source den runs and that nothing of the clone stays on its node.
func (c *cloneTarget) leftOnSource(t *testing.T, a *Runner, fa *fakeBackend, src string) {
	t.Helper()
	waitState(t, a, src, model.StateRunning)
	journalEmpty(t, a)
	fa.mu.Lock()
	conts, vols := len(fa.conts), len(fa.volumes)
	fa.mu.Unlock()
	if conts != 1 || vols != 1 || len(cloneImages(fa)) != 0 {
		t.Fatalf("left on the source: %d containers, %d volumes, images %v", conts, vols, cloneImages(fa))
	}
}

func cloneTo(t *testing.T, a *Runner, src, cid string) model.Job {
	t.Helper()
	res, err := a.Clone(WithCloneGrant(WithLink(context.Background(), "l1"), cid), src, model.CloneRequest{Node: "node-b"})
	if err != nil {
		t.Fatal(err)
	}
	return waitJob(t, a, res.Job.ID)
}

// An update of the target node waits for a clone from its prepare to its end.
func TestCloneInBlocksAnUpdate(t *testing.T) {
	const cid = "aaaaaaaaaa01"
	t.Cleanup(func() { cloneRowStored = func(string) {} })
	c := newCloneTarget(t, Config{})
	a, _, src := c.sourceNode(t)
	var mu sync.Mutex
	seen := map[string]bool{}
	check := func(phase string) {
		err := blocks(c.q)
		mu.Lock()
		defer mu.Unlock()
		seen[phase] = true
		if err != nil {
			t.Errorf("%s: %v", phase, err)
		}
	}
	hook := func(phase string) func(context.Context) error {
		return func(context.Context) error { check(phase); return nil }
	}
	cloneRowStored = func(string) {
		if !isGone(c.Runner, cid) { // the source node stores a row too, before the prepare
			check("prepare")
		}
	}
	c.f.loadGate = func() func() { check("rootfs"); return func() {} }
	c.f.copyTo, c.f.start = hook("home"), hook("finish")
	c.relay.tamper = func(section string, raw []byte) []byte { check("before " + section); return raw }

	if j := cloneTo(t, a, src, cid); j.State != model.JobDone {
		t.Fatalf("clone %+v", j)
	}
	for _, phase := range []string{"prepare", "before rootfs", "rootfs", "before home", "home", "finish"} {
		if !seen[phase] {
			t.Errorf("no check in the phase %s: %v", phase, seen)
		}
	}
	j := waitJob(t, c.Runner, c.job(t, cid).ID)
	if j.State != model.JobDone || j.Title != "Clone dev to dev-copy from node "+a.NodeID() ||
		j.DenID != cid || j.Engine != model.EngineDocker || j.Progress == nil || j.Progress.Percent != 100 || len(j.Actions) != 0 {
		t.Fatalf("the job of the target %+v, progress %+v", j, j.Progress)
	}
	hold(t, c.q)()
}

// Each way to end an incoming clone ends its job with the true state, and an update can start.
func TestCloneInJobEnds(t *testing.T) {
	ctx := context.Background()
	old, oldEvery := cloneIdleTimeout, cloneReapEvery
	cloneIdleTimeout, cloneReapEvery = time.Minute, 10*time.Millisecond
	t.Cleanup(func() { cloneIdleTimeout, cloneReapEvery = old, oldEvery })
	const cid = "aaaaaaaaaa02"
	cancelJob := func(t *testing.T, c *cloneTarget) {
		if _, err := c.q.Cancel(ctx, c.job(t, cid).ID); err != nil {
			t.Fatal(err)
		}
	}
	canceled := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "canceled on the target node") {
			t.Fatalf("the source node gets the error %v", err)
		}
	}
	for name, tc := range map[string]struct {
		run         func(t *testing.T, c *cloneTarget)
		state, text string
	}{
		"finish": {func(t *testing.T, c *cloneTarget) {
			if _, err := c.relay.Finish(ctx, "l1", cid, c.sendHome(t, cid)); err != nil {
				t.Fatal(err)
			}
		}, model.JobDone, ""},
		"another checksum": {func(t *testing.T, c *cloneTarget) {
			f := c.sendHome(t, cid)
			f.Sections[0].SHA256 = strings.Repeat("0", 64)
			if _, err := c.relay.Finish(ctx, "l1", cid, f); ErrorDetail(err).Detail != model.DetailChecksum {
				t.Fatalf("finish: %v", err)
			}
		}, model.JobFailed, "section home differs"},
		"a damaged section": {func(t *testing.T, c *cloneTarget) {
			if _, err := c.relay.Send(ctx, "l1", cid, model.CloneSectionHome, strings.NewReader("no zstd")); err == nil {
				t.Fatal("no error")
			}
		}, model.JobFailed, "magic number"},
		"a start that fails": {func(t *testing.T, c *cloneTarget) {
			c.f.start = func(context.Context) error { return errors.New("no memory") }
			if _, err := c.relay.Finish(ctx, "l1", cid, c.sendHome(t, cid)); err == nil {
				t.Fatal("no error")
			}
		}, model.JobFailed, "no memory"},
		"abort": {func(t *testing.T, c *cloneTarget) {
			if err := c.relay.Abort(ctx, "l1", cid); err != nil {
				t.Fatal(err)
			}
		}, model.JobFailed, "the source node aborted the clone"},
		"idle": {func(t *testing.T, c *cloneTarget) {
			c.mu.Lock()
			c.clonesIn[cid].last = time.Now().Add(-2 * cloneIdleTimeout)
			c.mu.Unlock()
			waitCloneGone(t, c.Runner, cid)
		}, model.JobFailed, "no call and no byte"},
		"cancel between two calls": {func(t *testing.T, c *cloneTarget) {
			cancelJob(t, c)
			_, err := c.relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
			canceled(t, err)
		}, model.JobCanceled, ""},
		"cancel in a section": {func(t *testing.T, c *cloneTarget) {
			sent := c.stalledHome(t, cid)
			cancelJob(t, c)
			canceled(t, within(t, "the section", sent))
		}, model.JobCanceled, ""},
		"cancel in the finish": {func(t *testing.T, c *cloneTarget) {
			starts := make(chan struct{})
			c.f.start = func(ctx context.Context) error { close(starts); <-ctx.Done(); return ctx.Err() }
			f := c.sendHome(t, cid)
			finished := make(chan error, 1)
			go func() { _, err := c.relay.Finish(ctx, "l1", cid, f); finished <- err }()
			<-starts
			cancelJob(t, c)
			canceled(t, within(t, "the finish", finished))
		}, model.JobCanceled, ""},
		"delete of the clone": {func(t *testing.T, c *cloneTarget) {
			if err := c.Delete(WithLink(ctx, "l1"), cid); err != nil {
				t.Fatal(err)
			}
		}, model.JobCanceled, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCloneTarget(t, Config{})
			c.prepare(t, cid)
			tc.run(t, c)
			j := waitJob(t, c.Runner, c.job(t, cid).ID)
			if j.State != tc.state || !strings.Contains(j.Error, tc.text) || slices.Contains(j.Actions, model.JobActionRetry) {
				t.Fatalf("job %+v", j)
			}
			hold(t, c.q)()
			if tc.state != model.JobDone {
				c.nothing(t, cid)
			} else if rec, err := c.store.Get(ctx, cid); err != nil || rec.State != model.StateRunning {
				t.Fatalf("clone %+v %v", rec, err)
			}
		})
	}
}

// A prepare that fails leaves no job that an update waits for, and nothing else.
func TestPrepareCloneInRefused(t *testing.T) {
	ctx := context.Background()
	const cid = "aaaaaaaaaa03"
	t.Run("engine error", func(t *testing.T) {
		c := newCloneTarget(t, Config{})
		setDown(c.Runner, c.f.fakeBackend, true)
		if _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); err == nil {
			t.Fatal("no error")
		}
		hold(t, c.q)()
		c.nothing(t, cid)
	})
	t.Run("name", func(t *testing.T) {
		c := newCloneTarget(t, Config{})
		c.prepare(t, "aaaaaaaaaa04")
		m := homeClone(cid)
		delete(m.Den.Labels, labelCloneAutoName)
		if _, err := c.relay.Prepare(ctx, "l1", cid, m); ErrorDetail(err).Detail != model.CloneProblemNameTaken {
			t.Fatalf("prepare with a name that is taken: %v", err)
		}
		if err := c.relay.Abort(ctx, "l1", "aaaaaaaaaa04"); err != nil {
			t.Fatal(err)
		}
		waitJob(t, c.Runner, c.job(t, "aaaaaaaaaa04").ID)
		hold(t, c.q)()
		c.nothing(t, cid)
	})
	t.Run("link that goes", func(t *testing.T) { // the store refuses the record after the job started
		gate := &LinkGate{}
		gate.Close("l1")
		c := newCloneTarget(t, Config{LinkGate: gate})
		if _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); Code(err) != model.ErrConflict {
			t.Fatalf("prepare: %v", err)
		}
		if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed || j.Error != "this link is being removed" {
			t.Fatalf("job %+v", j)
		}
		hold(t, c.q)()
		c.nothing(t, cid)
	})
	t.Run("closed queue", func(t *testing.T) {
		c := newCloneTarget(t, Config{})
		c.q.Close()
		if _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); Code(err) != model.ErrUnavailable {
			t.Fatalf("prepare: %v", err)
		}
		c.nothing(t, cid)
	})
}

// A cancel can come before the prepare of the clone ends: the prepare fails, and nothing stays.
func TestCloneInCanceledDuringPrepare(t *testing.T) {
	const cid = "aaaaaaaaaa05"
	t.Cleanup(func() { cloneRowStored = func(string) {} })
	c := newCloneTarget(t, Config{})
	canceled := make(chan error, 1)
	cloneRowStored = func(string) {
		j, err := jobOf(c.q, cid)
		if err != nil {
			canceled <- err
			return
		}
		c.mu.Lock()
		in := c.clonesIn[cid]
		c.mu.Unlock()
		go func() { _, err := c.q.Cancel(context.Background(), j.ID); canceled <- err }()
		<-in.ctx.Done()
	}
	_, err := c.relay.Prepare(context.Background(), "l1", cid, homeClone(cid))
	if cerr := within(t, "the cancel", canceled); cerr != nil {
		t.Fatal(cerr)
	}
	if err == nil || !strings.Contains(err.Error(), "canceled on the target node") {
		t.Fatalf("prepare: %v", err)
	}
	if j := c.job(t, cid); j.State != model.JobCanceled {
		t.Fatalf("job %+v", j)
	}
	c.nothing(t, cid)
}

// The end of a clone waits for the call that runs. Without the wait, the engine makes the container after the end removed
// everything, and the container stays.
func TestCloneInEndWaitsForTheCall(t *testing.T) {
	const cid = "aaaaaaaaaa06"
	c := newCloneTarget(t, Config{})
	creates, free := make(chan struct{}), make(chan struct{})
	c.f.create = func(context.Context) error { close(creates); <-free; return nil } // the engine ends the call after a cancel
	c.prepare(t, cid)
	c.mu.Lock()
	in := c.clonesIn[cid]
	c.mu.Unlock()
	body := zstdOf(t, homeTar(t))
	sent, aborted := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := c.relay.Send(context.Background(), "l1", cid, model.CloneSectionHome, body)
		sent <- err
	}()
	<-creates
	go func() { aborted <- c.relay.Abort(context.Background(), "l1", cid) }()
	<-in.ctx.Done()
	select { // an end that does not wait has the time to end
	case err := <-aborted:
		aborted <- err
	case <-time.After(200 * time.Millisecond):
	}
	close(free)
	if err := within(t, "the section", sent); err == nil {
		t.Fatal("the section has no error")
	}
	if err := within(t, "the abort", aborted); err != nil {
		t.Fatal(err)
	}
	c.nothing(t, cid)
}

// While an update holds the queue, the target node refuses a clone and keeps nothing. The source den runs, and its job
// tells the reason. After the hold, the clone works.
func TestCloneToANodeDuringItsUpdate(t *testing.T) {
	c := newCloneTarget(t, Config{})
	a, fa, src := c.sourceNode(t)
	release := hold(t, c.q)
	const cid = "aaaaaaaaaa07"
	j := cloneTo(t, a, src, cid)
	if j.State != model.JobFailed || !strings.Contains(j.Error, "Knoll installs an update and restarts") {
		t.Fatalf("the job of the source %+v", j)
	}
	if js := c.q.List(); len(js) != 0 {
		t.Fatalf("jobs on the target %+v", js)
	}
	c.nothing(t, cid)
	c.leftOnSource(t, a, fa, src)
	release()
	if j := cloneTo(t, a, src, "aaaaaaaaaa08"); j.State != model.JobDone {
		t.Fatalf("the clone after the update %+v", j)
	}
}

// A cancel on the target node ends the job of the source node with the reason. The source den runs, and nothing stays.
func TestCloneCanceledOnItsTarget(t *testing.T) {
	const cid = "aaaaaaaaaa0c"
	c := newCloneTarget(t, Config{})
	a, fa, src := c.sourceNode(t)
	c.f.copyTo = func(ctx context.Context) error {
		j, err := jobOf(c.q, cid)
		if err != nil {
			return err
		}
		go c.q.Cancel(context.Background(), j.ID)
		<-ctx.Done()
		return ctx.Err()
	}
	if j := cloneTo(t, a, src, cid); j.State != model.JobFailed || j.Error != "send home: the clone was canceled on the target node" {
		t.Fatalf("the job of the source %+v", j)
	}
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobCanceled {
		t.Fatalf("the job of the target %+v", j)
	}
	c.nothing(t, cid)
	c.leftOnSource(t, a, fa, src)
}

// Of a hold and a prepare that come together, one is refused.
func TestCloneInRaceWithAHold(t *testing.T) {
	c := newCloneTarget(t, Config{})
	ctx := context.Background()
	both, holds, prepares := 0, 0, 0
	begin := time.Now()
	c.prepare(t, "bbbbbbbbffff")
	took := time.Since(begin)
	if err := c.relay.Abort(ctx, "l1", "bbbbbbbbffff"); err != nil {
		t.Fatal(err)
	}
	for i := range 90 {
		cid := fmt.Sprintf("bbbbbbbb%04x", i)
		start := make(chan struct{})
		prepared := make(chan error, 1)
		go func() {
			<-start
			_, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid))
			prepared <- err
		}()
		close(start)
		time.Sleep(took * time.Duration(i%30) / 20) // each place in the prepare, and after it
		release, _, held := c.q.Hold(false)
		err := within(t, "the prepare", prepared)
		switch {
		case held && err == nil:
			both++
		case held:
			holds++
			refusedByUpdate(t, "a prepare", err)
			c.nothing(t, cid)
		case err != nil:
			t.Fatalf("round %d: no hold, and the prepare fails: %v", i, err)
		default:
			prepares++
		}
		if held {
			release()
		}
		if err == nil {
			if err := c.relay.Abort(ctx, "l1", cid); err != nil {
				t.Fatal(err)
			}
			if !held {
				waitJob(t, c.Runner, c.job(t, cid).ID)
			}
		}
	}
	t.Logf("%d holds, %d prepares", holds, prepares)
	if both > 0 {
		t.Fatalf("in %d rounds the update holds the queue and the clone starts", both)
	}
}

// A cancel and a finish that come together agree: the clone runs and the source node knows it, or it is gone and the
// source node gets the reason.
func TestCloneInRaceOfCancelAndFinish(t *testing.T) {
	c := newCloneTarget(t, Config{})
	ctx := context.Background()
	done := 0
	var took time.Duration
	for i := range 60 {
		cid := fmt.Sprintf("cccccccc%04x", i)
		c.prepare(t, cid)
		f := c.sendHome(t, cid)
		id := c.job(t, cid).ID
		finished := make(chan error, 1)
		begin := time.Now()
		go func() { _, err := c.relay.Finish(ctx, "l1", cid, f); finished <- err }()
		var err error
		if i == 0 { // without a cancel: the time of a finish
			err = within(t, "the finish", finished)
			took = time.Since(begin)
		} else {
			time.Sleep(took * time.Duration(i%30) / 20)
			_, _ = c.q.Cancel(ctx, id) // the job can be at its end
			err = within(t, "the finish", finished)
		}
		j := waitJob(t, c.Runner, id)
		if err == nil {
			done++
			rec, gerr := c.store.Get(ctx, cid)
			if gerr != nil || rec.State != model.StateRunning || j.State != model.JobDone {
				t.Fatalf("round %d: the source knows a clone that runs, the target has %+v %v, job %+v", i, rec, gerr, j)
			}
			if err := c.Delete(WithLink(ctx, "l1"), cid); err != nil {
				t.Fatal(err)
			}
		} else if j.State != model.JobCanceled || !strings.Contains(err.Error(), "canceled on the target node") {
			t.Fatalf("round %d: %v, job %+v", i, err, j)
		}
		c.nothing(t, cid)
	}
	t.Logf("%d of 60 clones finished", done)
}

// A second prepare of a clone that this node receives is refused, and the first one goes on.
func TestPrepareCloneInTwice(t *testing.T) {
	const cid = "aaaaaaaaaa0b"
	gate := &LinkGate{}
	c := newCloneTarget(t, Config{LinkGate: gate})
	ctx := context.Background()
	first := make(chan error, 1)
	gate.mu.Lock() // the first prepare waits before its record
	go func() { _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); first <- err }()
	for deadline := time.Now().Add(10 * time.Second); !c.cloneActive(cid); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			gate.mu.Unlock()
			t.Fatal("the prepare does not start")
		}
	}
	second := make(chan error, 1)
	go func() { _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); second <- err }()
	var err error
	select {
	case err = <-second:
	case <-time.After(10 * time.Second):
	}
	gate.mu.Unlock()
	if Code(err) != model.ErrConflict {
		t.Fatalf("the second prepare: %v", err)
	}
	if err := within(t, "the first prepare", first); err != nil {
		t.Fatal(err)
	}
	if err := blocks(c.q); err != nil {
		t.Fatal(err)
	}
	if _, err := c.relay.Finish(ctx, "l1", cid, c.sendHome(t, cid)); err != nil {
		t.Fatal(err)
	}
}

// A stop cancels the job and does not wait for the engine. The next start removes the partial clone. The source node gets
// a clear error.
func TestCloneInStop(t *testing.T) {
	const cid = "aaaaaaaaaa09"
	for name, queueFirst := range map[string]bool{"settings change": false, "stop of Knoll": true} {
		t.Run(name, func(t *testing.T) {
			c := newCloneTarget(t, Config{})
			c.prepare(t, cid)
			sent := c.stalledHome(t, cid)
			var stopped atomic.Bool
			c.f.remove = func(ctx context.Context) error { // an engine that does not answer
				if !stopped.Load() {
					<-ctx.Done()
				}
				return ctx.Err()
			}
			closed := make(chan error, 1)
			go func() {
				if queueFirst {
					c.closeQueue()
				}
				closed <- c.Close()
			}()
			if err := within(t, "Close", closed); err != nil {
				t.Fatal(err)
			}
			stopped.Store(true)
			if err := within(t, "the section", sent); err == nil || strings.Contains(err.Error(), "closed pipe") || Code(err) != model.ErrUnavailable {
				t.Fatalf("the source node gets the error %v", err)
			}
			if j := c.job(t, cid); j.State != model.JobCanceled {
				t.Fatalf("job %+v", j)
			}
			c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
			c.nothing(t, cid)
		})
	}
}

// Only the callers who may see the clone see its job: the title has the names of dens.
func TestCloneInJobIsHiddenFromOtherTeams(t *testing.T) {
	const cid = "aaaaaaaaaa0a"
	c := newCloneTarget(t, Config{})
	c.prepare(t, cid)
	id := c.job(t, cid).ID
	mine, other := WithLink(context.Background(), "l1"), WithLink(context.Background(), "l2")
	if js := c.VisibleJobs(other); len(js) != 0 {
		t.Fatalf("another team sees %+v", js)
	}
	if err := c.CheckJob(other, id); Code(err) != model.ErrNotFound || strings.Contains(err.Error(), "dev") {
		t.Fatalf("another team can cancel the job: %v", err)
	}
	for who, ctx := range map[string]context.Context{"the team of the clone": mine, "this machine": context.Background()} {
		if js := c.VisibleJobs(ctx); len(js) != 1 || c.CheckJob(ctx, id) != nil {
			t.Fatalf("%s sees %+v, check %v", who, js, c.CheckJob(ctx, id))
		}
	}
	if err := c.relay.Abort(mine, "l1", cid); err != nil {
		t.Fatal(err)
	}
	waitCloneGone(t, c.Runner, cid)
	if js := c.VisibleJobs(other); len(js) != 0 {
		t.Fatalf("after the end, another team sees %+v", js)
	}
}

// An import has no job: the user waits for its request.
func TestImportHasNoJob(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	archive := exportArchive(t, r, cloneSourceDen(t, r, f, "dev").ID, true)
	if _, err := r.ImportDen(context.Background(), bytes.NewReader(archive), model.ImportDenRequest{Name: "dev-2"}); err != nil {
		t.Fatal(err)
	}
	if js := r.Jobs().List(); len(js) != 0 {
		t.Fatalf("jobs %+v", js)
	}
}
