package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// hookSocket is an endpoint with hooks. Each hook runs before the call and can change the engine behind it.
type hookSocket struct {
	fakeSocket
	mu            sync.Mutex
	inspect       func(id string) error
	start         func(id string)
	pull          func(ctx context.Context) error
	created       func(spec backend.Spec) // after the container exists
	removeVolumes func()
	// imageLabels are the labels that a container takes from its image, as in a real engine.
	imageLabels map[string]map[string]string
}

func (s *hookSocket) set(f *fakeBackend) { s.fakeSocket.set(f) }

// hook calls f without the lock, so that it can change the hooks.
func hook[F any](s *hookSocket, get func() F) F {
	s.mu.Lock()
	defer s.mu.Unlock()
	return get()
}

func (s *hookSocket) on(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

func (s *hookSocket) Inspect(ctx context.Context, id string) (backend.Container, error) {
	if f := hook(s, func() func(string) error { return s.inspect }); f != nil {
		if err := f(id); err != nil {
			return backend.Container{}, err
		}
	}
	return s.fakeSocket.Inspect(ctx, id)
}

func (s *hookSocket) Start(ctx context.Context, id string) error {
	if f := hook(s, func() func(string) { return s.start }); f != nil {
		f(id)
	}
	return s.fakeSocket.Start(ctx, id)
}

func (s *hookSocket) PullImage(ctx context.Context, ref string, p func(backend.ImageProgress)) error {
	if f := hook(s, func() func(context.Context) error { return s.pull }); f != nil {
		return f(ctx)
	}
	return s.fakeSocket.PullImage(ctx, ref, p)
}

func (s *hookSocket) Create(ctx context.Context, spec backend.Spec) (string, error) {
	if l := hook(s, func() map[string]string { return s.imageLabels[spec.Image] }); l != nil {
		merged := maps.Clone(l)
		maps.Copy(merged, spec.Labels)
		spec.Labels = merged
	}
	id, err := s.fakeSocket.Create(ctx, spec)
	if f := hook(s, func() func(backend.Spec) { return s.created }); err == nil && f != nil {
		f(spec)
	}
	return id, err
}

func (s *hookSocket) RemoveVolumes(ctx context.Context, l map[string]string) error {
	if f := hook(s, func() func() { return s.removeVolumes }); f != nil {
		f()
	}
	return s.fakeSocket.RemoveVolumes(ctx, l)
}

func isGone(r *Runner, id string) bool {
	_, err := r.store.Get(context.Background(), id)
	return errors.Is(err, store.ErrNotFound)
}

func setDown(r *Runner, f *fakeBackend, down bool) {
	f.mu.Lock()
	f.infoErr = nil
	if down {
		f.infoErr = awayErr("down")
	}
	f.mu.Unlock()
	expireInfo(r)
}

// sameRecord checks that nothing changed in what knoll.db knows about the container of a den.
func sameRecord(t *testing.T, r *Runner, before store.Record) {
	t.Helper()
	now := stored(t, r, before.ID)
	if now.State != before.State || now.Error != before.Error || now.ContainerID != before.ContainerID || now.HomeEngine != before.HomeEngine {
		t.Fatalf("the record of %s changed:\n got %s %q %q %q\nwant %s %q %q %q", now.Name, now.State, now.Error, now.ContainerID, now.HomeEngine,
			before.State, before.Error, before.ContainerID, before.HomeEngine)
	}
}

// An engine that answers, but whose dens Knoll could not read, is not an engine that is down.
func TestFailedReconcileForgetsNothing(t *testing.T) {
	ctx := context.Background()
	for name, remove := range map[string]func(r *Runner, id string) error{
		"delete": func(r *Runner, id string) error { return r.Delete(ctx, id) },
		"forget": func(r *Runner, id string) error { return r.Forget(ctx, id) },
	} {
		t.Run(name, func(t *testing.T) {
			own, other := seedImages(newFake()), secondEngine()
			socket := newSocket(own)
			r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
			b := shellDen(t, r, "keep")
			before := stored(t, r, b.ID)
			other.listed = func() { socket.set(own) } // the engine changes while Knoll compares the dens
			socket.set(other)
			expireInfo(r)
			if err := remove(r, b.ID); err == nil {
				t.Error("the call says that it worked")
			}
			sameRecord(t, r, before)
			if denContainer(own, b.ID) == nil {
				t.Error("the container is gone")
			}
		})
	}
}

// A container that Knoll made for a job is not the container of a den, whatever labels its image has.
func TestHelperContainersAreNoDens(t *testing.T) {
	ctx := context.Background()
	own, other, builtinBE := seedImages(newFake()), cloneFake(), cloneFake()
	other.seq = 1000
	socket := &hookSocket{fakeSocket: newSocket(own), imageLabels: map[string]map[string]string{}}
	d := fakeDeps(newFake(), builtinBE, &fakeEngine{status: model.EngineRunning})
	dial := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if host == fakeDockerHost {
			return socket, nil
		}
		return dial(host)
	}
	r := newEngineTestRunner(t, tempHome(t), d, Config{})
	dens := []model.Den{shellDen(t, r, "keep"), createEphemeral(t, r, "temp")}
	useEngine(t, r, socket.fakeSocket, other)
	src := cloneSourceDen(t, r, other, "dev")
	archive := exportArchive(t, r, src.ID, false)
	for _, b := range dens {
		before := stored(t, r, b.ID)
		in, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{Engine: model.EngineDocker, Name: "in-" + b.Name})
		if err != nil {
			t.Fatal(err)
		}
		image := stored(t, r, in.ID).ContainerImage
		var stages atomic.Int32
		socket.on(func() {
			socket.imageLabels[image] = map[string]string{backend.LabelManaged: "true", backend.LabelDen: b.ID}
			socket.created = func(spec backend.Spec) {
				if !spec.Helper {
					return
				}
				stages.Add(1)
				if spec.Labels[backend.LabelManaged] != "" || spec.Labels[backend.LabelDen] != "" {
					t.Errorf("the stage has labels of its image: %v", spec.Labels)
				}
				if _, err := r.List(ctx); err != nil {
					t.Error(err)
				}
			}
		})
		res, err := r.Clone(ctx, in.ID, model.CloneRequest{Engine: model.EngineBuiltin, Isolation: model.RuntimeRunc, RootFS: model.RootFSDrop, Name: "c-" + b.Name})
		if err != nil {
			t.Fatal(err)
		}
		if j := waitJob(t, r, res.Job.ID); j.State != model.JobDone || stages.Load() == 0 {
			t.Fatalf("clone job %+v, %d stages", j, stages.Load())
		}
		wantElsewhere(t, r, before)
	}

	// Also a helper of an older Knoll, with every label of a den.
	labels := map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.nodeID, backend.LabelDen: dens[0].ID,
		backend.LabelKind: string(model.KindShell), labelClone: "0123456789ab"}
	other.addContainer(backend.Container{ID: "stage", Name: "knoll-clone-0123456789ab-stage", Labels: labels})
	unknown := maps.Clone(labels)
	unknown[backend.LabelDen] = "abcdefabcdef"
	other.addContainer(backend.Container{ID: "stage2", Name: "knoll-clone-0123456789ab-stage", Labels: unknown})
	// A clone that Knoll 0.3.0 made has the label of its image too. It is a den.
	old := maps.Clone(labels)
	old[backend.LabelDen] = "0123456789ab"
	other.addContainer(backend.Container{ID: "old", Name: "knoll-0123456789ab", Labels: old, Running: true, Runtime: "runc"})
	before := stored(t, r, dens[0].ID)
	r.engineMu.Lock()
	clear(r.conns[model.EngineDocker].reconciled) // as after a restart
	r.engineMu.Unlock()
	expireInfo(r)
	wantElsewhere(t, r, before)
	wantDetail(t, "delete", r.Delete(ctx, dens[0].ID), model.DetailEngineOther)
	if !isGone(r, "abcdefabcdef") {
		t.Error("Knoll adopted a helper container")
	}
	if b := getDen(t, r, "0123456789ab"); b.State != model.StateRunning {
		t.Errorf("a clone of an older Knoll shows %+v", b)
	}
	if _, err := other.Inspect(ctx, "stage"); err != nil {
		t.Errorf("the delete of a den removed a helper: %v", err)
	}
}

// The container with the saved id is the one of the den, also when another one with its labels runs.
func TestSyncPlanPrefersTheSavedContainer(t *testing.T) {
	same := cont("a", false)
	copied := cont("a", true)
	copied.ID = "copy"
	for _, conts := range [][]backend.Container{{same, copied}, {copied, same}} {
		if updates, _ := syncPlan([]store.Record{rec("a", model.StateStopped, "")}, conts, nil, false); len(updates) != 0 {
			t.Errorf("updates %+v", updates)
		}
	}
}

// A den that a user removed from Knoll only comes back in the same process, as a local den.
func TestForgottenDenComesBackLocal(t *testing.T) {
	ctx := context.Background()
	team := WithLink(ctx, "team")
	for name, remove := range map[string]func(t *testing.T, r *Runner, own *fakeBackend, socket fakeSocket, id string) error{
		"forget in another engine": func(t *testing.T, r *Runner, own *fakeBackend, socket fakeSocket, id string) error {
			useEngine(t, r, socket, secondEngine())
			err := r.Forget(team, id)
			if !isGone(r, id) {
				t.Error("the record is still there")
			}
			useEngine(t, r, socket, own)
			return err
		},
		"forget without an engine": func(_ *testing.T, r *Runner, own *fakeBackend, _ fakeSocket, id string) error {
			setDown(r, own, true)
			defer setDown(r, own, false)
			return r.Forget(team, id)
		},
		"delete without an engine": func(_ *testing.T, r *Runner, own *fakeBackend, _ fakeSocket, id string) error {
			setDown(r, own, true)
			defer setDown(r, own, false)
			return r.Delete(team, id)
		},
	} {
		t.Run(name, func(t *testing.T) {
			own := seedImages(newFake())
			socket := newSocket(own)
			home := tempHome(t)
			r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
			b := linkDen(t, r, "team", model.CreateDenRequest{Name: "dev"})
			stay := linkDen(t, r, "team", model.CreateDenRequest{Name: "stay"})
			if err := remove(t, r, own, socket, b.ID); err != nil {
				t.Fatal(err)
			}
			check := func(when string) {
				t.Helper()
				if _, err := r.List(ctx); err != nil {
					t.Fatal(err)
				}
				got := getDen(t, r, b.ID)
				if rec := stored(t, r, b.ID); got.State != model.StateRunning || rec.LinkID != "" || rec.Labels[backend.LabelLink] != "" {
					t.Fatalf("%s: %s, link %q, labels %v", when, got.State, rec.LinkID, rec.Labels)
				}
				if _, err := r.Get(team, b.ID); Code(err) != model.ErrNotFound {
					t.Fatalf("%s: the team sees the den: %v", when, err)
				}
				if _, err := r.Get(team, stay.ID); err != nil {
					t.Fatalf("%s: the team lost another den: %v", when, err)
				}
			}
			check("after the return")
			if again, err := r.store.Forgotten(ctx, b.ID); err != nil || again {
				t.Fatalf("the row stays: %v, %v", again, err)
			}
			expireInfo(r)
			check("at a later look")
			r.Close()
			r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
			check("after a restart")
		})
	}
}

// The log of a den that came back works, with its entries and its settings. A link that gets the den later reads only
// what came after.
func TestLogOfADenThatCameBack(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	shellDen(t, r, "stay") // a list asks only the engines of dens
	local, team, down := shellDen(t, r, "local"), linkDen(t, r, "team", model.CreateDenRequest{Name: "team"}), linkDen(t, r, "team", model.CreateDenRequest{Name: "down"})
	mode := model.ActivityDetailed
	for _, id := range []string{local.ID, team.ID, down.ID} {
		if _, err := r.act.SetSettings(id, model.ActivitySettingsRequest{Mode: &mode}, activity.Caller{Via: "local"}); err != nil {
			t.Fatal(err)
		}
		e := activity.NodeCaller().Event(id, model.ActivityGroupLifecycle, "old.entry")
		e.Text = "from before"
		r.LogEvent(e, nil)
	}
	setDown(r, own, true)
	if err := r.Delete(ctx, down.ID); err != nil {
		t.Fatal(err)
	}
	setDown(r, own, false)
	useEngine(t, r, socket, other)
	for _, id := range []string{local.ID, team.ID} {
		if err := r.Forget(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	useEngine(t, r, socket, own)
	for _, id := range []string{local.ID, team.ID, down.ID} {
		b := getDen(t, r, id)
		st, err := r.act.Status(id)
		if err != nil || st.DeletedAt != nil {
			t.Fatalf("log of %s: deleted %v, %v", b.Name, st.DeletedAt, err)
		}
		if !st.Capturing {
			t.Errorf("log of %s: detailed logging is off", b.Name)
		}
		if got := logTexts(t, r, ctx, id); !slices.Contains(got, "den.adopt") || !slices.Contains(got, "old.entry") {
			t.Errorf("log of %s: %v", b.Name, got)
		}
		if _, err := r.ActivityScope(WithLink(ctx, "team"), id); Code(err) != model.ErrNotFound {
			t.Errorf("the team reads the log of %s: %v", b.Name, err)
		}
		if err := r.act.SetLink(id, "team"); err != nil {
			t.Fatal(err)
		}
		if got := logTexts(t, r, WithLink(ctx, "team"), id); slices.Contains(got, "old.entry") {
			t.Errorf("the team reads the old entries of %s: %v", b.Name, got)
		}
	}
}

// ptyBackend is an engine with terminals.
type ptyBackend struct {
	fakeSocket
	open    *pipePTY
	opening func() // runs while a terminal opens
}

type pipePTY struct {
	io.Reader
	io.Writer
	closed chan struct{}
	once   sync.Once
}

func (p *pipePTY) Resize(context.Context, int, int) error { return nil }
func (p *pipePTY) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (b *ptyBackend) PTY(context.Context, string, backend.PTYOptions) (backend.PTY, error) {
	if b.opening != nil {
		b.opening()
	}
	b.open = &pipePTY{Reader: strings.NewReader(""), Writer: io.Discard, closed: make(chan struct{})}
	return b.open, nil
}

// The container of a forgotten den still runs, so Knoll closes what is open to it.
func TestForgetClosesConnections(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	own.ports = map[int]string{5432: echoListener(t)}
	socket := &ptyBackend{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop, Name: "desk"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	if _, err := r.SetPort(ctx, b.ID, 5432, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	port, err := r.OpenPort(ctx, b.ID, 5432, PortTunnel, 0)
	if err != nil {
		t.Fatal(err)
	}
	vnc, err := r.DialVNC(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer vnc.Close()
	term, err := r.Terminal(ctx, b.ID, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	rec := &liveRec{rec: model.Recording{ID: "rec_test", DenID: b.ID}, stop: make(chan struct{}), done: make(chan struct{})}
	stream := make(chan struct{})
	r.recMu.Lock()
	r.recs["rec_test"], r.streams[b.ID+"/s1"] = rec, stream
	r.recMu.Unlock()
	go func() {
		<-rec.stop
		r.recMu.Lock()
		delete(r.recs, "rec_test")
		r.recMu.Unlock()
		close(rec.done)
	}()

	useEngine(t, r, socket.fakeSocket, other)
	if err := r.Forget(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	closed := func(what string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Errorf("%s is still open", what)
		}
	}
	closed("the port connection", port.Done())
	closed("the terminal", socket.open.closed)
	closed("the recording", rec.done)
	closed("the video stream", stream)
	_ = vnc.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.Copy(io.Discard, vnc); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("the VNC connection is still open: %v", err)
	}
	if denContainer(own, b.ID) == nil {
		t.Error("forget removed the container")
	}
}

// The terminals go on when the runner closes, for example for a new node name. They close with Sessions, also one that
// opens at the same time.
func TestTerminalsOutliveTheRunner(t *testing.T) {
	ctx := context.Background()
	socket := &ptyBackend{fakeSocket: newSocket(seedImages(newFake()))}
	open := &Sessions{}
	home := tempHome(t)
	r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{Sessions: open})
	b := shellDen(t, r, "keep")
	isClosed := func(p *pipePTY) bool {
		select {
		case <-p.closed:
			return true
		default:
			return false
		}
	}
	if _, err := r.Terminal(ctx, b.ID, 80, 24); err != nil {
		t.Fatal(err)
	}
	first := socket.open
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if isClosed(first) {
		t.Fatal("the terminal closed with the runner")
	}

	r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{Sessions: open})
	waitState(t, r, b.ID, model.StateRunning)
	socket.opening = open.Close
	if _, err := r.Terminal(ctx, b.ID, 80, 24); !errors.Is(err, ErrClosed) {
		t.Errorf("a terminal at the stop: %v", err)
	}
	if !isClosed(first) || !isClosed(socket.open) {
		t.Errorf("still open: first %v, last %v", !isClosed(first), !isClosed(socket.open))
	}
}

// The secret files whose time is over go when the engine of the den is in use again, without a restart of Knoll.
func TestWayBackDeletesSecretFiles(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	b := shellDen(t, r, "keep")
	useEngine(t, r, socket, other)
	if err := r.store.PutSecretFile(ctx, store.SecretFile{DenID: b.ID, Path: "/home/knoll/token", Inode: "1", DeleteAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	useEngine(t, r, socket, own)
	waitFor(t, "the delete of the secret file", func() bool {
		files, err := r.store.SecretFiles(ctx, b.ID)
		return err == nil && len(files) == 0
	})
}

func dockerHost(r *Runner) string {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.conns[model.EngineDocker].host
}

// The engine that the user chose restarts, and another one answers meanwhile. Knoll goes back.
func TestGoesBackToTheChosenEndpoint(t *testing.T) {
	shortWantedRetry(t, time.Millisecond)
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	setEndpoint(t, home, chosenHost)
	r := newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	b := shellDen(t, r, "dev")
	before := stored(t, r, b.ID)
	setDown(r, own, true)
	for range 2 {
		if _, err := r.List(ctx); err != nil {
			t.Fatal(err)
		}
	}
	wantElsewhere(t, r, before)

	// A gVisor job keeps the engine that it restarts.
	setDown(r, own, false)
	pin := func(host string) {
		r.engineMu.Lock()
		r.dockerPin = host
		r.engineMu.Unlock()
	}
	pin(fakeDockerHost)
	for range 3 {
		expireInfo(r)
		if _, err := r.List(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h := dockerHost(r); h != fakeDockerHost {
		t.Fatalf("Knoll went to %s during a gVisor job", h)
	}
	pin("")
	waitFor(t, "the way back", func() bool {
		expireInfo(r)
		_, err := r.List(ctx)
		return err == nil && dockerHost(r) == chosenHost
	})
	if got := getDen(t, r, b.ID); got.State != model.StateRunning || got.EngineOther {
		t.Fatalf("den shows %s %q", got.State, got.Error)
	}
	// Without a chosen endpoint, Knoll stays where it is.
	r.Close()
	loseConfig(t, home)
	r = newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	for range 3 {
		expireInfo(r)
		if _, err := r.List(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h := dockerHost(r); h != fakeDockerHost {
		t.Fatalf("Knoll went to %s without a chosen endpoint", h)
	}
}

// slowBackend answers no info call before the end of the context.
type slowBackend struct {
	*fakeBackend
	asked chan struct{}
}

func (s slowBackend) Info(ctx context.Context) (backend.EngineInfo, error) {
	select {
	case s.asked <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return backend.EngineInfo{}, ctx.Err()
}

// A chosen endpoint that does not answer holds up no other call.
func TestDeadChosenEndpointBlocksNothing(t *testing.T) {
	ctx := context.Background()
	other := secondEngine()
	slow := slowBackend{newFake(), make(chan struct{}, 1)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(slow, other), Config{})
	b := shellDen(t, r, "dev")
	r.engineMu.Lock()
	r.wanted = wantedEndpoint{host: chosenHost, named: true} // it did not answer at the start, so the usual one is attached
	r.engineMu.Unlock()
	expireInfo(r)
	start := time.Now()
	if _, err := r.List(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slow.asked:
	case <-time.After(2 * time.Second):
		t.Fatal("Knoll did not try the chosen endpoint")
	}
	expireInfo(r)
	if got := getDen(t, r, b.ID); got.State != model.StateRunning {
		t.Fatalf("den shows %s", got.State)
	}
	if d := time.Since(start); d > probeTimeout/2 {
		t.Fatalf("the calls took %s", d)
	}
	select {
	case <-slow.asked:
		t.Error("a second try came before its time")
	default:
	}
}

// A delete stops a creation, also when another engine is in use.
func TestDeleteOfACreationElsewhere(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	entered := make(chan struct{})
	socket := &hookSocket{fakeSocket: newSocket(own)}
	socket.pull = func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
	r := newEngineTestRunner(t, tempHome(t), twoEngines(other, socket), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Image: "example/slow:1"})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
		t.Fatal(err)
	}
	if got := getDen(t, r, b.ID); got.State != model.StateCreating || got.EngineOther {
		t.Errorf("the creation shows %s %q", got.State, got.Error)
	}
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if r.isCreating(b.ID) || !isGone(r, b.ID) {
		t.Fatal("the creation goes on, or the record stays")
	}
}

// A creation that has a container in another engine stops too. The den waits for its engine.
func TestDeleteOfACreationWithAContainerElsewhere(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	block := make(chan struct{})
	own.startBlock = block
	r := newEngineTestRunner(t, tempHome(t), twoEngines(other, own), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the container", func() bool { return stored(t, r, b.ID).ContainerID != "" })
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { close(block) })
	wantDetail(t, "delete", r.Delete(ctx, b.ID), model.DetailEngineOther)
	if rec := stored(t, r, b.ID); r.isCreating(b.ID) || rec.State != model.StateError || !strings.Contains(rec.Error, "canceled") {
		t.Fatalf("the creation: %s %q", rec.State, rec.Error)
	}
	wantElsewhere(t, r, stored(t, r, b.ID))
	if err := r.Forget(ctx, b.ID); err != nil {
		t.Fatalf("forget: %v", err)
	}
}

// A creation that failed before it had a container is in no engine: the den shows why, and a delete works.
func TestFailedCreationHasNoHome(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	own.images["example/broken:1"] = true
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	pull, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "pull", Image: "example/missing:1"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, pull.ID, model.StateError)
	// The engine refuses the container.
	broken := failingCreate{socket}
	rec := stored(t, r, pull.ID)
	rec.ID, rec.Name = "bbbbbbbbbbbb", "broken"
	if err := r.store.Insert(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if err := r.createContainer(ctx, broken, &rec, r.containerSpec(rec)); err == nil {
		t.Fatal("the create worked")
	}
	if err := r.store.SetState(ctx, rec.ID, model.StateError, "create container: refused"); err != nil {
		t.Fatal(err)
	}
	useEngine(t, r, socket.fakeSocket, other)
	for id, want := range map[string]string{pull.ID: "pull access denied", rec.ID: "refused"} {
		if got := getDen(t, r, id); got.EngineOther || got.State != model.StateError || !strings.Contains(got.Error, want) {
			t.Errorf("den %s shows %s %q", got.Name, got.State, got.Error)
		}
		if err := r.Delete(ctx, id); err != nil {
			t.Errorf("delete: %v", err)
		}
	}
}

type failingCreate struct{ backend.Backend }

func (failingCreate) Create(context.Context, backend.Spec) (string, error) {
	return "", errors.New("refused")
}

// clientBackend ends each call of a creation with its context, as a real client does. create, when set, runs in the
// create call, before the container exists.
type clientBackend struct {
	ctxBackend
	create func(ctx context.Context) error
}

func (b clientBackend) Create(ctx context.Context, spec backend.Spec) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if b.create != nil {
		if err := b.create(ctx); err != nil {
			return "", err
		}
	}
	return b.fakeBackend.Create(ctx, spec)
}

func (b clientBackend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.fakeBackend.List(ctx, labels)
}

// A delete that comes just before the create call: no engine can have a container, so the normal delete works, also
// when the engine has no identity or another one is in use.
func TestDeleteBeforeTheCreateCall(t *testing.T) {
	ctx := context.Background()
	for _, noIdentity := range []bool{false, true} {
		t.Run(fmt.Sprintf("no identity %v", noIdentity), func(t *testing.T) {
			saved := make(chan struct{})
			old := homeSaved
			t.Cleanup(func() { homeSaved = old }) // after the runner closed
			homeSaved = func(ctx context.Context, _ string) { close(saved); <-ctx.Done() }
			own, other := seedImages(newFake()), secondEngine()
			own.newIdentity = noIdentity
			r := newEngineTestRunner(t, tempHome(t), twoEngines(other, clientBackend{ctxBackend: ctxBackend{own}}), Config{})
			b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
			if err != nil {
				t.Fatal(err)
			}
			<-saved
			if h := stored(t, r, b.ID).HomeEngine; h == homeNone || h == "" {
				t.Fatalf("home engine %q before the create call", h)
			}
			if !noIdentity {
				if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.Delete(ctx, b.ID); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if !isGone(r, b.ID) || own.count() != 0 {
				t.Fatalf("record gone %v, %d containers", isGone(r, b.ID), own.count())
			}
		})
	}
}

// A delete during the create call: the engine can still finish the call. Without an identity nothing proves that
// there is no container, so the den stays until the user removes it from Knoll.
func TestDeleteDuringTheCreateCall(t *testing.T) {
	ctx := context.Background()
	own, in := seedImages(newFake()), make(chan struct{})
	own.newIdentity = true
	be := clientBackend{ctxBackend{own}, func(ctx context.Context) error { close(in); <-ctx.Done(); return ctx.Err() }}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, be), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	<-in
	wantDetail(t, "delete", r.Delete(ctx, b.ID), model.DetailEngineOther)
	if h := stored(t, r, b.ID).HomeEngine; h != homeUnknown {
		t.Fatalf("home engine %q", h)
	}
	if err := r.Forget(ctx, b.ID); err != nil {
		t.Fatalf("forget: %v", err)
	}
}

// Between the create of a container and the save of its id, knoll.db never says that there is no container.
func TestContainerWithoutASavedIDStaysElsewhere(t *testing.T) {
	for _, noIdentity := range []bool{false, true} {
		for _, listed := range []bool{false, true} {
			t.Run(fmt.Sprintf("no identity %v, listed %v", noIdentity, listed), func(t *testing.T) {
				testContainerWithoutASavedID(t, noIdentity, listed)
			})
		}
	}
}

// listed: a den list sees the container before Knoll saves its id.
func testContainerWithoutASavedID(t *testing.T, noIdentity, listed bool) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	own.newIdentity = noIdentity
	socket := &hookSocket{fakeSocket: newSocket(own)}
	home := tempHome(t)
	r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
	var atCreate store.Record
	socket.created = func(backend.Spec) {
		if listed {
			if _, err := r.List(ctx); err != nil {
				t.Errorf("list: %v", err)
			}
		}
		recs, err := r.store.List(ctx)
		if err != nil || len(recs) != 1 {
			t.Errorf("records %v, %v", recs, err)
			return
		}
		atCreate = recs[0]
	}
	b := shellDen(t, r, "dev")
	if atCreate.ContainerID != "" || atCreate.State != model.StateCreating {
		t.Fatalf("the record at the create: %+v", atCreate)
	}
	// Knoll stopped there, or the write of the id failed and the creation ended with an error.
	for _, state := range []model.DenState{model.StateCreating, model.StateError} {
		atCreate.State = state
		if state == model.StateError {
			atCreate.Error = "database is locked"
		}
		if err := errors.Join(r.store.SetCreated(ctx, atCreate), r.store.SetState(ctx, b.ID, state, atCreate.Error)); err != nil {
			t.Fatal(err)
		}
		r.Close()
		socket.set(other)
		r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
		wantElsewhere(t, r, atCreate)
		wantDetail(t, "delete", r.Delete(ctx, b.ID), model.DetailEngineOther)
	}
}

// The engine changes at the first check of a new den. Its answer is no error of the den.
func TestEngineChangesDuringCreation(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	for _, temporary := range []bool{false, true} {
		useEngine(t, r, socket.fakeSocket, own)
		var n atomic.Int32
		socket.on(func() {
			socket.inspect = func(string) error {
				if n.Add(1) == 1 {
					socket.set(other)
				}
				return nil
			}
		})
		b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, DeleteOnStop: temporary})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the end of the creation", func() bool { return !r.isCreating(b.ID) })
		if rec := stored(t, r, b.ID); rec.Error != "" {
			t.Errorf("knoll.db has the error %q", rec.Error)
		}
		wantElsewhere(t, r, stored(t, r, b.ID))
		useEngine(t, r, socket.fakeSocket, own)
		if got := getDen(t, r, b.ID); got.State != model.StateRunning {
			t.Fatalf("the den shows %s %q", got.State, got.Error)
		}
		if _, err := r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"}); err != nil {
			t.Fatal(err)
		}
	}
}

// One wrong "not found" does not delete a temporary den that runs.
func TestStartDoesNotDeleteADenThatRuns(t *testing.T) {
	ctx := context.Background()
	own := seedImages(newFake())
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	b := createEphemeral(t, r, "temp")
	if err := r.store.SetState(ctx, b.ID, model.StateError, "not ready after 1m0s"); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	socket.on(func() {
		socket.inspect = func(string) error {
			if n.Add(1) == 1 {
				return backend.ErrNotFound
			}
			return nil
		}
	})
	if _, err := r.Start(ctx, b.ID); err == nil {
		t.Error("the start worked without a look at the container")
	}
	stored(t, r, b.ID)
	if denContainer(own, b.ID) == nil {
		t.Fatal("the running container is gone")
	}
}

// The engine changes before the source of a clone starts again. The recovery starts it in its own engine.
func TestCloneSourceStartsInItsEngine(t *testing.T) {
	ctx := context.Background()
	own, other := cloneFake(), secondEngine()
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	src := cloneSourceDen(t, r, own, "dev")
	socket.on(func() {
		socket.start = func(id string) {
			if id == src.ContainerID {
				socket.on(func() { socket.start = nil })
				socket.set(other)
			}
		}
	})
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{Name: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r, res.Job.ID); j.State != model.JobFailed {
		t.Fatalf("job %+v", j)
	}
	if rows, err := r.store.Clones(ctx); err != nil || len(rows) != 1 {
		t.Errorf("journal %+v, %v", rows, err)
	}
	useEngine(t, r, socket.fakeSocket, other)
	useEngine(t, r, socket.fakeSocket, own)
	waitFor(t, "the end of the journal row", func() bool { rows, err := r.store.Clones(ctx); return err == nil && len(rows) == 0 })
	if got := getDen(t, r, src.ID); got.State != model.StateRunning || !denContainer(own, src.ID).Running {
		t.Fatalf("the source shows %s %q", got.State, got.Error)
	}
}

// The volume of a den stays in its engine when the engine changes in a delete. Then the delete did not work.
func TestDeleteFindsTheVolume(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	b := shellDen(t, r, "keep")
	socket.on(func() { socket.removeVolumes = func() { socket.set(other) } })
	wantDetail(t, "delete", r.Delete(ctx, b.ID), model.DetailEngineOther)
	stored(t, r, b.ID)
	socket.on(func() { socket.removeVolumes = nil })
	useEngine(t, r, socket.fakeSocket, own)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if len(own.volumes) != 0 || !isGone(r, b.ID) {
		t.Fatalf("volumes %v", own.volumes)
	}
}

// An engine gets a new identity and keeps its containers. The journal row follows the record of the den.
func TestCloneRecoveryUsesTheHomeOfTheDen(t *testing.T) {
	ctx := context.Background()
	own := cloneFake()
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
	src := cloneSourceDen(t, r, own, "dev")
	identity := own.info.Identity
	d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, HomesKnown: true, SourceHome: identity, TargetHome: identity, SourceStopped: true}
	if _, err := r.Stop(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	own.mu.Lock()
	own.info.Identity = "engine-new"
	own.mu.Unlock()
	if err := r.putPhase(ctx, newID(), src.ID, store.CloneLocal, phaseSourceStopped, &d); err != nil {
		t.Fatal(err)
	}
	expireInfo(r)
	if _, err := r.List(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the journal row", func() bool { rows, err := r.store.Clones(ctx); return err == nil && len(rows) == 0 })
	if got := getDen(t, r, src.ID); got.State != model.StateRunning {
		t.Fatalf("the source shows %s %q", got.State, got.Error)
	}
}

// A copy does not start without the identity of the engine: its journal row could not wait for it.
func TestCloneNeedsTheIdentityOfTheEngine(t *testing.T) {
	ctx := context.Background()
	own := cloneFake()
	socket := &hookSocket{fakeSocket: newSocket(own)}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	src := cloneSourceDen(t, r, own, "dev")
	socket.on(func() { socket.inspect = func(string) error { setDown(r, own, true); return nil } })
	if _, err := r.ExportDen(ctx, src.ID, false); err == nil {
		t.Fatal("the export worked")
	}
	if rows, err := r.store.Clones(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("journal %+v, %v", rows, err)
	}
}

// An entrance of a den elsewhere waits: no engine calls, no events. It starts when the engine is back.
func TestEntranceOfADenElsewhereWaits(t *testing.T) {
	shortEntranceTimes(t)
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	own.ports = map[int]string{5432: echoListener(t)}
	own.execHook = procListening(5432)
	socket := newSocket(own)
	home := tempHome(t)
	r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
	db, app := runningShell(t, r), runningShell(t, r)
	if _, err := r.SetPort(ctx, db.ID, 5432, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	e, err := r.CreateEntrance(ctx, app.ID, model.EntranceRequest{Den: db.ID, RemotePort: 5432, Mode: model.ForwardPersistent, CreatedBy: "cli"}, "")
	if err != nil {
		t.Fatal(err)
	}
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)
	r.Close()
	socket.set(other)
	r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
	events := len(actions(t, r, app.ID))
	waitFor(t, "the entrance waits for the engine", func() bool { // before the first pass it also waits, with another text
		got := waitEntrance(t, r, app.ID, e.ID, model.ForwardWaiting)
		return strings.Contains(got.Message, "in another engine")
	})
	time.Sleep(5 * entranceTick) // the kick of the start is over
	calls := func() int {
		other.mu.Lock()
		defer other.mu.Unlock()
		return other.infos + other.lists
	}
	before := calls()
	time.Sleep(10 * entranceTick)
	if n := calls() - before; n != 0 {
		t.Errorf("%d engine calls in 10 passes", n)
	}
	if now := actions(t, r, app.ID); len(now) != events {
		t.Errorf("new events: %v", now)
	}
	useEngine(t, r, socket, own)
	waitEntrance(t, r, app.ID, e.ID, model.ForwardListening)
}

// The home engine of a new den is the engine that made its container, not the one that Knoll saw last.
func TestHomeOfANewDenIsReadFresh(t *testing.T) {
	ctx := context.Background()
	own, other := cloneFake(), cloneFake()
	other.seq = 1000
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	src := cloneSourceDen(t, r, own, "src")
	archive := exportArchive(t, r, src.ID, false)
	if _, err := r.Engines(ctx); err != nil { // the info of the first engine is in the cache
		t.Fatal(err)
	}
	socket.set(other)
	keep, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "keep"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the creation", func() bool { return !r.isCreating(keep.ID) })
	if h := stored(t, r, keep.ID).HomeEngine; h != other.info.Identity {
		t.Errorf("home engine %q, want %q", h, other.info.Identity)
	}
	if in, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{Name: "in"}); err == nil {
		if h := stored(t, r, in.ID).HomeEngine; h != other.info.Identity {
			t.Errorf("import: home engine %q, want %q", h, other.info.Identity)
		}
	}
	socket.set(own)
	expireInfo(r)
	wantElsewhere(t, r, stored(t, r, keep.ID))
}
