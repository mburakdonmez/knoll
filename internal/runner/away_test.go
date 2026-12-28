package runner

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// fail makes the engine give err to docker info (nil: it answers), also to the calls that hang now.
func (h *hangBackend) fail(r *Runner, err error) {
	h.mu.Lock()
	h.infoErr = err
	h.mu.Unlock()
	h.answer()
	expireInfo(r)
}

// realInfo is an engine whose info comes from a real Docker client when cli is set.
type realInfo struct {
	*hangBackend
	mu  sync.Mutex
	cli backend.Backend
}

func (f *realInfo) use(cli backend.Backend) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cli = cli
}

func (f *realInfo) Info(ctx context.Context) (backend.EngineInfo, error) {
	f.mu.Lock()
	cli := f.cli
	f.mu.Unlock()
	if cli != nil {
		return cli.Info(ctx)
	}
	return f.hangBackend.Info(ctx)
}

// What a real endpoint must do before Knoll reads the engine as away. In every other case the engine can have the
// containers: a delete is refused, and only the user can remove the den from Knoll.
func TestWhatProvesThatAnEngineIsAway(t *testing.T) {
	serve := func(h http.HandlerFunc) func(*testing.T, string) {
		return func(t *testing.T, sock string) {
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{Handler: h}
			go srv.Serve(ln)
			t.Cleanup(func() { srv.Close() })
		}
	}
	answer := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}
	for name, c := range map[string]struct {
		away  bool
		start func(t *testing.T, sock string)
	}{
		"no socket": {true, func(*testing.T, string) {}},
		"connection refused": {true, func(t *testing.T, sock string) {
			ln, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			ln.(*net.UnixListener).SetUnlinkOnClose(false)
			ln.Close()
		}},
		"closed without an answer": {true, serve(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		})},
		"HTTP 500": {false, serve(answer(500, `{"message":"the VM starts"}`))},
		"HTTP 503": {false, serve(answer(503, `{"message":"Docker Desktop is manually paused."}`))},
		"no JSON":  {false, serve(answer(200, `<html>`))},
		"closed in the middle of the answer": {false, serve(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"ID":`))
		})},
		"a socket path that is no socket": {false, func(t *testing.T, sock string) {
			if err := os.WriteFile(filepath.Dir(sock)+"/file", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Dir(sock)+"/file/s", sock); err != nil { // ENOTDIR, an error that Knoll does not know
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, time.Minute)
			ctx := context.Background()
			dir, err := os.MkdirTemp("", "kn")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			f := &realInfo{hangBackend: newHang()}
			r := newEngineTestRunner(t, tempHome(t), hangDeps(f, secondEngine()), Config{})
			b := denIn(t, r, "dev", model.EngineDocker)
			before := stored(t, r, b.ID)
			c.start(t, filepath.Join(dir, "s"))
			cli, err := docker.New("unix://" + filepath.Join(dir, "s"))
			if err != nil {
				t.Fatal(err)
			}
			f.use(cli)
			expireInfo(r)
			err = inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) })
			if c.away {
				if err != nil || !isGone(r, b.ID) {
					t.Fatalf("delete = %v, gone %v, want the rule of an engine that is away", err, isGone(r, b.ID))
				}
				return
			}
			wantSilent(t, "delete", err)
			sameRecord(t, r, before)
			if got := listed(t, r, b.ID); got.State != model.StateStopped || got.Error != "The Docker runtime does not answer." {
				t.Errorf("the den shows %s %q", got.State, got.Error)
			}
			if d := engineByID(t, mustEngines(t, r), model.EngineDocker); !strings.Contains(d.Detail, "does not answer correctly: ") || !strings.Contains(d.Detail, fakeDockerHost) {
				t.Errorf("card %+v", d)
			}
			f.use(nil)
			waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
			sameRecord(t, r, before)
			f.use(cli)
			expireInfo(r)
			if err := inTime(t, "forget", func(ctx context.Context) error { return r.Forget(ctx, b.ID) }); err != nil || !isGone(r, b.ID) {
				t.Errorf("forget = %v", err)
			}
			_ = ctx
		})
	}
}

// The accept queue of an engine that hangs fills up, and then its socket refuses connections. This is no proof until the
// engine gives a good answer or the user selects an endpoint.
func TestRefusedAfterASilenceIsNoProof(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, silent time.Duration) (map[string]*hangBackend, *Runner, model.Den) {
		shortLimits(t, silent)
		hs, d := hangEndpoints(hostA, hostB)
		for _, h := range hs {
			t.Cleanup(h.answer)
		}
		r := newEngineTestRunner(t, tempHome(t), d, Config{})
		return hs, r, denIn(t, r, "dev", "")
	}
	stays := func(t *testing.T, r *Runner, b model.Den, before store.Record) {
		t.Helper()
		for range 5 {
			waitSilent(t, r, b.ID)
			if h := dockerHost(r); h != hostA {
				t.Fatalf("Knoll went to %s", h)
			}
			time.Sleep(2 * tryPause)
		}
		err := inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) })
		wantSilent(t, "delete", err)
		if err != nil && !strings.Contains(err.Error(), "--forget") {
			t.Errorf("delete = %v, want the way out", err)
		}
		sameRecord(t, r, before)
	}
	for name, err := range map[string]error{"refused": awayErr("connection refused"), "a full queue on Linux": errors.New("connect: resource temporarily unavailable")} {
		t.Run(name, func(t *testing.T) {
			hs, r, b := setup(t, 300*time.Millisecond)
			before := stored(t, r, b.ID)
			hs[hostA].hang()
			expireInfo(r)
			waitSilent(t, r, b.ID)
			hs[hostA].fail(r, err)
			stays(t, r, b, before)
			for _, action := range []string{model.EngineActionRefresh, model.EngineActionRefresh} { // Check again changes nothing
				if e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: action}); err != nil || e.NoAnswerSince == nil || e.Endpoint != hostA {
					t.Fatalf("card %+v, %v", e, err)
				}
			}
			stays(t, r, b, before)
			// After a good answer it is a proof again.
			hs[hostA].fail(r, nil)
			waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
			sameRecord(t, r, before)
			hs[hostA].fail(r, awayErr("connection refused"))
			waitFor(t, "the other engine", func() bool { return listed(t, r, b.ID).EngineOther && dockerHost(r) == hostB })
		})
	}
	t.Run("the engine was only late", func(t *testing.T) {
		hs, r, b := setup(t, time.Minute)
		before := stored(t, r, b.ID)
		hs[hostA].hang()
		expireInfo(r)
		listed(t, r, b.ID) // waits callWait
		time.Sleep(callWait / 10)
		hs[hostA].fail(r, awayErr("connection refused"))
		stays(t, r, b, before)
	})
	t.Run("the connection closes one time", func(t *testing.T) {
		hs, r, b := setup(t, 300*time.Millisecond)
		before := stored(t, r, b.ID)
		hs[hostA].hang()
		expireInfo(r)
		waitSilent(t, r, b.ID)
		hs[hostA].fail(r, awayErr("EOF"))
		hs[hostA].hang()
		time.Sleep(3 * probeTimeout) // a look at the other endpoints has the time to end
		stays(t, r, b, before)
	})
	t.Run("the socket is gone", func(t *testing.T) {
		hs, r, b := setup(t, 300*time.Millisecond)
		hs[hostA].hang()
		expireInfo(r)
		waitSilent(t, r, b.ID)
		hs[hostA].fail(r, noSocketErr())
		waitFor(t, "the other engine", func() bool { return listed(t, r, b.ID).EngineOther && dockerHost(r) == hostB })
	})
	t.Run("the user selects an endpoint", func(t *testing.T) {
		hs, r, b := setup(t, 300*time.Millisecond)
		hs[hostA].hang()
		expireInfo(r)
		waitSilent(t, r, b.ID)
		hs[hostA].fail(r, awayErr("connection refused"))
		waitSilent(t, r, b.ID)
		if e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: hostB}); err != nil || e.Endpoint != hostB {
			t.Fatalf("card %+v, %v", e, err)
		}
		// The engine that has the den can still hang.
		before := stored(t, r, b.ID)
		hs[hostB].fail(r, awayErr("connection refused"))
		for range 3 {
			wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) }))
			expireInfo(r)
		}
		sameRecord(t, r, before)
		// The user selects this one: from now a refused connection is a proof.
		hs[hostA].fail(r, nil)
		if e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: hostA}); err != nil || e.Endpoint != hostA {
			t.Fatalf("card %+v, %v", e, err)
		}
		hs[hostA].fail(r, awayErr("connection refused"))
		if err := r.Delete(ctx, b.ID); err != nil || !isGone(r, b.ID) {
			t.Fatalf("delete = %v", err)
		}
	})
	t.Run("a job restarts Docker", func(t *testing.T) {
		hs, r, b := setup(t, 300*time.Millisecond)
		before := stored(t, r, b.ID)
		r.engineMu.Lock()
		r.dockerPin = hostA
		r.engineMu.Unlock()
		hs[hostA].hang() // Docker stops: late, then refused, then back
		expireInfo(r)
		waitSilent(t, r, b.ID)
		hs[hostA].fail(r, awayErr("connection refused"))
		time.AfterFunc(200*time.Millisecond, func() { hs[hostA].fail(r, nil) })
		mustInTime(t, "the wait of the job", func(ctx context.Context) error {
			return r.waitDocker(ctx, func(backend.EngineInfo) bool { return true })
		})
		if h := dockerHost(r); h != hostA {
			t.Errorf("Knoll went to %s", h)
		}
		sameRecord(t, r, before)
	})
}

// flapInfo fails each second info with an error that proves nothing.
type flapInfo struct {
	*fakeBackend
	on atomic.Bool
	n  atomic.Int32
}

func (f *flapInfo) Info(ctx context.Context) (backend.EngineInfo, error) {
	if f.on.Load() && f.n.Add(1)%2 == 1 {
		return backend.EngineInfo{}, errors.New("503 Service Unavailable")
	}
	return f.fakeBackend.Info(ctx)
}

// The engine in use has no dens, so Knoll may leave it. Its errors still prove nothing about a den in another engine.
func TestErrorsOfAnEngineWithoutDens(t *testing.T) {
	shortLimits(t, time.Minute)
	ctx := context.Background()
	own, other := seedImages(newFake()), &flapInfo{fakeBackend: secondEngine()}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(other, own), Config{})
	b := denIn(t, r, "dev", model.EngineDocker)
	before := stored(t, r, b.ID)
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
		t.Fatal(err)
	}
	waitEngine(t, r, model.EngineDocker)
	if !listed(t, r, b.ID).EngineOther {
		t.Fatal("the den is not in another engine")
	}
	setDownErr(own, true)
	for range 5 {
		other.n.Store(0)
		other.on.Store(true)
		expireInfo(r)
		if err := inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) }); err == nil {
			t.Fatal("the delete worked")
		}
		sameRecord(t, r, before)
	}
}

// The caller of a link gets no endpoint and no raw error of the engine in the new text of the card.
func TestSilentCardOfALink(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	h := newHang()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	b := denIn(t, r, "dev", model.EngineDocker)
	h.fail(r, errors.New("dial unix /fake/docker.sock: too many open files"))
	waitSilent(t, r, b.ID)
	for _, silent := range []bool{false, true} {
		if silent {
			h.fail(r, nil)
			waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
			h.hang()
			expireInfo(r)
			waitSilent(t, r, b.ID)
		}
		own := engineByID(t, mustEngines(t, r), model.EngineDocker)
		es, err := r.Engines(WithLink(context.Background(), "l1"))
		if err != nil {
			t.Fatal(err)
		}
		team := engineByID(t, es, model.EngineDocker)
		if !strings.Contains(own.Detail, fakeDockerHost) || !silent && !strings.Contains(own.Detail, "too many open files") {
			t.Errorf("silent %v: the operator gets %q", silent, own.Detail)
		}
		if !strings.Contains(team.Detail, "does not answer") || strings.Contains(team.Detail, "docker.sock") || strings.Contains(team.Detail, "open files") {
			t.Errorf("silent %v: a caller of a link gets %q", silent, team.Detail)
		}
	}
}

// DOCKER_HOST without a scheme: Knoll uses a usual socket, and each try of the wanted endpoint fails before a call.
func TestWantedEndpointThatIsNoURL(t *testing.T) {
	shortWantedRetry(t, time.Millisecond)
	const bad = "localhost:2375"
	real := dockerDeps(nil, nil)
	d := fakeDeps(seedImages(newFake()), nil, nil)
	dial, cands := d.dial, d.candidates
	d.dial = func(host string) (backend.Backend, error) {
		if host == bad {
			return real.dial(host)
		}
		return dial(host)
	}
	d.candidates = func(custom string) []docker.Candidate {
		return append([]docker.Candidate{{Host: bad, Source: "DOCKER_HOST", Selected: true, Named: true}}, cands(custom)...)
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	for range 3 {
		r.engineMu.Lock()
		before := r.wantedAt
		r.engineMu.Unlock()
		waitFor(t, "a try of the wanted endpoint", func() bool {
			expireInfo(r)
			r.readyEngines(context.Background())
			r.engineMu.Lock()
			defer r.engineMu.Unlock()
			return r.wantedAt.After(before) && !r.wantedTry
		})
	}
	if h := dockerHost(r); h != fakeDockerHost {
		t.Errorf("Knoll uses %s", h)
	}
	if be, err := real.dialTLS("unix:///fake.sock", t.TempDir()); be != nil || err == nil {
		t.Errorf("a failed TLS dial gives %v, %v", be, err)
	}
}

// lagBackend needs some time for each info and each den list.
type lagBackend struct {
	*fakeBackend
	lmu        sync.Mutex
	info, list time.Duration
	infos      atomic.Int32
}

func (l *lagBackend) set(info, list time.Duration) {
	l.lmu.Lock()
	defer l.lmu.Unlock()
	l.info, l.list = info, list
}

func (l *lagBackend) wait(ctx context.Context, d *time.Duration) error {
	l.lmu.Lock()
	t := time.NewTimer(*d)
	l.lmu.Unlock()
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
	return ctx.Err()
}

func (l *lagBackend) Info(ctx context.Context) (backend.EngineInfo, error) {
	l.infos.Add(1)
	if err := l.wait(ctx, &l.info); err != nil {
		return backend.EngineInfo{}, err
	}
	return l.fakeBackend.Info(ctx)
}

func (l *lagBackend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if err := l.wait(ctx, &l.list); err != nil {
		return nil, err
	}
	return l.fakeBackend.List(ctx, labels)
}

// An engine that needs longer than the first tries for its info comes back after a silence, and a job that waits for it
// gets its answer.
func TestSlowInfoAfterASilence(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	readLimit = 3 * time.Second
	l := &lagBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, tempHome(t), hangDeps(l, secondEngine()), Config{})
	b := denIn(t, r, "dev", model.EngineDocker)
	l.set(time.Hour, 0)
	expireInfo(r)
	waitSilent(t, r, b.ID)
	l.set(2*callWait, 0) // the second try has 200 ms, the third one 400 ms
	waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
	if got := []time.Duration{laterTry(2), laterTry(3), laterTry(4), laterTry(99)}; !slices.Equal(got, []time.Duration{tryLimit, 2 * tryLimit, 4 * tryLimit, readLimit}) {
		t.Errorf("limits of the tries %v", got)
	}
}

// A job asks a slow engine again and again. The answer comes between two of its calls, and it still counts.
func TestAnswerBetweenTwoCallsOfAJob(t *testing.T) {
	shortLimits(t, time.Minute)
	l := &lagBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, tempHome(t), hangDeps(l, secondEngine()), Config{})
	waitStarted(t, l.fakeBackend)
	l.set(callWait+preparePoll/2, 0)
	l.infos.Store(0)
	mustInTime(t, "the wait of a job", func(ctx context.Context) error {
		return r.waitDocker(ctx, func(backend.EngineInfo) bool { return true })
	})
	if n := l.infos.Load(); n > 2 { // one can be from before the wait
		t.Errorf("the job did not see an answer: %d calls", n)
	}
}

// Each container list needs longer than a caller waits. The states still follow the engine, a temporary den goes, and
// the engine does not count as late meanwhile.
func TestEachListIsLate(t *testing.T) {
	shortLimits(t, time.Minute)
	readLimit = 3 * time.Second
	ctx := context.Background()
	l := &lagBackend{fakeBackend: seedImages(newFake())}
	r := newEngineTestRunner(t, tempHome(t), hangDeps(l, secondEngine()), Config{})
	a, b := denIn(t, r, "one", model.EngineDocker), denIn(t, r, "two", model.EngineDocker)
	tmp := createEphemeral(t, r, "tmp")
	l.set(0, callWait*3/2)
	stopOutside := func(id string) {
		if err := l.fakeBackend.Stop(ctx, stored(t, r, id).ContainerID, 0); err != nil {
			t.Fatal(err)
		}
	}
	stopOutside(a.ID)
	stopOutside(tmp.ID)
	waitFor(t, "the state of a den that stopped outside Knoll", func() bool { return listed(t, r, a.ID).State == model.StateStopped })
	waitFor(t, "the delete of the temporary den", func() bool { return isGone(r, tmp.ID) })
	if got := listed(t, r, b.ID); got.State != model.StateRunning {
		t.Fatalf("a den that runs shows %s %q", got.State, got.Error)
	}
	// The next looks do the same, and nobody waits for their lists.
	stopOutside(b.ID)
	r.engineMu.Lock()
	r.conns[model.EngineDocker].listAt = time.Time{}
	r.engineMu.Unlock()
	expireInfo(r)
	waitFor(t, "the state of the second den", func() bool {
		start := time.Now()
		got := listed(t, r, b.ID)
		if d := time.Since(start); d >= callWait {
			t.Errorf("the den list took %s", d)
		}
		if e, err := r.engine(ctx, model.EngineDocker); err != nil || e.slow {
			t.Errorf("the engine counts as late: %+v, %v", e, err)
		}
		return got.State == model.StateStopped
	})
	l.set(0, 0) // fast again: the lists of the callers count again
	r.engineMu.Lock()
	r.conns[model.EngineDocker].listAt = time.Time{}
	r.engineMu.Unlock()
	waitFor(t, "the end of the slow lists", func() bool {
		listed(t, r, b.ID)
		r.engineMu.Lock()
		defer r.engineMu.Unlock()
		return !r.conns[model.EngineDocker].slowList
	})
}

// The first look at an engine is late: the auto image update and the clean-up of old encoders start after it.
func TestFirstLookIsLate(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	fx := newReleaseFixture(t)
	home := tempHome(t)
	if err := configfile.Set(home, configImageUpdateMode, imageUpdateAuto); err != nil {
		t.Fatal(err)
	}
	h := newHang()
	h.images = map[string]bool{"knoll/desktop:0.0.1": true, "knoll/shell:0.0.1": true}
	h.hang("info")
	t.Cleanup(h.answer)
	d := hangDeps(h, secondEngine())
	d.release = fx.source
	back := make(chan struct{}, 10)
	r := newEngineTestRunner(t, home, d, Config{Version: testRelease, EngineBack: func() { back <- struct{}{} }})
	waitFor(t, "the silence", func() bool { return r.knownSilent(model.EngineDocker) })
	time.Sleep(callWait) // a job that waits for the engine gives up
	h.answer()
	waitStarted(t, h.fakeBackend)
	waitFor(t, "the image jobs", func() bool { return len(r.Jobs().List()) > 0 })
	for _, j := range r.Jobs().List() {
		waitJob(t, r, j.ID)
	}
	for len(back) > 0 {
		<-back
	}
	h.hang()
	expireInfo(r)
	waitFor(t, "the silence", func() bool { _, _ = r.Engines(context.Background()); return r.knownSilent(model.EngineDocker) })
	if len(back) != 0 {
		t.Error("the runner says that a silent engine is back")
	}
	h.answer()
	waitFor(t, "the note that the engine is back", func() bool { return len(back) > 0 })
}

// What waits for a late engine starts at its next answer, also when this is the answer to the first try, or to the try
// of a click on Check again.
func TestCloneRecoveryAfterALateAnswer(t *testing.T) {
	ctx := context.Background()
	const clone = "aaaaaaaaaaaa"
	for name, c := range map[string]struct {
		silent time.Duration
		again  bool
	}{"slow": {time.Minute, false}, "silent": {300 * time.Millisecond, false}, "silent, then Check again": {300 * time.Millisecond, true}} {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, c.silent)
			if c.again {
				tryLimit, readLimit = 3*time.Second, 5*time.Second // the answer comes in the first try after the click
			}
			h := newHang()
			h.fakeBackend = cloneFake()
			r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
			t.Cleanup(h.answer)
			waitStarted(t, h.fakeBackend)
			src := cloneSourceDen(t, r, h.fakeBackend, "dev")
			if _, err := r.Stop(ctx, src.ID); err != nil {
				t.Fatal(err)
			}
			partial := store.Record{Den: model.Den{ID: clone, Name: "dev-copy", Kind: model.KindShell, Engine: model.EngineDocker,
				Isolation: model.RuntimeRunc, Image: src.Image, State: model.StateCreating, CreatedAt: time.Now()}, Managed: true}
			data := cloneData{Name: "dev-copy", SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, Mode: "stop", RootFS: model.RootFSKeep,
				HomeVolume: true, SourceRunning: true, SourceStopped: true}
			if err := r.store.InsertClone(ctx, partial, nil, store.Clone{ID: clone, SourceID: src.ID, Direction: store.CloneLocal, Phase: phaseSnapshotted, Data: mustJSON(t, data)}); err != nil {
				t.Fatal(err)
			}
			h.hang()
			expireInfo(r)
			listed(t, r, src.ID) // waits callWait
			if c.silent < time.Minute {
				waitSilent(t, r, src.ID)
			}
			if err := inTime(t, "the recovery", func(ctx context.Context) error { return r.recoverCloneID(ctx, clone) }); err == nil {
				t.Fatal("the recovery did not wait for the engine")
			}
			if c.again {
				if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh}); err != nil {
					t.Fatal(err)
				}
			}
			h.answer()
			waitFor(t, "the end of the clone and the start of its source", func() bool {
				_, err := r.store.Clone(ctx, clone)
				return errors.Is(err, store.ErrCloneNotFound) && listed(t, r, src.ID).State == model.StateRunning
			})
		})
	}
}

// The user cancels a clone while its engine is late. The leftovers go when the engine answers.
func TestCancelACloneInASlowEngine(t *testing.T) {
	shortLimits(t, time.Minute)
	ctx := context.Background()
	h := newHang()
	h.fakeBackend = cloneFake()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	waitStarted(t, h.fakeBackend)
	src := cloneSourceDen(t, r, h.fakeBackend, "dev")
	block := make(chan struct{})
	h.mu.Lock()
	h.commitBlock = block
	h.mu.Unlock()
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the source", func() bool {
		c, err := h.fakeBackend.Inspect(ctx, src.ContainerID)
		return err == nil && !c.Running
	})
	h.hang("info")
	expireInfo(r)
	listed(t, r, src.ID) // waits callWait
	cctx, end := context.WithTimeout(ctx, 50*time.Millisecond)
	_, _ = r.Jobs().Cancel(cctx, res.Job.ID) // it cancels the job, and does not wait for its end here
	end()
	close(block)
	waitJob(t, r, res.Job.ID)
	h.answer()
	waitFor(t, "the end of the clone", func() bool {
		rows, err := r.store.Clones(ctx)
		all, lerr := r.List(ctx)
		return err == nil && lerr == nil && len(rows) == 0 && len(all) == 1 && all[0].State == model.StateRunning
	})
}

// Check again does not leave an engine that is only slow, also when it has no dens yet.
func TestCheckAgainInASlowEngine(t *testing.T) {
	shortLimits(t, time.Minute)
	hs, d := hangEndpoints(hostA, hostB)
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	t.Cleanup(hs[hostA].answer)
	waitStarted(t, hs[hostA].fakeBackend)
	hs[hostA].hang("info")
	expireInfo(r)
	for _, action := range []string{model.EngineActionRefresh, model.EngineActionSetDefault} {
		var e model.Engine
		mustInTime(t, action, func(ctx context.Context) (err error) {
			e, err = r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: action})
			return err
		})
		if e.Endpoint != hostA || e.Status != model.EngineRunning {
			t.Fatalf("%s: card %+v", action, e)
		}
	}
}

// lateManager is a built-in engine whose ping gives no answer when late is set.
type lateManager struct {
	*fakeEngine
	late atomic.Bool
}

func (m *lateManager) DockerHost(ctx context.Context) (string, error) {
	if m.late.Load() {
		return "", engine.ErrNoAnswer
	}
	return m.fakeEngine.DockerHost(ctx)
}

// The built-in engine is late, and its manager cannot say that it runs. Its card does not say "stopped".
func TestSlowBuiltinIsNotStopped(t *testing.T) {
	shortLimits(t, time.Minute)
	h := newHang()
	d := fakeDeps(seedImages(newFake()), nil, nil)
	inner := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if host == fakeBuiltinHost {
			return h, nil
		}
		return inner(host)
	}
	m := &lateManager{fakeEngine: &fakeEngine{status: model.EngineRunning}}
	d.builtin = m
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	b := denIn(t, r, "far", model.EngineBuiltin)
	m.late.Store(true)
	m.fakeEngine.mu.Lock()
	m.fakeEngine.status = model.EngineStopped // what the manager shows then
	m.fakeEngine.mu.Unlock()
	expireInfo(r)
	if e := engineByID(t, mustEngines(t, r), model.EngineBuiltin); e.Status != model.EngineRunning {
		t.Errorf("card %+v", e)
	}
	if got := listed(t, r, b.ID); got.State != model.StateRunning {
		t.Errorf("the den shows %s %q", got.State, got.Error)
	}
}
