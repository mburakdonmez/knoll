package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

func setFor[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// gate is a hook of stageBackend that waits, whatever its context does. open lets each call go.
type gate struct {
	in   chan struct{}
	free chan struct{}
	once sync.Once
}

func newGate(t *testing.T) *gate {
	g := &gate{in: make(chan struct{}, 100), free: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *gate) open() { g.once.Do(func() { close(g.free) }) }

func (g *gate) hook(context.Context) error {
	g.in <- struct{}{}
	<-g.free
	return nil
}

// client is hook for a call that ends with its context, as the call of a real client.
func (g *gate) client(ctx context.Context) error {
	g.in <- struct{}{}
	select {
	case <-g.free:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *cloneTarget) abort(t *testing.T, cid string) error {
	t.Helper()
	aborted := make(chan error, 1)
	go func() { aborted <- c.relay.Abort(context.Background(), "l1", cid) }()
	return within(t, "the answer to the abort", aborted)
}

// cancelJob cancels the job of clone cid and does not wait.
func (c *cloneTarget) cancelJob(t *testing.T, cid string) {
	t.Helper()
	id := c.job(t, cid).ID
	go c.q.Cancel(context.Background(), id)
}

// stillRemoves checks that err says that the clone is not gone yet, and that it is true.
func (c *cloneTarget) stillRemoves(t *testing.T, cid string, err error) {
	t.Helper()
	if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "still removes") {
		t.Fatalf("the abort answers %v", err)
	}
	if isGone(c.Runner, cid) {
		t.Fatal("the clone is gone")
	}
}

// An abort waits only a short time for the removal of the clone, whoever began it. Its answer tells whether the clone is
// gone. The removal goes on, and the job stays until its end.
func TestAbortCloneInDoesNotWaitForTheEngine(t *testing.T) {
	const cid = "aaaaaaaaab01"
	setFor(t, &cloneAbortWait, 50*time.Millisecond)
	t.Run("a cancel came first", func(t *testing.T) {
		c, g := newCloneTarget(t, Config{}), newGate(t)
		c.f.remove = g.hook
		c.prepare(t, cid)
		c.cancelJob(t, cid)
		within(t, "the removal", g.in)
		c.stillRemoves(t, cid, c.abort(t, cid))
		if err := blocks(c.q); err != nil {
			t.Fatal(err)
		}
		g.open()
		if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobCanceled {
			t.Fatalf("job %+v", j)
		}
		c.nothing(t, cid)
		if err := c.abort(t, cid); err != nil {
			t.Fatalf("an abort after the removal: %v", err)
		}
	})
	t.Run("a call runs", func(t *testing.T) {
		c, g := newCloneTarget(t, Config{}), newGate(t)
		c.f.create = g.hook
		c.prepare(t, cid)
		go c.relay.Send(context.Background(), "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
		within(t, "the create", g.in)
		c.stillRemoves(t, cid, c.abort(t, cid))
		if err := blocks(c.q); err != nil {
			t.Fatal(err)
		}
		g.open()
		if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed || j.Error != "the source node aborted the clone" {
			t.Fatalf("job %+v", j)
		}
		c.nothing(t, cid)
	})
	t.Run("after a restart", func(t *testing.T) {
		c, g := newCloneTarget(t, Config{}), newGate(t)
		c.prepare(t, cid)
		c.Close()
		c.f.remove = g.client
		c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
		c.relay.b = c.Runner
		within(t, "the recovery", g.in)
		c.stillRemoves(t, cid, c.abort(t, cid))
		g.open()
		c.nothing(t, cid)
	})
}

// endRelay replaces the abort and the sections of the relay.
type endRelay struct {
	*relayStub
	abort func(ctx context.Context, id string) error
	send  func() error // nil: the section goes to the target node
}

func (r *endRelay) Abort(ctx context.Context, link, id string) error {
	if r.abort == nil {
		return r.relayStub.Abort(ctx, link, id)
	}
	return r.abort(ctx, id)
}

func (r *endRelay) Send(ctx context.Context, link, id, section string, body io.Reader) (model.CloneSection, error) {
	if r.send == nil {
		return r.relayStub.Send(ctx, link, id, section, body)
	}
	return model.CloneSection{}, r.send()
}

// A target node that does not answer the abort leaves the source node the time for its own cleanup.
func TestCloneOutCleansUpAfterASlowAbort(t *testing.T) {
	setFor(t, &cloneAbortLimit, 50*time.Millisecond)
	c := newCloneTarget(t, Config{})
	a, fa, src := c.sourceNode(t)
	end := make(chan struct{})
	t.Cleanup(func() { close(end) })
	a.cfg.Clones = &endRelay{relayStub: c.relay, send: func() error { return errors.New("no way") }, abort: func(ctx context.Context, _ string) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-end:
			return errors.New("the test ends")
		}
	}}
	if j := cloneTo(t, a, src, "aaaaaaaaab02"); j.State != model.JobFailed || !strings.Contains(j.Error, "no way") {
		t.Fatalf("the job of the source %+v", j)
	}
	c.leftOnSource(t, a, fa, src)
}

// Two nodes clone to each other, and both clones end at the same moment: no node waits until a limit for the other one.
func TestTwoNodesAbortEachOther(t *testing.T) {
	setFor(t, &cloneAbortWait, 50*time.Millisecond)
	ctx := context.Background()
	c, d := newCloneTarget(t, Config{}), newCloneTarget(t, Config{})
	var both sync.WaitGroup
	both.Add(2)
	to := func(n *cloneTarget) *endRelay {
		return &endRelay{relayStub: n.relay, send: func() error { return errors.New("no way") }, abort: func(ctx context.Context, id string) error {
			both.Done()
			both.Wait() // each node holds its clone lock
			return n.relay.Abort(ctx, "l1", id)
		}}
	}
	c.cfg.Clones, d.cfg.Clones = to(d), to(c)
	srcs, ids := map[*cloneTarget]string{}, map[*cloneTarget]string{c: "aaaaaaaaab03", d: "aaaaaaaaab04"}
	for n := range ids {
		rec := cloneSourceDen(t, n.Runner, n.f.fakeBackend, "dev")
		rec.LinkID = "l1"
		if err := n.store.MoveLink(ctx, "", "l1", []string{rec.ID}); err != nil {
			t.Fatal(err)
		}
		srcs[n] = rec.ID
	}
	jobs := map[*cloneTarget]string{}
	for n, cid := range ids {
		res, err := n.Clone(WithCloneGrant(WithLink(ctx, "l1"), cid), srcs[n], model.CloneRequest{Node: "node-b"})
		if err != nil {
			t.Fatal(err)
		}
		jobs[n] = res.Job.ID
	}
	for n, id := range jobs {
		if j := waitJob(t, n.Runner, id); j.State != model.JobFailed {
			t.Fatalf("job %+v", j)
		}
	}
	waitCloneGone(t, c.Runner, ids[d])
	waitCloneGone(t, d.Runner, ids[c])
	for n, src := range srcs {
		n.leftOnSource(t, n.Runner, n.f.fakeBackend, src)
	}
}

// A stop does not wait for the end of a clone that another reason began: not for its call, and not for its removal.
func TestStopDuringTheEndOfACloneIn(t *testing.T) {
	const cid = "aaaaaaaaab05"
	for name, tc := range map[string]struct{ queueFirst, inCall bool }{
		"stop of Knoll in the call":      {true, true},
		"stop of Knoll in the removal":   {true, false},
		"settings change in the call":    {false, true},
		"settings change in the removal": {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			c, g := newCloneTarget(t, Config{}), newGate(t)
			c.prepare(t, cid)
			sent := make(chan error, 1)
			if tc.inCall {
				c.f.create = g.hook
				go func() {
					_, err := c.relay.Send(context.Background(), "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
					sent <- err
				}()
			} else {
				c.f.remove = g.client
				sent <- nil
			}
			if tc.inCall {
				within(t, "the call", g.in)
			}
			c.mu.Lock()
			in := c.clonesIn[cid]
			c.mu.Unlock()
			c.cancelJob(t, cid)
			within(t, "the end", in.ctx.Done())
			if !tc.inCall {
				within(t, "the removal", g.in)
			}
			closed := make(chan struct{})
			go func() {
				if tc.queueFirst {
					c.closeQueue()
				}
				c.Close()
				close(closed)
			}()
			within(t, "the stop", closed)
			if j := c.job(t, cid); j.State != model.JobCanceled {
				t.Fatalf("job %+v", j)
			}
			g.open()
			within(t, "the call", sent)
			c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
			c.nothing(t, cid)
		})
	}
}

// A stop directly after the finish decided that the clone runs: the source node gets success, and the next start keeps the
// clone.
func TestStopAfterTheFinishOfACloneIn(t *testing.T) {
	const cid = "aaaaaaaaab06"
	for name, queueFirst := range map[string]bool{"settings change": false, "stop of Knoll": true} {
		t.Run(name, func(t *testing.T) {
			setFor(t, &cloneDecided, func(string) {})
			c := newCloneTarget(t, Config{})
			c.prepare(t, cid)
			f := c.sendHome(t, cid)
			closed := make(chan struct{})
			cloneDecided = func(string) {
				go func() {
					if queueFirst {
						c.closeQueue()
					}
					c.Close()
					close(closed)
				}()
				select {
				case <-closed: // the store is closed
				case <-time.After(200 * time.Millisecond):
				}
			}
			if _, err := c.relay.Finish(context.Background(), "l1", cid, f); err != nil {
				t.Fatal(err)
			}
			within(t, "the stop", closed)
			if j := c.job(t, cid); j.State != model.JobDone {
				t.Fatalf("job %+v", j)
			}
			c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
			c.recoverClones(context.Background())
			if rec, err := c.store.Get(context.Background(), cid); err != nil || rec.State != model.StateRunning {
				t.Fatalf("after the next start: %+v %v", rec, err)
			}
			journalEmpty(t, c.Runner)
		})
	}
}

// The source node gets no success when the target node cannot store that the clone runs: the next start removes it.
func TestFinishOfACloneInThatIsNotStored(t *testing.T) {
	const cid = "aaaaaaaaab07"
	setFor(t, &cloneDecided, func(string) {})
	c := newCloneTarget(t, Config{})
	c.prepare(t, cid)
	f := c.sendHome(t, cid)
	cloneDecided = func(string) { c.store.Close() }
	if _, err := c.relay.Finish(context.Background(), "l1", cid, f); err == nil {
		t.Fatal("the source node gets success")
	}
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed {
		t.Fatalf("job %+v", j)
	}
	c.Close()
	c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
	c.nothing(t, cid)
}

// A source node that leaves during the prepare ends the clone, and the job says so.
func TestSourceLeavesDuringThePrepare(t *testing.T) {
	const cid = "aaaaaaaaab08"
	gate := &LinkGate{}
	c := newCloneTarget(t, Config{LinkGate: gate})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prepared := make(chan error, 1)
	gate.mu.Lock() // the prepare waits before its record
	go func() { _, err := c.relay.Prepare(ctx, "l1", cid, homeClone(cid)); prepared <- err }()
	for deadline := time.Now().Add(10 * time.Second); !c.cloneActive(cid) && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	cancel()
	gate.mu.Unlock()
	if err := within(t, "the prepare", prepared); err == nil {
		t.Fatal("no error")
	}
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed || j.Error != "the source node ended the transfer" {
		t.Fatalf("job %+v", j)
	}
	c.nothing(t, cid)
}

// The idle check does not end a clone that answered a call after the check began: two clones are idle, and the removal of
// the first one takes long.
func TestIdleCheckSeesANewCall(t *testing.T) {
	setFor(t, &cloneIdleTimeout, time.Minute)
	setFor(t, &cloneReapEvery, 10*time.Millisecond)
	c, g := newCloneTarget(t, Config{}), newGate(t)
	c.f.remove = g.hook
	ids := []string{"aaaaaaaaab09", "aaaaaaaaab0a", "aaaaaaaaab0b"}
	for _, id := range ids {
		c.prepare(t, id)
	}
	c.mu.Lock()
	for _, id := range ids[:2] {
		c.clonesIn[id].last = time.Now().Add(-2 * cloneIdleTimeout)
	}
	c.mu.Unlock()
	within(t, "the removal", g.in)
	alive := map[string]bool{}
	for _, id := range ids {
		if _, err := c.relay.State(context.Background(), "l1", id); err == nil {
			alive[id] = true
		}
	}
	g.open()
	time.Sleep(100 * time.Millisecond) // the check goes on
	for id := range alive {
		if _, err := c.relay.State(context.Background(), "l1", id); err != nil {
			t.Fatalf("clone %s answered, and then the check ended it: %v", id, err)
		}
	}
	if !alive[ids[2]] || len(alive) == len(ids) {
		t.Fatalf("clones that live: %v", alive)
	}
}

// stageSource is sourceNode with an engine that has hooks, and with relay.
func stageSource(t *testing.T, relay CloneRelay) (a *Runner, f *stageBackend, src string) {
	t.Helper()
	f = &stageBackend{fakeBackend: cloneFake()}
	a = newEngineTestRunner(t, tempHome(t), twoEngines(nil, f), Config{Clones: relay})
	rec := cloneSourceDen(t, a, f.fakeBackend, "dev")
	rec.LinkID = "l1"
	if err := a.store.MoveLink(context.Background(), "", "l1", []string{rec.ID}); err != nil {
		t.Fatal(err)
	}
	return a, f, rec.ID
}

// startHomeClone starts a clone of the home of src to node-b.
func startHomeClone(t *testing.T, a *Runner, src, cid string) (job string) {
	t.Helper()
	res, err := a.Clone(WithCloneGrant(WithLink(context.Background(), "l1"), cid), src, model.CloneRequest{Node: "node-b", RootFS: model.RootFSDrop})
	if err != nil {
		t.Fatal(err)
	}
	return res.Job.ID
}

// The end of a send ends the read of the engine: else a frozen engine keeps the job of the source node, and its update waits.
func TestSendErrorEndsTheReadOfTheEngine(t *testing.T) {
	c := newCloneTarget(t, Config{})
	a, f, src := stageSource(t, &endRelay{relayStub: c.relay, send: func() error { return errCloneInCanceled }})
	f.frozenStage.Store(true)
	if j := waitJob(t, a, startHomeClone(t, a, src, "aaaaaaaaab0c")); j.State != model.JobFailed || j.Error != "send home: the clone was canceled on the target node" {
		t.Fatalf("job %+v", j)
	}
	c.leftOnSource(t, a, f.fakeBackend, src)
	hold(t, a.jobs)()
}

// A manifest names its source by a den id and a node id: other text does not reach the job or the record.
func TestPrepareCloneInChecksItsSource(t *testing.T) {
	const cid = "aaaaaaaaab0d"
	c := newCloneTarget(t, Config{})
	long := strings.Repeat("a", 65)
	for name, change := range map[string]func(*model.CloneManifest){
		"den name":       func(m *model.CloneManifest) { m.Source = "dev" },
		"long den":       func(m *model.CloneManifest) { m.Source = strings.Repeat("0123456789ab", 1000) },
		"node with text": func(m *model.CloneManifest) { m.SourceNode = "node a" },
		"node with line": func(m *model.CloneManifest) { m.SourceNode = "node\nb" },
		"node with bell": func(m *model.CloneManifest) { m.SourceNode = "node\a" },
		"long node":      func(m *model.CloneManifest) { m.SourceNode = long },
	} {
		m := homeClone(cid)
		change(&m)
		if _, err := c.relay.Prepare(context.Background(), "l1", cid, m); Code(err) != model.ErrBadRequest || len(err.Error()) > 200 {
			t.Errorf("%s: %.200v", name, err)
		}
	}
	for _, change := range []func(*model.CloneManifest){
		func(m *model.CloneManifest) { m.Source = "" }, func(m *model.CloneManifest) { m.SourceNode = "" },
	} { // the stub of the relay sets them
		m := homeClone(cid)
		change(&m)
		if _, err := c.PrepareCloneIn(c.relay.ctx(context.Background(), cid), m); Code(err) != model.ErrBadRequest {
			t.Errorf("empty: %v", err)
		}
	}
	if js := c.q.List(); len(js) != 0 || !isGone(c.Runner, cid) {
		t.Fatalf("jobs %+v", js)
	}
	for i, node := range []string{"0123456789abcdef", "studio.lan", long[:64]} { // a generated id, and ids that an owner can choose
		id := "aaaaaaaaab" + string(rune('1'+i)) + "e"
		m := homeClone(id)
		m.SourceNode = node
		if _, err := c.relay.Prepare(context.Background(), "l1", id, m); err != nil {
			t.Errorf("node %s: %v", node, err)
		}
	}
}

// The calls of an incoming clone use the link of its prepare.
func TestCloneInCallsUseTheirLink(t *testing.T) {
	const cid = "aaaaaaaaab0f"
	ctx := context.Background()
	c := newCloneTarget(t, Config{})
	c.prepare(t, cid)
	other := WithCloneGrant(WithLink(ctx, "l2"), cid)
	refused := func(when string, f model.CloneFinish) {
		t.Helper()
		_, serr := c.ReceiveCloneSection(other, cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
		_, ferr := c.FinishCloneIn(other, cid, f)
		for what, err := range map[string]error{"section": serr, "finish": ferr} {
			if Code(err) != model.ErrForbidden || err.Error() != msgCloneInRelay {
				t.Fatalf("%s, a %s through another link: %v", when, what, err)
			}
		}
	}
	general := func(when, what string, err error) {
		t.Helper()
		if Code(err) != model.ErrForbidden || err.Error() != msgCloneInRelay {
			t.Fatalf("%s, %s through another link: %v", when, what, err)
		}
	}
	refused("before the section", model.CloneFinish{})
	_, err := c.CloneStateIn(other, cid)
	general("before the section", "the state", err)
	general("before the section", "an abort", c.AbortCloneIn(other, cid))
	f := c.sendHome(t, cid)
	refused("after the section", f)

	// The journal row after a restart has the link too. Its engine is away, so the row stays.
	c.q.Close()
	c.Close()
	setDown(c.Runner, c.f.fakeBackend, true)
	c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
	c.relay.b = c.Runner
	general("after a restart", "an abort", c.AbortCloneIn(other, cid))
	setDown(c.Runner, c.f.fakeBackend, false)
	if err := c.relay.Abort(ctx, "l1", cid); err != nil {
		t.Fatal(err)
	}
	c.nothing(t, cid)

	const second = "aaaaaaaaab1f"
	c.prepare(t, second)
	if err := c.relay.Abort(ctx, "l1", second); err != nil {
		t.Fatal(err)
	}
	_, err = c.FinishCloneIn(WithCloneGrant(WithLink(ctx, "l2"), second), second, model.CloneFinish{})
	general("after the end", "a finish", err)
	if _, err = c.relay.Finish(ctx, "l1", second, model.CloneFinish{}); Code(err) != model.ErrForbidden || !strings.Contains(err.Error(), "the source node aborted the clone") {
		t.Fatalf("after the end, the source node gets %v", err)
	}
}

// The settings change while the finish starts the clone. The source node gets an error, the job does not say that the
// clone is done, and the next start removes the clone.
func TestFinishOfACloneInWhileTheRunnerCloses(t *testing.T) {
	const cid = "aaaaaaaaac01"
	finish := func(t *testing.T, c *cloneTarget, start func(context.Context) error) {
		t.Helper()
		c.prepare(t, cid)
		f := c.sendHome(t, cid)
		c.f.start = start
		if _, err := c.relay.Finish(context.Background(), "l1", cid, f); !errors.Is(err, ErrClosed) {
			t.Fatalf("the source node gets %v", err)
		}
	}
	next := func(t *testing.T, c *cloneTarget, closed <-chan struct{}) {
		t.Helper()
		within(t, "the end of Close", closed)
		c.f.start = nil
		c.Runner = newEngineTestRunner(t, c.home, twoEngines(nil, c.f), Config{})
		c.nothing(t, cid)
	}
	t.Run("the finish ends before the cancel of the job", func(t *testing.T) {
		c, closed := newCloneTarget(t, Config{}), make(chan struct{})
		cancels := sync.OnceFunc(c.enqMu.Unlock)
		finish(t, c, func(context.Context) error {
			c.enqMu.Lock() // Close takes it after it refuses new work, and before it cancels the jobs
			t.Cleanup(cancels)
			go func() { c.Close(); close(closed) }()
			for !c.Closed() {
				time.Sleep(time.Millisecond)
			}
			return nil
		})
		if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed || j.Error != ErrClosed.Error() {
			t.Fatalf("job %+v", j)
		}
		cancels()
		next(t, c, closed)
	})
	t.Run("the cancel of the job comes first", func(t *testing.T) {
		c, closed := newCloneTarget(t, Config{}), make(chan struct{})
		finish(t, c, func(ctx context.Context) error {
			go func() { c.Close(); close(closed) }()
			<-ctx.Done() // the cancel ended the clone
			return nil   // the engine started it in any case
		})
		if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobCanceled {
			t.Fatalf("job %+v", j)
		}
		next(t, c, closed)
	})
}

// The idle limit is for a source node that is silent. It does not end a clone while the engine of this node works.
func TestIdleCheckWaitsForTheEngine(t *testing.T) {
	setFor(t, &cloneIdleTimeout, time.Minute)
	setFor(t, &cloneReapEvery, 5*time.Millisecond)
	ctx := context.Background()
	c := newCloneTarget(t, Config{})
	var mu sync.Mutex
	seen := map[string]bool{}
	idle := func(what, cid string) { // no byte came for longer than the limit
		c.mu.Lock()
		in := c.clonesIn[cid]
		in.last = time.Now().Add(-2 * cloneIdleTimeout)
		c.mu.Unlock()
		time.Sleep(50 * time.Millisecond) // some checks
		c.mu.Lock()
		over := in.over
		c.mu.Unlock()
		if over {
			t.Errorf("the idle limit ends the clone during the %s", what)
		}
		mu.Lock()
		seen[what] = true
		mu.Unlock()
	}
	hook := func(what, cid string) func(context.Context) error {
		return func(context.Context) error { idle(what, cid); return nil }
	}

	const keep, drop = "aaaaaaaaac02", "aaaaaaaaac03"
	a, _, src := c.sourceNode(t)
	c.f.loadGate = func() func() { idle("load", keep); return func() {} }
	c.f.create = hook("create", keep)
	if j := cloneTo(t, a, src, keep); j.State != model.JobDone {
		t.Errorf("the clone with its image %+v", j)
	}

	c.f.pull, c.f.create = hook("pull", drop), hook("create of the second clone", drop)
	m := homeClone(drop)
	m.Den.Image = "debian:12"
	if _, err := c.relay.Prepare(ctx, "l1", drop, m); err != nil {
		t.Fatal(err)
	}
	if _, err := c.relay.Send(ctx, "l1", drop, model.CloneSectionHome, zstdOf(t, homeTar(t))); err != nil {
		t.Errorf("the clone that pulls its image: %v", err)
	}
	if len(seen) != 4 {
		t.Errorf("checks %v", seen)
	}
}

// The idle limit counts while a clone waits for the load of another clone: that load can hang.
func TestIdleCheckDuringTheWaitForAnotherLoad(t *testing.T) {
	setFor(t, &cloneIdleTimeout, 300*time.Millisecond)
	setFor(t, &cloneReapEvery, 5*time.Millisecond)
	c := newCloneTarget(t, Config{})
	a, fa, src := c.sourceNode(t)
	c.img.cloneMu <- struct{}{}
	defer func() { <-c.img.cloneMu }()
	if j := cloneTo(t, a, src, "aaaaaaaaac11"); j.State != model.JobFailed || !strings.HasSuffix(j.Error, "no call and no byte for 300ms") {
		t.Fatalf("job %+v", j)
	}
	c.leftOnSource(t, a, fa, src)
}

// An abort of a clone that runs says so, also when the source node did not get the answer of the finish: success tells the
// relay to forget the creator and the tags.
func TestAbortAfterTheFinishOfACloneIn(t *testing.T) {
	const cid = "aaaaaaaaac04"
	ctx := context.Background()
	c := newCloneTarget(t, Config{})
	c.prepare(t, cid)
	c.mu.Lock()
	d := c.clonesIn[cid].d
	c.mu.Unlock()
	if _, err := c.relay.Finish(ctx, "l1", cid, c.sendHome(t, cid)); err != nil {
		t.Fatal(err)
	}
	finished := func(when string) {
		t.Helper()
		if err := c.relay.Abort(ctx, "l1", cid); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "is finished") {
			t.Fatalf("%s, the abort answers %v", when, err)
		}
		if rec, err := c.store.Get(ctx, cid); err != nil || rec.State != model.StateRunning {
			t.Fatalf("%s: %+v %v", when, rec, err)
		}
	}
	finished("after the finish")
	if err := c.store.PutClone(ctx, store.Clone{ID: cid, SourceID: "0123456789ab", Direction: store.CloneIn, Phase: phaseFinished, Data: mustJSON(t, d)}); err != nil {
		t.Fatal(err)
	}
	finished("with a finished row")
	if err := c.store.DeleteClone(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := c.AbortCloneIn(WithCloneGrant(WithLink(ctx, "l2"), cid), cid); err != nil && strings.Contains(err.Error(), "finished") {
		t.Fatalf("an abort through another link: %v", err)
	}
	if err := c.Delete(ctx, cid); err != nil {
		t.Fatal(err)
	}
	if err := c.relay.Abort(ctx, "l1", cid); err != nil {
		t.Fatalf("an abort after the delete of the den: %v", err)
	}
}

// The job of an ended clone stays in the list for some time. The manifest does not stay with it.
func TestEndedCloneInKeepsNoManifest(t *testing.T) {
	c := newCloneTarget(t, Config{})
	for cid, end := range map[string]func(cid string) error{
		"aaaaaaaaac05": func(cid string) error { return c.relay.Abort(context.Background(), "l1", cid) },
		"aaaaaaaaac06": func(cid string) error {
			_, err := c.relay.Finish(context.Background(), "l1", cid, c.sendHome(t, cid))
			return err
		},
	} {
		c.prepare(t, cid)
		p := func() weak.Pointer[cloneIn] {
			c.mu.Lock()
			defer c.mu.Unlock()
			return weak.Make(c.clonesIn[cid])
		}()
		if err := end(cid); err != nil {
			t.Fatal(err)
		}
		waitJob(t, c.Runner, c.job(t, cid).ID)
		waitFor(t, "the end of the manifest", func() bool { runtime.GC(); return p.Value() == nil })
		c.job(t, cid)
	}
}

// The engine of the target node does not end the removal of one clone. The removal has a limit and then frees the clone lock:
// the next clone ends well. The journal row stays for a later recovery.
func TestHangingRemovalDoesNotStopTheNextClone(t *testing.T) {
	const first, second = "aaaaaaaaac07", "aaaaaaaaac09"
	setFor(t, &cloneAbortWait, 50*time.Millisecond)
	setFor(t, &cleanupTimeout, time.Second)
	c := newCloneTarget(t, Config{})
	c.f.remove = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	c.prepare(t, first)
	c.stillRemoves(t, first, c.abort(t, first))
	if j := waitJob(t, c.Runner, c.job(t, first).ID); j.State != model.JobFailed {
		t.Fatalf("job %+v", j)
	}
	a, _, src := stageSource(t, newHTTPRelay(t, c))
	if j := waitJob(t, a, startHomeClone(t, a, src, second)); j.State != model.JobDone {
		t.Fatalf("the next clone: job %+v", j)
	}
	if _, err := c.store.Clone(context.Background(), first); err != nil {
		t.Fatalf("the row of the first clone: %v", err)
	}
	hold(t, c.q)()
}

// The last section of a clone waits for the clone lock. A cancel on the target node ends the wait, and the job of the source
// node ends while something else holds the lock.
func TestCloneInCanceledDuringTheWaitForTheLock(t *testing.T) {
	const cid = "aaaaaaaaac10"
	setFor(t, &cloneAbortWait, 50*time.Millisecond)
	c := newCloneTarget(t, Config{})
	a, f, src := stageSource(t, newHTTPRelay(t, c))
	if err := c.lockClones(context.Background()); err != nil {
		t.Fatal(err)
	}
	unlock := sync.OnceFunc(c.unlockClones)
	t.Cleanup(unlock)
	id := startHomeClone(t, a, src, cid)
	waitFor(t, "the end of the section", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		in := c.clonesIn[cid]
		return in != nil && len(in.sections) == 1
	})
	c.cancelJob(t, cid)
	if j := waitJob(t, a, id); j.State != model.JobFailed || j.Error != "send home: the clone was canceled on the target node" {
		t.Fatalf("job %+v", j)
	}
	c.leftOnSource(t, a, f.fakeBackend, src)
	hold(t, a.jobs)()
	unlock()
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobCanceled {
		t.Fatalf("job %+v", j)
	}
	c.nothing(t, cid)
}

// The reason of a clone that ended can have names from its archive. The job and the answers get at most 500 bytes of it.
func TestLongReasonOfACloneIn(t *testing.T) {
	c := newCloneTarget(t, Config{})
	cfg, blob := evilConfig(t)
	for i, pad := range []string{"", "a", "aa"} { // the limit is in each byte of a character one time
		cid := fmt.Sprintf("aaaaaaaaaf%02d", i)
		prepareKeep(t, c.relay, cid, 1<<20)
		send := func() error {
			_, err := c.relay.Send(context.Background(), "l1", cid, model.CloneSectionRootFS, zstdOf(t, tarOf(t,
				tarEntry{name: blob, data: string(cfg)},
				tarEntry{name: "manifest.json", data: manifestJSON(t, blob, []string{pad + strings.Repeat("\u754c", 5000)})})))
			return err
		}
		const start, ended = "receive the section rootfs: the image archive of the clone is refused: manifest.json tags", "the clone ended on the target node: "
		check := func(what, s string) {
			if len(s) > 500 || !utf8.ValidString(s) || !strings.HasPrefix(s, start) {
				t.Errorf("%s has %d bytes: %.600q", what, len(s), s)
			}
		}
		err := send()
		if Code(err) != model.ErrBadRequest {
			t.Fatalf("the section: %.600v", err)
		}
		check("the answer", err.Error())
		check("the job", waitJob(t, c.Runner, c.job(t, cid).ID).Error)
		if err := send(); err == nil {
			t.Error("a section after the end")
		} else {
			check("the answer after the end", strings.TrimPrefix(err.Error(), ended))
		}
	}
}

// The engine of the target node gives no answer while the clone ends. The job ends, an update can start, and the clone goes
// when the engine answers.
func TestCloneInEndsInASilentEngine(t *testing.T) {
	const cid = "aaaaaaaaac08"
	shortLimits(t, 300*time.Millisecond)
	h := newHang()
	h.fakeBackend = cloneFake()
	q := jobs.New("node-b")
	t.Cleanup(q.Close)
	c := &cloneTarget{f: &stageBackend{fakeBackend: h.fakeBackend}, q: q, home: tempHome(t)}
	c.Runner = newEngineTestRunner(t, c.home, hangDeps(h, secondEngine()), Config{Jobs: q})
	t.Cleanup(h.answer)
	c.relay = &relayStub{b: c.Runner, link: "l1", sent: map[string]int64{}}
	waitStarted(t, h.fakeBackend)
	c.prepare(t, cid)
	c.sendHome(t, cid)
	h.hang()
	expireInfo(c.Runner)
	c.stillRemoves(t, cid, c.abort(t, cid))
	if j := waitJob(t, c.Runner, c.job(t, cid).ID); j.State != model.JobFailed || j.Error != "the source node aborted the clone" {
		t.Fatalf("job %+v", j)
	}
	hold(t, q)()
	h.answer()
	waitFor(t, "the end of the clone", func() bool { return isGone(c.Runner, cid) })
	c.nothing(t, cid)
}
