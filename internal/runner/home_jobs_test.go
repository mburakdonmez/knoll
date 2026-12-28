package runner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// userThings puts a running container and two images of the user, not of Knoll, into f.
func userThings(f *fakeBackend) *fakeBackend {
	f.mu.Lock()
	f.images["example/db:1"], f.images["example/unused:1"] = true, true
	f.mu.Unlock()
	f.addContainer(backend.Container{ID: "userdb", Name: "db", Image: "example/db:1", ImageID: "sha256:example/db:1", Running: true})
	return f
}

func wantUserThings(t *testing.T, f *fakeBackend) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conts["userdb"] == nil || !f.images["example/db:1"] || !f.images["example/unused:1"] {
		t.Errorf("Knoll deleted things of the user: container there %v, images %v", f.conts["userdb"] != nil, f.images)
	}
}

func hasImage(f *fakeBackend, ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[ref]
}

// goBack waits until Knoll uses host again. List asks no engine on a node without dens.
func goBack(t *testing.T, r *Runner, host string) {
	t.Helper()
	waitFor(t, "the way back", func() bool {
		expireInfo(r)
		_, err := r.Engines(context.Background())
		return err == nil && dockerHost(r) == host
	})
}

// An image job ends in the engine where it started, also when Knoll goes back to another one meanwhile.
func TestImageJobStaysInItsEngine(t *testing.T) {
	shortWantedRetry(t, time.Millisecond)
	ref := images.Tag("shell")
	// start runs a job in the engine other, and changes to the engine own during the job.
	start := func(t *testing.T, source string) (r *Runner, own, other *fakeBackend, job string, unblock func()) {
		home := tempHome(t)
		own, other = userThings(newFake()), newFake()
		block := make(chan struct{})
		other.imageBlock, other.imageWaiting = block, make(chan string, 1)
		other.buildMakes = []string{layer1, layer2}
		setEndpoint(t, home, chosenHost)
		own.infoErr = awayErr("connection refused")
		fx := newReleaseFixture(t)
		d := twoEngines(own, other)
		d.release = fx.source
		r = newEngineTestRunner(t, home, d, Config{Version: testRelease})
		prepareImage(t, r, model.KindShell, source)
		<-other.imageWaiting
		kind := model.JobImageLoad
		if source == model.ImageSourceBuild {
			kind = model.JobImageBuild
		}
		setDown(r, own, false)
		goBack(t, r, chosenHost)
		return r, own, other, lastJob(t, r, kind, model.KindShell).ID, func() { close(block) }
	}
	t.Run("cancel of a build", func(t *testing.T) {
		r, own, other, job, _ := start(t, model.ImageSourceBuild)
		if _, err := r.Jobs().Cancel(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		waitJob(t, r, job)
		wantUserThings(t, own)
		if imgs, _ := other.AllImages(context.Background()); len(imgs) != 0 {
			t.Errorf("the job left %v in its own engine", imgs)
		}
	})
	t.Run("a load that ends well", func(t *testing.T) {
		r, own, other, job, unblock := start(t, model.ImageSourceRelease)
		unblock()
		if j := waitJob(t, r, job); j.State != model.JobDone || !hasImage(other, ref) {
			t.Errorf("job %+v, image there: %v", j, hasImage(other, ref))
		}
		wantUserThings(t, own)
	})
	t.Run("stop of Knoll during a build", func(t *testing.T) {
		r, own, other, _, _ := start(t, model.ImageSourceBuild)
		r.Close()
		wantUserThings(t, own)
		if imgs, _ := other.AllImages(context.Background()); len(imgs) != 0 {
			t.Errorf("the job left %v in its own engine", imgs)
		}
	})
}

// One socket path leads to another engine during a job. Then the undo of the job deletes nothing.
func TestUndoInAnotherEngineDeletesNothing(t *testing.T) {
	ctx := context.Background()
	t.Run("build", func(t *testing.T) {
		for _, end := range []string{"cancel", "failure"} {
			own, other := newFake(), userThings(newFake())
			block := make(chan struct{})
			own.imageBlock, own.imageWaiting = block, make(chan string, 1)
			own.buildErr = errors.New("exit code 100")
			socket := newSocket(own)
			r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
			st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
			<-own.imageWaiting
			socket.set(other)
			if end == "failure" {
				close(block)
			} else if _, err := r.Jobs().Cancel(ctx, st.JobID); err != nil {
				t.Fatal(err)
			}
			waitJob(t, r, st.JobID)
			wantUserThings(t, other)
		}
	})
	t.Run("the engine changes before the first delete", func(t *testing.T) {
		own, other := newFake(), userThings(newFake())
		block := make(chan struct{})
		own.imageBlock, own.imageWaiting = block, make(chan string, 1)
		own.buildMakes, own.buildErr = []string{layer1, layer2}, errors.New("exit code 100")
		other.untagged[layer1], other.untagged[layer2] = time.Now(), time.Now()
		socket := newSocket(own)
		r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
		st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
		<-own.imageWaiting
		own.mu.Lock()
		own.listed = func() { socket.set(other) }
		own.mu.Unlock()
		close(block)
		waitJob(t, r, st.JobID)
		wantUserThings(t, other)
		if len(other.untagged) != 2 {
			t.Errorf("Knoll deleted layers of the other engine: left %v", other.untagged)
		}
	})
	t.Run("clone", func(t *testing.T) {
		own, target, third := cloneFake(), cloneFake(), userThings(newFake())
		socket := newSocket(target)
		d := fakeDeps(own, target, &fakeEngine{status: model.EngineRunning})
		dial := d.dial
		d.dial = func(host string) (backend.Backend, error) {
			if host == fakeBuiltinHost {
				return socket, nil
			}
			return dial(host)
		}
		d.dialTLS = func(host, _ string) (backend.Backend, error) { return d.dial(host) }
		r := newEngineTestRunner(t, tempHome(t), d, Config{})
		src := cloneSourceDen(t, r, own, "dev")
		target.loadGate = func() func() { return func() { socket.set(third) } }
		_, j := runClone(t, r, src.ID, model.CloneRequest{Engine: model.EngineBuiltin, Isolation: model.RuntimeRunc})
		if j.State != model.JobFailed {
			t.Fatalf("job %+v", j)
		}
		wantUserThings(t, third)
	})
	t.Run("import", func(t *testing.T) {
		// tagged: the other engine has the image of the archive, and the user gave it a tag.
		for _, tagged := range []bool{false, true} {
			own, target, other := cloneFake(), cloneFake(), userThings(newFake())
			socket := newSocket(own)
			r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
			archive := exportArchive(t, r, cloneSourceDen(t, r, own, "dev").ID, false)
			useEngine(t, r, socket, target)
			target.loadGate = func() func() {
				return func() {
					target.mu.Lock()
					var refs []string
					for ref := range target.images {
						if strings.HasPrefix(ref, cloneRepository) {
							refs = append(refs, ref)
						}
					}
					target.mu.Unlock()
					if len(refs) != 1 {
						t.Errorf("loaded %v", refs)
					} else if tagged {
						other.mu.Lock()
						other.images[refs[0]], other.ids = true, map[string]string{"example/unused:1": "sha256:" + refs[0]}
						other.mu.Unlock()
					}
					socket.set(other)
				}
			}
			if _, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{Name: "in"}); err == nil {
				t.Error("the import worked")
			}
			wantUserThings(t, other)
		}
	})
}

// Without an identity Knoll cannot know which engine answers: the undo removes only the tag that the job made.
func TestUndoWithoutIdentity(t *testing.T) {
	own := newFake()
	own.newIdentity = true
	buildLeftovers(own)
	own.buildErr = errors.New("exit code 100")
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
	st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	waitJob(t, r, st.JobID)
	if hasImage(own, images.Tag("shell")) {
		t.Error("the tag of the job is still there")
	}
	own.mu.Lock()
	defer own.mu.Unlock()
	if own.untagged[baseImage].IsZero() || own.untagged[layer2].IsZero() || own.conts["userc"] == nil {
		t.Errorf("untagged %v: Knoll cannot prove that these are from the job", own.untagged)
	}
}

// The removal of old image versions looks at the dens of the engine of the job, not at the engine in use now.
func TestCleanupKeepsTheImagesOfItsEngine(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	const old = images.Repository + "shell:old"
	own.images[old] = true
	r := newEngineTestRunner(t, tempHome(t), twoEngines(own, other), Config{})
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
		t.Fatal(err)
	}
	b := shellDen(t, r, "dev")
	rec := stored(t, r, b.ID)
	rec.Image = old
	if err := errors.Join(r.store.Delete(ctx, b.ID), r.store.Insert(ctx, rec)); err != nil {
		t.Fatal(err)
	}
	// The job holds the connection to own. Then the user selects the other engine.
	_, be, info, err := r.engineBackend(ctx, model.EngineDocker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: fakeDockerHost}); err != nil {
		t.Fatal(err)
	}
	r.img.cleanup(ctx, model.EngineDocker, be, info.Identity, model.KindShell)
	if !hasImage(own, old) {
		t.Error("the image of a den is gone")
	}
}

// endpoints are Docker endpoints whose order and selection a test can change.
type endpoints struct {
	mu    sync.Mutex
	cands []docker.Candidate
	bes   map[string]*fakeBackend
}

func newEndpoints(hosts ...string) *endpoints {
	e := &endpoints{bes: map[string]*fakeBackend{}}
	for i, h := range hosts {
		f := seedImages(newFake())
		f.seq = 1000 * i
		e.bes[h] = f
		e.cands = append(e.cands, docker.Candidate{Host: h, Source: "socket"})
	}
	return e
}

func (e *endpoints) set(cands ...docker.Candidate) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cands = cands
}

func (e *endpoints) deps() deps {
	d := fakeDeps(nil, nil, nil)
	dial := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if f := e.bes[host]; f != nil {
			return f, nil
		}
		return dial(host)
	}
	d.candidates = func(custom string) []docker.Candidate {
		e.mu.Lock()
		defer e.mu.Unlock()
		if custom != "" {
			return append([]docker.Candidate{{Host: custom, Source: "custom endpoint", Selected: true, Named: true}}, e.cands...)
		}
		return slices.Clone(e.cands)
	}
	return d
}

func shortWantedRetry(t *testing.T, d time.Duration) {
	old := wantedRetry
	wantedRetry = d
	t.Cleanup(func() { wantedRetry = old })
}

// Knoll goes back to an endpoint that it lost, or that the user selected, and to no other one.
func TestWayBack(t *testing.T) {
	shortWantedRetry(t, time.Millisecond)
	const a, b, c = "unix:///fake/a.sock", "unix:///fake/b.sock", "unix:///fake/c.sock"
	look := func(t *testing.T, r *Runner) {
		t.Helper()
		expireInfo(r)
		if _, err := r.Engines(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	stays := func(t *testing.T, r *Runner, host string) {
		t.Helper()
		for range 5 {
			look(t, r)
			time.Sleep(20 * time.Millisecond)
			if h := dockerHost(r); h != host {
				t.Fatalf("Knoll uses %s, want %s", h, host)
			}
		}
	}
	down := func(r *Runner, f *fakeBackend, down bool) {
		setDown(r, f, down)
		if down {
			_, _ = r.Engines(context.Background())
		}
	}
	t.Run("a lost endpoint that nobody selected", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		den := shellDen(t, r, "dev")
		before := stored(t, r, den.ID)
		down(r, e.bes[a], true)
		wantElsewhere(t, r, before)
		stays(t, r, b)
		down(r, e.bes[a], false)
		goBack(t, r, a)
		if got := getDen(t, r, den.ID); got.State != model.StateRunning || got.EngineOther {
			t.Fatalf("den shows %s %q", got.State, got.Error)
		}
		stays(t, r, a)
	})
	t.Run("a selected endpoint that did not answer at the start", func(t *testing.T) {
		e := newEndpoints(a, b, c)
		e.set(docker.Candidate{Host: a, Source: "docker context dev", Selected: true}, docker.Candidate{Host: b}, docker.Candidate{Host: c})
		e.bes[a].infoErr = awayErr("down")
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		stays(t, r, b)
		down(r, e.bes[b], true) // the selected endpoint stays the wanted one
		stays(t, r, c)
		down(r, e.bes[b], false)
		stays(t, r, c)
		down(r, e.bes[a], false)
		goBack(t, r, a)
		stays(t, r, a)
	})
	t.Run("a change of the Docker context", func(t *testing.T) {
		e := newEndpoints(a, b)
		e.set(docker.Candidate{Host: a, Source: "docker context one", Selected: true}, docker.Candidate{Host: b})
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		e.set(docker.Candidate{Host: b, Source: "docker context two", Selected: true}, docker.Candidate{Host: a})
		stays(t, r, a)
	})
	// Only an endpoint that the user named for Knoll takes it away from an engine with dens.
	t.Run("a Docker context whose engine starts later", func(t *testing.T) {
		e := newEndpoints(a, b)
		e.set(docker.Candidate{Host: a, Source: "docker context dev", Selected: true}, docker.Candidate{Host: b})
		e.bes[a].infoErr = awayErr("down")
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		den := shellDen(t, r, "dev")
		down(r, e.bes[a], false)
		stays(t, r, b)
		if got := getDen(t, r, den.ID); got.State != model.StateRunning || got.EngineOther {
			t.Fatalf("den shows %s %q", got.State, got.Error)
		}
		if err := r.Delete(context.Background(), den.ID); err != nil {
			t.Fatal(err)
		}
		goBack(t, r, a)
	})
	t.Run("the user works in the other engine", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		down(r, e.bes[a], true)
		shellDen(t, r, "dev")
		down(r, e.bes[a], false)
		stays(t, r, b)
	})
	t.Run("dens in both engines", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		inA := stored(t, r, shellDen(t, r, "one").ID)
		down(r, e.bes[a], true)
		shellDen(t, r, "two")
		down(r, e.bes[a], false)
		stays(t, r, b)
		wantElsewhere(t, r, inA)
		es, err := r.Engines(context.Background())
		if err != nil || len(es[0].OtherEngines) != 1 || es[0].OtherEngines[0] != (model.OtherEngine{Dens: 1, Endpoint: a}) {
			t.Fatalf("other engines %+v, %v", es, err)
		}
	})
	t.Run("a creation in the other engine", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		down(r, e.bes[a], true)
		block := make(chan struct{})
		e.bes[b].startBlock = block
		den, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
		if err != nil {
			t.Fatal(err)
		}
		down(r, e.bes[a], false)
		stays(t, r, b)
		close(block)
		waitState(t, r, den.ID, model.StateRunning)
	})
	t.Run("a named endpoint, with dens in the other engine", func(t *testing.T) {
		e := newEndpoints(a, b)
		e.set(docker.Candidate{Host: a, Source: "DOCKER_HOST", Selected: true, Named: true}, docker.Candidate{Host: b})
		e.bes[a].infoErr = awayErr("down")
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		inB := stored(t, r, shellDen(t, r, "dev").ID)
		down(r, e.bes[a], false)
		goBack(t, r, a)
		wantElsewhere(t, r, inB)
	})
	t.Run("the user selects an endpoint", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		down(r, e.bes[a], true)
		if _, err := r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: b}); err != nil {
			t.Fatal(err)
		}
		down(r, e.bes[a], false)
		stays(t, r, b)
	})
	t.Run("Check again finds another engine", func(t *testing.T) {
		e := newEndpoints(a, b)
		r := newEngineTestRunner(t, tempHome(t), e.deps(), Config{})
		look(t, r)
		e.bes[a].mu.Lock()
		e.bes[a].infoErr = awayErr("down") // Knoll did not see it yet
		e.bes[a].mu.Unlock()
		if _, err := r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh}); err != nil {
			t.Fatal(err)
		}
		if h := dockerHost(r); h != b {
			t.Fatalf("Knoll uses %s", h)
		}
		down(r, e.bes[a], false)
		goBack(t, r, a)
	})
}

// ctxBackend is an engine whose info call ends with its context, as in a real client.
type ctxBackend struct{ *fakeBackend }

func (b ctxBackend) Info(ctx context.Context) (backend.EngineInfo, error) {
	if err := ctx.Err(); err != nil {
		return backend.EngineInfo{}, err
	}
	return b.fakeBackend.Info(ctx)
}

// A call that its caller canceled says nothing about the engine: Knoll stays there, also when another one answers.
func TestCanceledCallKeepsTheEngine(t *testing.T) {
	first, second := seedImages(newFake()), ctxBackend{secondEngine()}
	first.infoErr = awayErr("down")
	d := twoEngines(second, first)
	d.candidates = func(string) []docker.Candidate {
		return []docker.Candidate{{Host: fakeDockerHost}, {Host: chosenHost}}
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	waitStarted(t, second.fakeBackend)
	setDown(r, first, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := r.engineBackend(ctx, model.EngineDocker); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if _, err := r.Engines(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h := dockerHost(r); h != chosenHost {
		t.Fatalf("Knoll went to %s", h)
	}
}

// A gVisor job is for the engine in use when the user started it. While it waits, Knoll goes to no other engine.
func TestGVisorJobKeepsItsEngine(t *testing.T) {
	shortWantedRetry(t, time.Millisecond)
	ctx := context.Background()
	setup := func(t *testing.T) (x *orbFixture, own *fakeBackend, job string, open func()) {
		x = newOrbFixture(t, userDockerJSON)
		own = secondEngine()
		own.info.Runtimes = []string{"runc"}
		dial := x.r.deps.dial
		x.r.deps.dial = func(host string) (backend.Backend, error) {
			if host == chosenHost {
				return own, nil
			}
			return dial(host)
		}
		x.docker(t)
		gate := make(chan struct{})
		var once sync.Once
		open = func() { once.Do(func() { close(gate) }) }
		t.Cleanup(open)
		if _, err := x.r.enqueue(jobs.Spec{Kind: model.JobImageBuild, Title: "busy", Engine: model.EngineDocker, Target: "busy", Heavy: true, Key: "busy",
			Run: x.r.jobRun(func(context.Context, func(*model.Progress)) error { <-gate; return nil })}); err != nil {
			t.Fatal(err)
		}
		e, err := x.r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionAddGVisor})
		if err != nil {
			t.Fatal(err)
		}
		return x, own, e.JobID, open
	}
	t.Run("no way back while the job waits", func(t *testing.T) {
		x, _, job, open := setup(t)
		x.r.engineMu.Lock()
		x.r.wanted = wantedEndpoint{host: chosenHost}
		x.r.engineMu.Unlock()
		for range 5 {
			expireInfo(x.r)
			if _, err := x.r.Engines(ctx); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
			if h := dockerHost(x.r); h != fakeDockerHost {
				t.Fatalf("Knoll went to %s", h)
			}
		}
		open()
		if j := waitJob(t, x.r, job); j.State != model.JobDone || x.restartCount() != 1 {
			t.Fatalf("job %s %s, %d restarts", j.State, j.Error, x.restartCount())
		}
		goBack(t, x.r, chosenHost)
	})
	t.Run("the user selects another engine", func(t *testing.T) {
		x, _, job, open := setup(t)
		if _, err := x.r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
			t.Fatal(err)
		}
		open()
		waitFor(t, "the end of the job or a restart", func() bool { j, _ := x.r.Jobs().Get(job); return ended(j.State) || x.restartCount() > 0 })
		j, _ := x.r.Jobs().Get(job)
		if j.State != model.JobFailed || !strings.Contains(j.Error, "another Docker engine") || x.restartCount() != 0 {
			t.Errorf("job %s %q, %d restarts", j.State, j.Error, x.restartCount())
		}
		if b, _ := os.ReadFile(x.cfg); string(b) != userDockerJSON {
			t.Errorf("the daemon config changed: %s", b)
		}
		if !ended(j.State) {
			_, _ = x.r.Jobs().Cancel(ctx, job)
		}
	})
}

// The engine in use stops and the engine of the den answers. The delete that sees this first deletes the container.
func TestDeleteWhenTheOtherEngineStops(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	setEndpoint(t, home, chosenHost)
	r := newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	b := shellDen(t, r, "dev")
	before := stored(t, r, b.ID)
	setDown(r, own, true)
	wantElsewhere(t, r, before)
	own.mu.Lock()
	own.infoErr = nil
	own.mu.Unlock()
	setDown(r, other, true)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if !isGone(r, b.ID) || denContainer(own, b.ID) != nil {
		t.Fatalf("record gone %v, container there %v", isGone(r, b.ID), denContainer(own, b.ID) != nil)
	}
}

// A creation that ends while Knoll compares the dens with the engine is not an interrupted one.
func TestCreationEndsDuringReconcile(t *testing.T) {
	ctx := context.Background()
	own := seedImages(newFake())
	block := make(chan struct{})
	own.startBlock = block
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the container", func() bool { return stored(t, r, b.ID).ContainerID != "" })
	var once sync.Once
	own.mu.Lock()
	own.listed = func() {
		once.Do(func() {
			close(block)
			for end := time.Now().Add(5 * time.Second); r.isCreating(b.ID) && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
		})
	}
	own.mu.Unlock()
	r.engineMu.Lock()
	clear(r.conns[model.EngineDocker].reconciled) // as after a change of the engine
	r.engineMu.Unlock()
	expireInfo(r)
	if _, err := r.Engines(ctx); err != nil {
		t.Fatal(err)
	}
	if rec := stored(t, r, b.ID); r.isCreating(b.ID) || rec.State != model.StateRunning || rec.Error != "" || rec.ContainerID == "" {
		t.Fatalf("the record: %s %q, container %q", rec.State, rec.Error, rec.ContainerID)
	}
}

// What only takes access away needs no engine, so it works for a den elsewhere. What gives access does not.
func TestTakeAccessAwayElsewhere(t *testing.T) {
	shortEntranceTimes(t)
	ctx := context.Background()
	team := WithSecretsGrant(WithLink(ctx, "team"), testGrant, testUser)
	own, other := seedImages(newFake()), secondEngine()
	own.ports = map[int]string{5432: echoListener(t), 6379: echoListener(t)}
	own.execHook = procListening(5432)
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	db, app := linkDen(t, r, "team", model.CreateDenRequest{Name: "db"}), linkDen(t, r, "team", model.CreateDenRequest{Name: "app"})
	conns := map[int]PortConn{}
	for _, port := range []int{5432, 6379} {
		if _, err := r.SetPort(ctx, db.ID, port, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
			t.Fatal(err)
		}
		c, err := r.OpenPort(ctx, db.ID, port, PortTunnel, 0)
		if err != nil {
			t.Fatal(err)
		}
		conns[port] = c
	}
	var ents []model.Entrance
	for range 2 {
		e, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent, CreatedBy: "cli"}, "")
		if err != nil {
			t.Fatal(err)
		}
		waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)
		ents = append(ents, e)
	}
	one, two := model.SecretRef{Secret: "one", Env: "ONE"}, model.SecretRef{Secret: "two", Env: "TWO"}
	rec := stored(t, r, db.ID)
	rec.Secrets, rec.SecretsGrant, rec.SecretsBy = []model.SecretRef{one, two}, testGrant, testUser
	if err := r.store.SetSecrets(ctx, db.ID, rec.Secrets, testGrant, testUser); err != nil {
		t.Fatal(err)
	}
	useEngine(t, r, socket, other)

	on, off := true, false
	setPort := func(port int, enabled *bool) error {
		_, err := r.SetPort(ctx, db.ID, port, model.PortProtocolTCP, model.PortRequest{Enabled: enabled}, "local")
		return err
	}
	patch := func(id string, running *bool) error {
		_, err := r.UpdateEntrance(ctx, app.ID, id, model.EntrancePatch{Running: running})
		return err
	}
	secrets := func(refs ...model.SecretRef) error {
		_, err := r.SetSecrets(team, db.ID, model.DenSecretsRequest{Secrets: refs})
		return err
	}
	works := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	works("disable a port", setPort(5432, &off))
	works("delete a port", r.DeletePort(ctx, db.ID, 6379, model.PortProtocolTCP))
	works("stop an entrance", patch(ents[0].ID, &off))
	works("delete an entrance", r.DeleteEntrance(ctx, app.ID, ents[1].ID))
	works("detach one secret", secrets(two))
	if got := stored(t, r, db.ID).Secrets; !slices.Equal(got, []model.SecretRef{two}) {
		t.Errorf("secrets %v", got)
	}
	works("detach all secrets", secrets())
	for port, c := range conns {
		select {
		case <-c.Done():
		case <-time.After(2 * time.Second):
			t.Errorf("the connection to port %d is still open", port)
		}
	}
	wantDetail(t, "enable a port", setPort(5432, &on), model.DetailEngineOther)
	wantDetail(t, "add a disabled port", setPort(7000, &off), model.DetailEngineOther)
	wantDetail(t, "start an entrance", patch(ents[0].ID, &on), model.DetailEngineOther)
	wantDetail(t, "attach a secret", secrets(one), model.DetailEngineOther)
	wantElsewhere(t, r, rec)

	useEngine(t, r, socket, own)
	if got := getDen(t, r, db.ID); got.State != model.StateRunning || len(got.Ports) != 0 || len(got.Secrets) != 0 {
		t.Errorf("den %s, ports %v, secrets %v", got.State, got.Ports, got.Secrets)
	}
	time.Sleep(5 * entranceTick)
	es, err := r.DenEntrances(ctx, app.ID)
	if err != nil || len(es) != 1 || es[0].State != model.ForwardStopped {
		t.Errorf("entrances %+v, %v", es, err)
	}
}

// An id that was removed from Knoll only belongs to the den that can come back.
func TestCloneInRefusesAForgottenID(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	b := linkDen(t, r, "team", model.CreateDenRequest{Name: "dev"})
	useEngine(t, r, socket, other)
	if err := r.Forget(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	m := model.CloneManifest{CloneID: b.ID, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Engine: model.EngineDocker, Image: images.Tag("shell")}}
	if _, err := r.PrepareCloneIn(WithCloneGrant(WithLink(ctx, "second"), b.ID), m); Code(err) != model.ErrConflict {
		t.Errorf("prepare = %v, want a conflict", err)
	}
	if !isGone(r, b.ID) {
		t.Error("the id is in use")
	}
}

// Knoll 0.3.1 stopped during a creation. Knoll cannot know if a container exists, and says only that.
func TestInterruptedCreationOfAnOldVersion(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own := seedImages(newFake())
	r := newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	recs := map[string]store.Record{}
	for id, state := range map[string]model.DenState{"aaaaaaaaaaaa": model.StateCreating, "bbbbbbbbbbbb": model.StateError} {
		rec := store.Record{Den: model.Den{ID: id, Name: "old-" + id[:1], Kind: model.KindShell, Engine: model.EngineDocker,
			Isolation: "runc", Image: "x", State: state, CreatedAt: time.Now()}}
		if state == model.StateError {
			rec.Error = msgInterrupted
		}
		if err := r.store.Insert(ctx, rec); err != nil {
			t.Fatal(err)
		}
		recs[id] = rec
	}
	r.Close()
	r = newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	for id := range recs {
		got := getDen(t, r, id)
		if !strings.Contains(got.Error, "creation of this den was interrupted") || !strings.Contains(got.Error, "--forget") || strings.Contains(got.Error, "files stay") {
			t.Errorf("den %s shows %q", got.Name, got.Error)
		}
		err := r.Delete(ctx, id)
		wantDetail(t, "delete", err, model.DetailEngineOther)
		if err != nil && strings.Contains(err.Error(), "files stay") {
			t.Errorf("delete: %v", err)
		}
		if err := r.Forget(ctx, id); err != nil {
			t.Errorf("forget: %v", err)
		}
	}
}
