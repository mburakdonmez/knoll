package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// hangBackend is an engine that can take calls and not answer them. A call that hangs ends with its context, or goes on
// when the engine answers again.
type hangBackend struct {
	*fakeBackend
	hmu   sync.Mutex
	hangs map[string]chan struct{} // name of the call, "" for all
	lost  bool                     // a create that hangs makes the container first: only its answer is lost
	now   map[string]int           // calls that hang
	most  map[string]int
}

func newHang() *hangBackend {
	return &hangBackend{fakeBackend: seedImages(newFake()), hangs: map[string]chan struct{}{}, now: map[string]int{}, most: map[string]int{}}
}

// hang stops the answers to the calls with these names, or to all calls.
func (h *hangBackend) hang(names ...string) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if len(names) == 0 {
		names = []string{""}
	}
	for _, n := range names {
		if h.hangs[n] == nil {
			h.hangs[n] = make(chan struct{})
		}
	}
}

func (h *hangBackend) answer() {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	for n, ch := range h.hangs {
		close(ch)
		delete(h.hangs, n)
	}
}

func (h *hangBackend) hanging(name string) int {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	return h.now[name]
}

func (h *hangBackend) wait(ctx context.Context, name string) error {
	h.hmu.Lock()
	ch := h.hangs[""]
	if own := h.hangs[name]; own != nil {
		ch = own
	}
	if ch == nil {
		h.hmu.Unlock()
		return ctx.Err()
	}
	h.now[name]++
	h.most[name] = max(h.most[name], h.now[name])
	h.hmu.Unlock()
	defer func() {
		h.hmu.Lock()
		h.now[name]--
		h.hmu.Unlock()
	}()
	return waitCall(ctx, ch)
}

func hung[T any](h *hangBackend, ctx context.Context, name string, call func() (T, error)) (T, error) {
	if err := h.wait(ctx, name); err != nil {
		var none T
		return none, err
	}
	return call()
}

func (h *hangBackend) Info(ctx context.Context) (backend.EngineInfo, error) {
	return hung(h, ctx, "info", func() (backend.EngineInfo, error) { return h.fakeBackend.Info(ctx) })
}

func (h *hangBackend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	return hung(h, ctx, "list", func() ([]backend.Container, error) { return h.fakeBackend.List(ctx, labels) })
}

func (h *hangBackend) Inspect(ctx context.Context, id string) (backend.Container, error) {
	return hung(h, ctx, "inspect", func() (backend.Container, error) { return h.fakeBackend.Inspect(ctx, id) })
}

func (h *hangBackend) ListImages(ctx context.Context, repository string) ([]backend.Image, error) {
	return hung(h, ctx, "images", func() ([]backend.Image, error) { return h.fakeBackend.ListImages(ctx, repository) })
}

func (h *hangBackend) Stats(ctx context.Context, id string) (backend.ContainerStats, error) {
	return hung(h, ctx, "stats", func() (backend.ContainerStats, error) { return h.fakeBackend.Stats(ctx, id) })
}

func (h *hangBackend) DiskUsage(ctx context.Context) (backend.DiskUsage, error) {
	return hung(h, ctx, "disk", func() (backend.DiskUsage, error) { return h.fakeBackend.DiskUsage(ctx) })
}

func (h *hangBackend) Exec(ctx context.Context, id string, o backend.ExecOptions) (backend.ExecResult, error) {
	return hung(h, ctx, "exec", func() (backend.ExecResult, error) { return h.fakeBackend.Exec(ctx, id, o) })
}

func (h *hangBackend) Listen(ctx context.Context, id string, spec backend.ListenSpec) (backend.Listener, error) {
	return hung(h, ctx, "listen", func() (backend.Listener, error) { return h.fakeBackend.Listen(ctx, id, spec) })
}

func (h *hangBackend) Create(ctx context.Context, spec backend.Spec) (string, error) {
	h.hmu.Lock()
	lost := h.lost
	h.hmu.Unlock()
	if !lost {
		return hung(h, ctx, "create", func() (string, error) { return h.fakeBackend.Create(ctx, spec) })
	}
	if _, err := h.fakeBackend.Create(ctx, spec); err != nil {
		return "", err
	}
	_ = h.wait(ctx, "create")
	return "", fmt.Errorf("%w: the connection closed", backend.ErrUnavailable)
}

func (h *hangBackend) call(ctx context.Context, name string, call func() error) error {
	_, err := hung(h, ctx, name, func() (struct{}, error) { return struct{}{}, call() })
	return err
}

func (h *hangBackend) Start(ctx context.Context, id string) error {
	return h.call(ctx, "start", func() error { return h.fakeBackend.Start(ctx, id) })
}

func (h *hangBackend) Stop(ctx context.Context, id string, grace time.Duration) error {
	return h.call(ctx, "stop", func() error { return h.fakeBackend.Stop(ctx, id, grace) })
}

func (h *hangBackend) Remove(ctx context.Context, id string) error {
	return h.call(ctx, "remove", func() error { return h.fakeBackend.Remove(ctx, id) })
}

func (h *hangBackend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	return h.call(ctx, "volumes", func() error { return h.fakeBackend.RemoveVolumes(ctx, labels) })
}

// inTime runs a call that must not wait for a silent engine. The limit is far above the limits of shortLimits, and the
// old code never came back.
func inTime(t *testing.T, what string, call func(ctx context.Context) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		cancel()
		t.Fatalf("%s waits for an engine that does not answer", what)
		return nil
	}
}

func mustInTime(t *testing.T, what string, call func(ctx context.Context) error) {
	t.Helper()
	if err := inTime(t, what, call); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// wantSilent checks the 409 of a call on a den whose engine does not answer.
func wantSilent(t *testing.T, what string, err error) {
	t.Helper()
	wantDetail(t, what, err, model.DetailEngineNotReady)
	if err != nil && (!strings.Contains(err.Error(), "does not answer") || strings.Contains(err.Error(), "not running")) {
		t.Errorf("%s = %v, want a text that the runtime does not answer", what, err)
	}
}

// waitEngine waits until Knoll knows an engine that answers. Its first look can need more time than the short limits of
// a test, and a call that comes before its end fails. An empty name is the first engine that answers: name it when the
// test has two.
func waitEngine(t *testing.T, r *Runner, engine string) {
	t.Helper()
	waitFor(t, "the first look at the engine", func() bool { _, err := r.readyEngine(context.Background(), engine); return err == nil })
}

// denIn makes a den in an engine that answers.
func denIn(t *testing.T, r *Runner, name, engine string) model.Den {
	t.Helper()
	waitEngine(t, r, engine)
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Name: name, Engine: engine, Env: map[string]string{"KEY": "value"}})
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

// hangDeps has the engine h for Docker and another one for the built-in runtime.
func hangDeps(h backend.Backend, builtin *fakeBackend) deps {
	d := fakeDeps(newFake(), builtin, &fakeEngine{status: model.EngineRunning})
	inner := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if host == fakeDockerHost {
			return h, nil
		}
		return inner(host)
	}
	return d
}

func listed(t *testing.T, r *Runner, id string) model.Den {
	t.Helper()
	var out model.Den
	mustInTime(t, "the den list", func(ctx context.Context) error {
		bs, err := r.List(ctx)
		if i := slices.IndexFunc(bs, func(b model.Den) bool { return b.ID == id }); i >= 0 {
			out = bs[i]
		} else if err == nil {
			err = fmt.Errorf("den %s is not in the list", id)
		}
		return err
	})
	return out
}

// waitSilent waits until the list says that the engine of a den does not answer.
func waitSilent(t *testing.T, r *Runner, id string) model.Den {
	t.Helper()
	var b model.Den
	waitFor(t, "a den that says that its runtime does not answer", func() bool {
		b = listed(t, r, id)
		return b.State == model.StateStopped && b.Error == "The Docker runtime does not answer."
	})
	return b
}

// One engine takes calls and does not answer them, or not all of them. Everything else goes on, and nothing is lost.
func TestSilentEngineHoldsUpNothing(t *testing.T) {
	for name, calls := range map[string][]string{"all calls": nil, "info": {"info"}, "list": {"list"}} {
		t.Run(name, func(t *testing.T) {
			shortLimits(t, 600*time.Millisecond)
			ctx := context.Background()
			h, other := newHang(), secondEngine()
			r := newEngineTestRunner(t, tempHome(t), hangDeps(h, other), Config{})
			t.Cleanup(h.answer)
			own, off, far := denIn(t, r, "own", model.EngineDocker), denIn(t, r, "off", model.EngineDocker), denIn(t, r, "far", model.EngineBuiltin)
			stopDens(t, r, off)
			if _, err := r.SetPort(ctx, own.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
				t.Fatal(err)
			}
			before, beforeOff := stored(t, r, own.ID), stored(t, r, off.ID)
			h.hang(calls...)
			expireInfo(r)

			if b := waitSilent(t, r, own.ID); len(b.Ports) != 1 {
				t.Errorf("the den shows %+v", b)
			}
			if b := listed(t, r, far.ID); b.State != model.StateRunning {
				t.Fatalf("the den of the other runtime shows %s %q", b.State, b.Error)
			}
			mustInTime(t, "exec in the other runtime", func(ctx context.Context) error {
				_, err := r.Exec(ctx, far.ID, model.ExecRequest{Shell: "true"})
				return err
			})
			mustInTime(t, "stop in the other runtime", func(ctx context.Context) error { _, err := r.Stop(ctx, far.ID); return err })
			mustInTime(t, "start in the other runtime", func(ctx context.Context) error { _, err := r.Start(ctx, far.ID); return err })
			mustInTime(t, "the node info", func(ctx context.Context) error {
				n, err := r.Info(ctx)
				if err == nil && (n.Engine(model.EngineDocker).Ready || !n.Engine(model.EngineBuiltin).Ready || n.Dens.Total != 3) {
					t.Errorf("node info %+v", n)
				}
				return err
			})
			mustInTime(t, "the engine list", func(ctx context.Context) error {
				es, err := r.Engines(ctx)
				if err != nil {
					return err
				}
				d := engineByID(t, es, model.EngineDocker)
				if d.Status != model.EngineNotFound || !strings.Contains(d.Detail, "does not answer") || d.Endpoint != fakeDockerHost ||
					!slices.Equal(d.Actions, []string{model.EngineActionRefresh}) || d.Dens.Total != 2 {
					t.Errorf("docker card %+v", d)
				}
				if b := engineByID(t, es, model.EngineBuiltin); b.Status != model.EngineRunning {
					t.Errorf("built-in card %+v", b)
				}
				return nil
			})
			mustInTime(t, "the metrics", func(ctx context.Context) error {
				r.collect(ctx)
				_, err := r.MetricsCurrent(ctx)
				return err
			})
			mustInTime(t, "the sweep of temporary dens", func(ctx context.Context) error { r.sweepDeleteOnStop(ctx); return nil })
			for what, call := range map[string]func(ctx context.Context) error{
				"start":   func(ctx context.Context) error { _, err := r.Start(ctx, off.ID); return err },
				"stop":    func(ctx context.Context) error { _, err := r.Stop(ctx, own.ID); return err },
				"restart": func(ctx context.Context) error { _, err := r.Restart(ctx, own.ID); return err },
				"exec": func(ctx context.Context) error {
					_, err := r.Exec(ctx, own.ID, model.ExecRequest{Shell: "true"})
					return err
				},
				"delete": func(ctx context.Context) error { return r.Delete(ctx, own.ID) },
				"images": func(ctx context.Context) error { _, err := r.Images(ctx, model.EngineDocker); return err },
				"create": func(ctx context.Context) error {
					_, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Engine: model.EngineDocker})
					return err
				},
				"clone": func(ctx context.Context) error { _, err := r.Clone(ctx, own.ID, model.CloneRequest{}); return err },
			} {
				wantSilent(t, what, inTime(t, what, call))
			}
			sameRecord(t, r, before)
			sameRecord(t, r, beforeOff)

			h.answer()
			waitFor(t, "the true states", func() bool {
				return listed(t, r, own.ID).State == model.StateRunning && listed(t, r, off.ID).Error == ""
			})
			wantBack(t, r, own.ID)
			sameRecord(t, r, before)
			sameRecord(t, r, beforeOff)
			if h.count() != 2 {
				t.Errorf("%d containers in the engine, want 2", h.count())
			}
		})
	}
}

// halfDocker is a Docker Engine API with one den. With half set, each answer stops after its first half.
type halfDocker struct {
	mu   sync.Mutex
	half chan struct{}
}

func (d *halfDocker) stop() (release func()) {
	ch := make(chan struct{})
	d.mu.Lock()
	d.half = ch
	d.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			d.half = nil
			d.mu.Unlock()
			close(ch)
		})
	}
}

func (d *halfDocker) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	labels := map[string]string{backend.LabelManaged: "true", backend.LabelNode: "n1", backend.LabelDen: "aaaaaaaaaaaa", backend.LabelKind: "shell", backend.LabelName: "dev"}
	var body any
	switch {
	case strings.HasSuffix(req.URL.Path, "/_ping"):
		w.Header().Set("Api-Version", "1.47")
		return
	case strings.HasSuffix(req.URL.Path, "/info"):
		body = map[string]any{"ID": "e1", "Driver": "overlay2", "OSType": "linux", "Architecture": "x86_64", "Runtimes": map[string]any{"runc": map[string]any{}}}
	case strings.HasSuffix(req.URL.Path, "/containers/json"):
		if strings.Contains(req.URL.RawQuery, labelRecorder) {
			body = []any{}
			break
		}
		body = []any{map[string]any{"Id": "c1", "Names": []string{"/knoll-aaaaaaaaaaaa"}, "State": "running", "Labels": labels}}
	case strings.HasSuffix(req.URL.Path, "/containers/c1/json"):
		body = map[string]any{"Id": "c1", "Name": "/knoll-aaaaaaaaaaaa", "Created": "2026-01-01T00:00:00Z", "State": map[string]any{"Running": true, "Status": "running"},
			"Config": map[string]any{"Image": "example/dev:1", "Labels": labels}, "HostConfig": map[string]any{"Runtime": "runc"}}
	default:
		body = []any{}
	}
	b, _ := json.Marshal(body)
	d.mu.Lock()
	half := d.half
	d.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(b)))
	if half != nil {
		_, _ = w.Write(b[:len(b)/2])
		w.(http.Flusher).Flush()
		select {
		case <-half:
		case <-req.Context().Done():
			return
		}
		b = b[len(b)/2:]
	}
	_, _ = w.Write(b)
}

// A real client of an engine that stops in the middle of its answers.
func TestHalfAnAnswer(t *testing.T) {
	shortLimits(t, 600*time.Millisecond)
	api := &halfDocker{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	d := fakeDeps(newFake(), nil, nil)
	d.dial = func(string) (backend.Backend, error) {
		return docker.New("tcp://" + strings.TrimPrefix(srv.URL, "http://"))
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{NodeID: "n1"})
	waitEngine(t, r, "")
	const id = "aaaaaaaaaaaa"
	if b := getDen(t, r, id); b.State != model.StateRunning {
		t.Fatalf("den %+v", b)
	}
	before := stored(t, r, id)
	release := api.stop()
	defer release()
	expireInfo(r)
	waitSilent(t, r, id)
	wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, id) }))
	sameRecord(t, r, before)
	release()
	waitFor(t, "the true state", func() bool { return listed(t, r, id).State == model.StateRunning })
	sameRecord(t, r, before)
}

// An image job gets data while the engine answers nothing else for a long time. The new limits do not end it.
func TestImageJobInAQuietEngine(t *testing.T) {
	shortLimits(t, 100*time.Millisecond)
	ctx := context.Background()
	h := newHang()
	for ref := range h.images {
		if strings.Contains(ref, "/shell:") {
			delete(h.images, ref)
		}
	}
	h.imageBlock, h.imageWaiting = make(chan struct{}), make(chan string, 1)
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	waitEngine(t, r, model.EngineDocker)
	st, err := r.ImageAction(ctx, model.KindShell, model.ImageActionRequest{Engine: model.EngineDocker, Action: model.ImageActionPrepare, Source: model.ImageSourceBuild})
	if err != nil {
		t.Fatal(err)
	}
	<-h.imageWaiting
	h.hang("info", "list", "images", "inspect")
	expireInfo(r)
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		mustInTime(t, "the engine list", func(ctx context.Context) error { _, err := r.Engines(ctx); return err })
		if j, _ := r.Jobs().Get(st.JobID); j.State != model.JobRunning {
			t.Fatalf("the job is %s %q", j.State, j.Error)
		}
	}
	h.answer()
	close(h.imageBlock)
	if j := waitJob(t, r, st.JobID); j.State != model.JobDone {
		t.Fatalf("the job is %s %q", j.State, j.Error)
	}
}

// A silent engine is not proven to be away: no delete forgets a den.
func TestDeleteInASilentEngine(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	noSweep(t)
	ctx := context.Background()
	setup := func(t *testing.T) (*Runner, *hangBackend, model.Den) {
		h := newHang()
		r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
		t.Cleanup(h.answer)
		return r, h, denIn(t, r, "dev", model.EngineDocker)
	}
	t.Run("a delete, also of a removed link", func(t *testing.T) {
		r, h, b := setup(t)
		before := stored(t, r, b.ID)
		h.hang()
		expireInfo(r)
		for _, ctx := range []context.Context{ctx, WithReachableOnly(ctx)} {
			err := inTime(t, "delete", func(c context.Context) error {
				if ctx.Value(reachableOnlyKey{}) != nil {
					c = WithReachableOnly(c)
				}
				return r.Delete(c, b.ID)
			})
			wantSilent(t, "delete", err)
			if err != nil && !strings.Contains(err.Error(), "--forget") {
				t.Errorf("the text does not name --forget: %v", err)
			}
			sameRecord(t, r, before)
		}
		h.answer()
		waitFor(t, "the delete", func() bool { return r.Delete(ctx, b.ID) == nil })
		if !isGone(r, b.ID) || h.count() != 0 {
			t.Errorf("gone %v, %d containers", isGone(r, b.ID), h.count())
		}
	})
	for _, step := range []string{"remove", "volumes"} {
		t.Run("the engine becomes silent during the delete, at "+step, func(t *testing.T) {
			r, h, b := setup(t)
			h.hang(step)
			done := make(chan error, 1)
			go func() { done <- r.Delete(ctx, b.ID) }()
			waitFor(t, "the delete in the engine", func() bool { return h.hanging(step) > 0 })
			h.hang()
			err := inTime(t, "the delete", func(context.Context) error { return <-done })
			wantSilent(t, "delete", err)
			if err != nil && !strings.Contains(err.Error(), "Knoll does not know if the runtime deleted the den") {
				t.Errorf("the text says that nothing changed: %v", err)
			}
			stored(t, r, b.ID)
			h.answer()
			waitFor(t, "the delete", func() bool { return r.Delete(ctx, b.ID) == nil })
		})
	}
	t.Run("a temporary den", func(t *testing.T) {
		r, h, _ := setup(t)
		tmp := createEphemeral(t, r, "tmp")
		h.exit(tmp.ID)
		h.hang()
		expireInfo(r)
		for range 3 {
			mustInTime(t, "the sweep", func(ctx context.Context) error { r.sweepDeleteOnStop(ctx); return nil })
		}
		stored(t, r, tmp.ID)
		h.answer()
		waitFor(t, "the delete of the temporary den", func() bool { r.sweepDeleteOnStop(ctx); return isGone(r, tmp.ID) })
	})
	t.Run("the user removes the den from Knoll only", func(t *testing.T) {
		r, h, b := setup(t)
		h.hang()
		expireInfo(r)
		waitSilent(t, r, b.ID)
		mustInTime(t, "forget", func(ctx context.Context) error { return r.Forget(ctx, b.ID) })
		if !isGone(r, b.ID) {
			t.Fatal("the den stays")
		}
		h.answer()
		waitFor(t, "the den that comes back as a local den", func() bool { expireInfo(r); _, err := r.List(ctx); return err == nil && !isGone(r, b.ID) })
		if h.count() != 1 {
			t.Errorf("%d containers", h.count())
		}
	})
	t.Run("a creation that waits", func(t *testing.T) {
		r, h, _ := setup(t)
		h.hang("create")
		c, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "new"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the create call", func() bool { return h.hanging("create") > 0 })
		h.hang()
		expireInfo(r)
		wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, c.ID) }))
		if !r.isCreating(c.ID) || stored(t, r, c.ID).State != model.StateCreating {
			t.Error("the refused delete ended the creation")
		}
		if b := listed(t, r, c.ID); b.State != model.StateCreating {
			t.Errorf("the creation shows %s %q", b.State, b.Error)
		}
		mustInTime(t, "forget", func(ctx context.Context) error { return r.Forget(ctx, c.ID) })
		if r.isCreating(c.ID) || !isGone(r, c.ID) {
			t.Error("the creation goes on, or the record stays")
		}
	})
}

// The engine made the container, but its answer did not come. The den gets this container later, and no second one.
func TestCreateWhoseAnswerIsLost(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	ctx := context.Background()
	h, other := newHang(), secondEngine()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, other), Config{})
	t.Cleanup(h.answer)
	waitEngine(t, r, model.EngineDocker)
	h.hmu.Lock()
	h.lost = true
	h.hmu.Unlock()
	h.hang("create")
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Engine: model.EngineDocker})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the create call", func() bool { return h.hanging("create") > 0 })
	h.hang("info", "list")
	expireInfo(r)
	h.hmu.Lock()
	close(h.hangs["create"]) // the connection breaks, and the engine still answers nothing
	delete(h.hangs, "create")
	h.lost = false
	h.hmu.Unlock()
	waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
	if rec := stored(t, r, b.ID); homeIdentity(rec) != h.info.Identity {
		t.Fatalf("the home engine is %q", rec.HomeEngine)
	}
	h.answer()
	waitFor(t, "the container of the den", func() bool { listed(t, r, b.ID); return stored(t, r, b.ID).ContainerID != "" })
	if _, err := r.Start(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if h.count() != 1 || other.count() != 0 {
		t.Errorf("%d containers in the engine, %d in the other one", h.count(), other.count())
	}
}

// hangEndpoints are endpoints with engines that can hang.
func hangEndpoints(hosts ...string) (map[string]*hangBackend, deps) {
	hs := map[string]*hangBackend{}
	var cands []docker.Candidate
	for i, host := range hosts {
		hs[host] = newHang()
		hs[host].seq = 1000 * i
		cands = append(cands, docker.Candidate{Host: host, Source: "socket"})
	}
	d := fakeDeps(nil, nil, nil)
	dial := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if h := hs[host]; h != nil {
			return h, nil
		}
		return dial(host)
	}
	d.candidates = func(custom string) []docker.Candidate {
		if custom != "" {
			return append([]docker.Candidate{{Host: custom, Source: "custom endpoint", Selected: true, Named: true}}, cands...)
		}
		return slices.Clone(cands)
	}
	return hs, d
}

const hostA, hostB = "unix:///fake/a.sock", "unix:///fake/b.sock"

func startRunner(t *testing.T, home string, d deps) *Runner {
	t.Helper()
	var r *Runner
	mustInTime(t, "the start of Knoll", func(context.Context) (err error) {
		r, err = newRunner(context.Background(), Config{Home: home, MetricsOff: true}, d)
		return err
	})
	t.Cleanup(func() { r.Close() })
	return r
}

// Knoll starts while the endpoint that has the dens does not answer, and another engine answers.
func TestStartWithASilentEndpoint(t *testing.T) {
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named %v", named), func(t *testing.T) {
			shortLimits(t, 300*time.Millisecond)
			hs, d := hangEndpoints(hostA, hostB)
			t.Cleanup(hs[hostA].answer)
			home := tempHome(t)
			if named {
				setEndpoint(t, home, hostA)
			}
			r := newEngineTestRunner(t, home, d, Config{})
			b := denIn(t, r, "dev", "")
			before := stored(t, r, b.ID)
			r.Close()

			hs[hostA].hang()
			r = startRunner(t, home, d)
			waitFor(t, "the other engine", func() bool { return listed(t, r, b.ID).EngineOther })
			if h := dockerHost(r); h != hostB {
				t.Fatalf("Knoll uses %s", h)
			}
			sameRecord(t, r, before)
			hs[hostA].answer()
			waitFor(t, "the way back", func() bool { return listed(t, r, b.ID).State == model.StateRunning && dockerHost(r) == hostA })
			sameRecord(t, r, before)
			if hs[hostA].count() != 1 || hs[hostB].count() != 0 {
				t.Errorf("%d and %d containers", hs[hostA].count(), hs[hostB].count())
			}
		})
	}
}

// Without another engine, a silent endpoint at the start is not "no engine": a delete does not forget the den.
func TestStartWithOnlyASilentEndpoint(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	hs, d := hangEndpoints(hostA)
	t.Cleanup(hs[hostA].answer)
	home := tempHome(t)
	r := newEngineTestRunner(t, home, d, Config{})
	b := denIn(t, r, "dev", "")
	before := stored(t, r, b.ID)
	r.Close()
	hs[hostA].hang()
	r = startRunner(t, home, d)
	waitSilent(t, r, b.ID)
	wantSilent(t, "delete", inTime(t, "delete", func(ctx context.Context) error { return r.Delete(ctx, b.ID) }))
	wantSilent(t, "create", inTime(t, "create", func(ctx context.Context) error {
		_, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
		return err
	}))
	sameRecord(t, r, before)
	hs[hostA].answer()
	waitFor(t, "the true state", func() bool { return listed(t, r, b.ID).State == model.StateRunning })
}

// Knoll stays in a silent engine that has dens. One without dens counts as one that stopped.
func TestWhichEngineWhenOneIsSilent(t *testing.T) {
	for _, dens := range []bool{true, false} {
		t.Run(fmt.Sprintf("dens %v", dens), func(t *testing.T) {
			shortLimits(t, 300*time.Millisecond)
			hs, d := hangEndpoints(hostA, hostB)
			t.Cleanup(hs[hostA].answer)
			r := newEngineTestRunner(t, tempHome(t), d, Config{})
			look := func() string {
				mustInTime(t, "the engine list", func(ctx context.Context) error { _, err := r.Engines(ctx); return err })
				return dockerHost(r)
			}
			// When the first answer of a is late, Knoll goes to b. It comes back, because b has no dens.
			waitFor(t, "the engine a", func() bool { return look() == hostA })
			if dens {
				denIn(t, r, "dev", "")
			}
			hs[hostA].hang()
			expireInfo(r)
			if !dens {
				waitFor(t, "the other engine", func() bool { return look() == hostB })
				hs[hostA].answer()
				waitFor(t, "the way back", func() bool { return look() == hostA })
				return
			}
			for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				if h := look(); h != hostA {
					t.Fatalf("Knoll went to %s", h)
				}
			}
		})
	}
}

// Many calls against an engine that never answers make one try at a time.
func TestOneTryForEachEngine(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	h := newHang()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
	t.Cleanup(h.answer)
	waitStarted(t, h.fakeBackend)
	b := denIn(t, r, "dev", model.EngineDocker)
	h.hang()
	expireInfo(r)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			for range 5 {
				_, _ = r.List(context.Background())
				_, _ = r.Engines(context.Background())
			}
		})
	}
	mustInTime(t, "150 lists", func(context.Context) error { wg.Wait(); return nil })
	waitSilent(t, r, b.ID)
	h.hmu.Lock()
	defer h.hmu.Unlock()
	if h.most["info"] > 1 || h.most["list"] > 0 {
		t.Errorf("at the same time: %d info and %d list calls", h.most["info"], h.most["list"])
	}
}

// Close does not wait for an engine that does not answer.
func TestCloseDuringASilence(t *testing.T) {
	ctx := context.Background()
	closes := func(t *testing.T, r *Runner) {
		t.Helper()
		mustInTime(t, "Close", func(context.Context) error { return r.Close() })
	}
	setup := func(t *testing.T) (*hangBackend, *Runner) {
		h := newHang()
		r := newEngineTestRunner(t, tempHome(t), hangDeps(h, secondEngine()), Config{})
		t.Cleanup(h.answer)
		return h, r
	}
	t.Run("a look", func(t *testing.T) {
		shortLimits(t, time.Minute)
		h, r := setup(t)
		h.hang()
		expireInfo(r)
		go func() { _, _ = r.Engines(ctx) }()
		waitFor(t, "the look", func() bool { return h.hanging("info") > 0 })
		closes(t, r)
	})
	t.Run("the delete of a temporary den", func(t *testing.T) {
		shortLimits(t, time.Minute)
		poll := deleteOnStopPoll
		deleteOnStopPoll = 10 * time.Millisecond // the sweep deletes the den, and Close waits for it
		t.Cleanup(func() { deleteOnStopPoll = poll })
		h, r := setup(t)
		waitEngine(t, r, model.EngineDocker)
		tmp := createEphemeral(t, r, "tmp")
		h.hang("remove")
		h.exit(tmp.ID)
		waitFor(t, "the delete", func() bool { return h.hanging("remove") > 0 })
		h.hang()
		closes(t, r)
	})
	t.Run("a creation", func(t *testing.T) {
		shortLimits(t, time.Minute)
		h, r := setup(t)
		waitEngine(t, r, model.EngineDocker)
		h.hang("create")
		if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Engine: model.EngineDocker}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the create call", func() bool { return h.hanging("create") > 0 })
		h.hang()
		closes(t, r)
	})
}

// An entrance in a den of a silent engine does not hold up the entrances of the other runtime.
func TestEntrancesOfTheOtherRuntime(t *testing.T) {
	shortLimits(t, 300*time.Millisecond)
	shortEntranceTimes(t)
	ctx := context.Background()
	h, other := newHang(), secondEngine()
	r := newEngineTestRunner(t, tempHome(t), hangDeps(h, other), Config{})
	t.Cleanup(h.answer)
	own, far := denIn(t, r, "own", model.EngineDocker), denIn(t, r, "far", model.EngineBuiltin)
	ids := map[string]string{}
	for _, b := range []model.Den{own, far} {
		if _, err := r.SetPort(ctx, b.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
			t.Fatal(err)
		}
		e, err := r.CreateEntrance(ctx, b.ID, model.EntranceRequest{Den: b.ID, RemotePort: 8080, Mode: model.ForwardPersistent}, "")
		if err != nil {
			t.Fatal(err)
		}
		ids[b.ID] = e.ID
	}
	h.hang("listen")
	h.killListeners(containerOf(t, r, own.ID))
	waitFor(t, "the listener that hangs", func() bool { return h.hanging("listen") > 0 })
	other.killListeners(containerOf(t, r, far.ID))
	waitFor(t, "the end of the other listener", func() bool { return other.listener(containerOf(t, r, far.ID), "tcp", 8080) == nil })
	waitEntrance(t, r, far.ID, ids[far.ID], model.ForwardListening)
	h.answer()
	waitEntrance(t, r, own.ID, ids[own.ID], model.ForwardListening)
}

// Check again and Make default obey the rule of the automatic way back (issue #75).
func TestCheckAgain(t *testing.T) {
	const named = "unix:///fake/named.sock"
	act := func(t *testing.T, r *Runner, action, endpoint string) (model.Engine, error) {
		t.Helper()
		var e model.Engine
		err := inTime(t, action, func(ctx context.Context) (err error) {
			e, err = r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: action, Endpoint: endpoint})
			return err
		})
		return e, err
	}
	// Knoll uses b, and a, which comes first, answers again.
	inB := func(t *testing.T, dens bool) (map[string]*hangBackend, *Runner, string) {
		shortLimits(t, 300*time.Millisecond)
		shortWantedRetry(t, time.Hour) // only the user moves Knoll here
		hs, d := hangEndpoints(hostA, hostB, named)
		inner := d.candidates
		d.candidates = func(custom string) []docker.Candidate {
			return slices.DeleteFunc(inner(custom), func(c docker.Candidate) bool { return c.Host == named && !c.Named })
		}
		for _, h := range hs {
			t.Cleanup(h.answer)
		}
		setDownErr(hs[hostA].fakeBackend, true)
		r := newEngineTestRunner(t, tempHome(t), d, Config{})
		id := ""
		if dens {
			id = denIn(t, r, "dev", "").ID
		}
		setDownErr(hs[hostA].fakeBackend, false)
		return hs, r, id
	}
	for _, action := range []string{model.EngineActionRefresh, model.EngineActionSetDefault} {
		t.Run(action+": the engine in use has dens", func(t *testing.T) {
			_, r, id := inB(t, true)
			e, err := act(t, r, action, "")
			if err != nil || e.Status != model.EngineRunning || e.Endpoint != hostB || len(e.OtherEngines) != 0 {
				t.Fatalf("card %+v, %v", e, err)
			}
			if b := listed(t, r, id); b.State != model.StateRunning || b.EngineOther {
				t.Fatalf("the den shows %s %q", b.State, b.Error)
			}
		})
		t.Run(action+": the engine in use has no dens", func(t *testing.T) {
			_, r, _ := inB(t, false)
			if e, err := act(t, r, action, ""); err != nil || e.Endpoint != hostA {
				t.Fatalf("card %+v, %v", e, err)
			}
		})
		t.Run(action+": an endpoint that the user named", func(t *testing.T) {
			_, r, id := inB(t, true)
			r.engineMu.Lock()
			r.dockerEndpoint = named // as docker_endpoint or DOCKER_HOST, whose engine started later
			r.engineMu.Unlock()
			if e, err := act(t, r, action, ""); err != nil || e.Endpoint != named {
				t.Fatalf("card %+v, %v", e, err)
			}
			if b := listed(t, r, id); !b.EngineOther {
				t.Fatalf("the den shows %s %q", b.State, b.Error)
			}
		})
		t.Run(action+": the engine in use is away", func(t *testing.T) {
			hs, r, id := inB(t, true)
			setDownErr(hs[hostB].fakeBackend, true)
			if e, err := act(t, r, action, ""); err != nil || e.Endpoint != hostA {
				t.Fatalf("card %+v, %v", e, err)
			}
			setDownErr(hs[hostB].fakeBackend, false)
			r.engineMu.Lock()
			wantedRetry = time.Millisecond
			r.engineMu.Unlock()
			goBack(t, r, hostB)
			if b := listed(t, r, id); b.State != model.StateRunning {
				t.Fatalf("the den shows %s %q", b.State, b.Error)
			}
		})
		t.Run(action+": the engine in use is silent", func(t *testing.T) {
			hs, r, id := inB(t, true)
			hs[hostB].hang()
			expireInfo(r)
			waitSilent(t, r, id)
			e, err := act(t, r, action, "")
			if action == model.EngineActionSetDefault {
				wantSilent(t, action, err)
			} else if err != nil || e.Status != model.EngineNotFound || e.Endpoint != hostB {
				t.Fatalf("card %+v, %v", e, err)
			}
			if h := dockerHost(r); h != hostB {
				t.Fatalf("Knoll went to %s", h)
			}
			hs[hostB].answer()
			if e, err := act(t, r, action, ""); err != nil || e.Status != model.EngineRunning || e.Endpoint != hostB {
				t.Fatalf("card after the answer %+v, %v", e, err)
			}
		})
		t.Run(action+": a gVisor job waits", func(t *testing.T) {
			_, r, _ := inB(t, false)
			gate := make(chan struct{})
			defer close(gate)
			if _, err := r.enqueue(jobs.Spec{Kind: model.JobRuntime, Title: "gVisor", Engine: model.EngineDocker, Target: model.EngineActionAddGVisor, Key: "gvisor",
				Run: r.jobRun(func(ctx context.Context, _ func(*model.Progress)) error {
					select {
					case <-gate:
					case <-ctx.Done():
					}
					return nil
				})}); err != nil {
				t.Fatal(err)
			}
			if e, err := act(t, r, action, ""); err != nil || e.Endpoint != hostB {
				t.Fatalf("card %+v, %v", e, err)
			}
		})
		t.Run(action+": the user names the endpoint in the request", func(t *testing.T) {
			hs, r, id := inB(t, true)
			if e, err := act(t, r, action, hostA); err != nil || e.Endpoint != hostA || len(e.OtherEngines) != 1 {
				t.Fatalf("card %+v, %v", e, err)
			}
			// Also from a silent engine.
			hs[hostA].hang()
			expireInfo(r)
			if e, err := act(t, r, action, hostB); err != nil || e.Endpoint != hostB {
				t.Fatalf("card %+v, %v", e, err)
			}
			if b := listed(t, r, id); b.State != model.StateRunning {
				t.Fatalf("the den shows %s %q", b.State, b.Error)
			}
			// A silent endpoint is refused, and nothing changes.
			if _, err := act(t, r, action, hostA); Code(err) != model.ErrConflict || dockerHost(r) != hostB {
				t.Fatalf("error %v, Knoll uses %s", err, dockerHost(r))
			}
		})
	}
}

// setDownErr makes the engine refuse calls, without a change of what the runner knows.
func setDownErr(f *fakeBackend, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.infoErr = nil
	if down {
		f.infoErr = awayErr("connection refused")
	}
}
