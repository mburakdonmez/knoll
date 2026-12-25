package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// chosenHost is the Docker endpoint that the user chose (docker_endpoint). fakeDockerHost is the default socket.
const chosenHost = "unix:///fake/chosen.sock"

// twoEngines has the engine chosen at chosenHost and the engine usual at the default socket.
func twoEngines(chosen, usual backend.Backend) deps {
	d := fakeDeps(newFake(), nil, nil) // for the candidates
	d.dial = func(host string) (backend.Backend, error) {
		switch {
		case host == chosenHost && chosen != nil:
			return chosen, nil
		case host == fakeDockerHost && usual != nil:
			return usual, nil
		}
		return &fakeBackend{infoErr: fmt.Errorf("%w: dial %s: no such file", backend.ErrUnavailable, host)}, nil
	}
	return d
}

// secondEngine is an engine whose container ids differ from the ids of newFake.
func secondEngine() *fakeBackend {
	f := seedImages(newFake())
	f.seq = 1000
	return f
}

// fakeSocket is one endpoint: the engine behind it can change.
type fakeSocket struct{ *switchBackend }

func newSocket(f *fakeBackend) fakeSocket {
	s := fakeSocket{&switchBackend{}}
	s.set(f)
	return s
}

func (fakeSocket) Close() error { return nil }

func setEndpoint(t *testing.T, home, endpoint string) {
	t.Helper()
	if err := configfile.Set(home, configDockerEndpoint, endpoint); err != nil {
		t.Fatal(err)
	}
}

func loseConfig(t *testing.T, home string) {
	t.Helper()
	if err := os.Remove(filepath.Join(home, "config.json")); err != nil {
		t.Fatal(err)
	}
}

// expireInfo ends the cache of the engine info and of a probe that found no engine, as engineInfoTTL and dockerProbeTTL do.
func expireInfo(r *Runner) {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	r.docker.at = r.docker.at.Add(-2 * dockerProbeTTL)
	for _, c := range r.conns {
		c.infoAt = c.infoAt.Add(-2 * engineInfoTTL)
	}
}

// waitStarted waits for the end of the engine calls that each start makes in the background (removeEncoders, with f
// as the engine in use). They refresh the engine info: a test that makes the info old or counts calls must wait.
func waitStarted(t *testing.T, f *fakeBackend) {
	t.Helper()
	waitFor(t, "the engine calls of the start", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.encoderLists > 0
	})
}

func shellDen(t *testing.T, r *Runner, name string) model.Den {
	t.Helper()
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell, Name: name, Env: map[string]string{"KEY": "value"}})
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

func stored(t *testing.T, r *Runner, id string) store.Record {
	t.Helper()
	rec, err := r.store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("knoll.db lost den %s: %v", id, err)
	}
	return rec
}

func getDen(t *testing.T, r *Runner, id string) model.Den {
	t.Helper()
	b, err := r.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// wantElsewhere checks what a den shows while another engine than its own is in use, and that its record stays.
func wantElsewhere(t *testing.T, r *Runner, before store.Record) {
	t.Helper()
	r.sweepDeleteOnStop(context.Background())
	b := getDen(t, r, before.ID)
	want := "not in the Docker engine that Knoll uses now"
	if before.ContainerID == "" && homeIdentity(before) == "" {
		want = "does not know if a container of the den exists"
	}
	if b.State != model.StateStopped || !b.EngineOther || strings.Contains(b.Error, "removed outside") ||
		!strings.Contains(b.Error, want) || !strings.Contains(b.Error, "--forget") || strings.Contains(b.Error, "unix://") {
		t.Fatalf("den %s shows %s %q (engine_other %v)", b.Name, b.State, b.Error, b.EngineOther)
	}
	now := stored(t, r, before.ID)
	if now.State != before.State || now.Error != before.Error || now.ContainerID != before.ContainerID || now.HomeEngine != before.HomeEngine {
		t.Fatalf("the record of %s changed:\n got %s %q %q\nwant %s %q %q", b.Name, now.State, now.Error, now.HomeEngine, before.State, before.Error, before.HomeEngine)
	}
}

func wantDetail(t *testing.T, what string, err error, detail string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s worked, want 409 %q", what, detail)
	} else if Code(err) != model.ErrConflict || ErrorDetail(err).Detail != detail {
		t.Errorf("%s = %v (detail %q), want 409 %q", what, err, ErrorDetail(err).Detail, detail)
	}
}

// useEngine puts f behind the socket, and reads the dens until the runner knows it.
func useEngine(t *testing.T, r *Runner, socket fakeSocket, f *fakeBackend) {
	t.Helper()
	socket.set(f)
	expireInfo(r)
	if _, err := r.List(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// wantBack checks that a den runs in its own engine, with everything that only knoll.db has.
func wantBack(t *testing.T, r *Runner, id string) {
	t.Helper()
	b := getDen(t, r, id)
	if b.State != model.StateRunning || b.Error != "" || b.EngineOther {
		t.Fatalf("den %s after its engine is back: %s %q", b.Name, b.State, b.Error)
	}
	if _, err := r.Exec(context.Background(), id, model.ExecRequest{Shell: "true"}); err != nil {
		t.Fatalf("exec in %s: %v", b.Name, err)
	}
	if stored(t, r, id).Env["KEY"] != "value" || len(b.Ports) != 1 || b.Ports[0] != 8080 {
		t.Fatalf("den %s lost its environment or its ports: %+v", b.Name, b)
	}
}

// The case of the issue: config.json loses docker_endpoint, and the engine at the default socket answers.
func TestLostEndpointKeepsTheDens(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	setEndpoint(t, home, chosenHost)
	r := newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	keep := shellDen(t, r, "keep")
	temp, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "temp", DeleteOnStop: true, Env: map[string]string{"KEY": "value"}})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, temp.ID, model.StateRunning)
	for _, id := range []string{keep.ID, temp.ID} {
		if _, err := r.SetPort(ctx, id, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
			t.Fatal(err)
		}
	}
	before := []store.Record{stored(t, r, keep.ID), stored(t, r, temp.ID)}
	logs := map[string][]string{}
	for _, rec := range before {
		logs[rec.ID] = logTexts(t, r, ctx, rec.ID)
	}
	r.Close()

	loseConfig(t, home)
	r = newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	for _, rec := range before {
		wantElsewhere(t, r, rec)
		if got := logTexts(t, r, ctx, rec.ID); !slices.Equal(got, logs[rec.ID]) {
			t.Errorf("the activity log of %s has %v, before %v", rec.Name, got, logs[rec.ID])
		}
	}
	// The new engine works, and its dens are not mixed with the others.
	if b := shellDen(t, r, "new"); b.EngineOther {
		t.Fatalf("new den %+v", b)
	}

	// The user selects the engine in Runtimes: no restart, and each den is as before.
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
		t.Fatal(err)
	}
	wantBack(t, r, keep.ID)
	wantBack(t, r, temp.ID)
}

// The same with a restart of Knoll between the two engines.
func TestSwitchBackAfterRestart(t *testing.T) {
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	setEndpoint(t, home, chosenHost)
	r := newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	b := shellDen(t, r, "keep")
	if _, err := r.SetPort(context.Background(), b.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	r.Close()
	loseConfig(t, home)
	r = newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	getDen(t, r, b.ID)
	r.Close()
	setEndpoint(t, home, chosenHost)
	r = newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	wantBack(t, r, b.ID)
}

// A delete in the wrong engine must not say that the data is gone.
func TestDeleteElsewhereIsRefused(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	r := newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	keep, temp := shellDen(t, r, "keep"), createEphemeral(t, r, "temp")
	if _, err := r.SetPort(ctx, keep.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r = newEngineTestRunner(t, home, twoEngines(nil, other), Config{})
	for _, b := range []model.Den{keep, temp} {
		wantDetail(t, "delete of "+b.Name, r.Delete(ctx, b.ID), model.DetailEngineOther)
		wantDetail(t, "delete of a removed link", r.Delete(WithReachableOnly(ctx), b.ID), model.DetailEngineOther)
		// No internal path deletes the record either.
		rec := stored(t, r, b.ID)
		if err := r.remove(ctx, other, rec); err == nil {
			t.Errorf("remove(%s) in the wrong engine worked", b.Name)
		}
		stored(t, r, b.ID)
		if denContainer(own, b.ID) == nil {
			t.Errorf("the container of %s is gone", b.Name)
		}
	}
	if ps, err := r.store.Ports(ctx, keep.ID); err != nil || len(ps) != 1 {
		t.Errorf("ports %v, %v", ps, err)
	}
}

// Every call that uses or changes a den elsewhere gives one answer.
func TestCallsOnADenElsewhere(t *testing.T) {
	ctx := WithLink(context.Background(), "team")
	home := tempHome(t)
	own, other := cloneFake(), secondEngine()
	desk := func(r *Runner, name string) string {
		b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindDesktop, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		waitState(t, r, b.ID, model.StateRunning)
		return b.ID
	}
	r := newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	id := desk(r, "desk")
	if _, err := r.SetPort(ctx, id, 8080, model.PortProtocolTCP, model.PortRequest{}, "u1"); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r = newEngineTestRunner(t, home, twoEngines(nil, other), Config{})
	before := stored(t, r, id)
	on := true
	calls := map[string]func() error{
		"start":      func() error { _, err := r.Start(ctx, id); return err },
		"stop":       func() error { _, err := r.Stop(ctx, id); return err },
		"restart":    func() error { _, err := r.Restart(ctx, id); return err },
		"exec":       func() error { _, err := r.Exec(ctx, id, model.ExecRequest{Shell: "true"}); return err },
		"terminal":   func() error { _, err := r.Terminal(ctx, id, 80, 24); return err },
		"vnc":        func() error { _, err := r.DialVNC(ctx, id); return err },
		"screenshot": func() error { _, err := r.Screenshot(ctx, id); return err },
		"logs":       func() error { _, err := r.Logs(ctx, id, 10); return err },
		"files":      func() error { _, err := r.StatFile(ctx, id, "/tmp", true, false); return err },
		"port":       func() error { _, err := r.OpenPort(ctx, id, 8080, PortTunnel, 0); return err },
		"set port": func() error {
			_, err := r.SetPort(ctx, id, 9090, model.PortProtocolTCP, model.PortRequest{}, "u1")
			return err
		},
		"clone source": func() error { _, err := r.CloneSource(ctx, id); return err },
		"clone":        func() error { _, err := r.Clone(ctx, id, model.CloneRequest{}); return err },
		"export":       func() error { _, err := r.ExportDen(ctx, id, true); return err },
		"settings":     func() error { _, _, err := r.Update(ctx, id, model.UpdateDenRequest{DeleteOnStop: &on}); return err },
		"secrets": func() error {
			_, err := r.SetSecrets(WithSecretsGrant(ctx, testGrant, testUser), id, model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "one", Env: "ONE"}}})
			return err
		},
		"recording": func() error { _, err := r.StartRecording(ctx, id, model.RecordingRequest{}, "u1"); return err },
		"entrance": func() error {
			_, err := r.CreateEntrance(ctx, id, model.EntranceRequest{Den: id, RemotePort: 8080}, "be_0123456789ab")
			return err
		},
	}
	for name, call := range calls {
		wantDetail(t, name, call(), model.DetailEngineOther)
	}
	wantElsewhere(t, r, before)
	if other.count() != 0 {
		t.Errorf("the calls made %d containers in the wrong engine", other.count())
	}
}

// Knoll 0.3.1 saved "the container was removed outside knoll" in the wrong engine. Its own engine corrects this.
func TestWrongRemovedStateCorrectsItself(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	f := seedImages(newFake())
	r := newTestRunner(t, home, f, Config{})
	runs, stops, other := shellDen(t, r, "runs"), shellDen(t, r, "stops"), shellDen(t, r, "other")
	stopDens(t, r, stops)
	spoil := func() {
		for _, id := range []string{runs.ID, stops.ID} {
			if err := r.store.SetState(ctx, id, model.StateError, msgContainerGone); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.store.SetState(ctx, other.ID, model.StateError, "not ready after 1m0s"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string) {
		t.Helper()
		if b := getDen(t, r, runs.ID); b.State != model.StateRunning || b.Error != "" {
			t.Fatalf("%s: the den that runs shows %s %q", when, b.State, b.Error)
		}
		if _, err := r.Exec(ctx, runs.ID, model.ExecRequest{Shell: "true"}); err != nil {
			t.Fatalf("%s: exec: %v", when, err)
		}
		if b := getDen(t, r, stops.ID); b.State != model.StateStopped || b.Error != "" {
			t.Fatalf("%s: the stopped den shows %s %q", when, b.State, b.Error)
		}
		if b := getDen(t, r, other.ID); b.State != model.StateError || b.Error != "not ready after 1m0s" {
			t.Fatalf("%s: another error shows %s %q", when, b.State, b.Error)
		}
	}
	spoil()
	check("in a list")
	spoil()
	r.Close()
	r = newTestRunner(t, home, f, Config{})
	check("after a start")
}

// What happens to one engine in normal use does not make it another engine.
func TestSameEngineAfterNormalEvents(t *testing.T) {
	noSweep(t)
	ctx := context.Background()
	events := map[string]func(t *testing.T, r *Runner, f *fakeBackend){
		"restart": func(t *testing.T, r *Runner, f *fakeBackend) {
			f.mu.Lock()
			f.infoErr = errors.New("down")
			f.mu.Unlock()
			expireInfo(r)
			if _, err := r.List(ctx); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.infoErr = nil
			f.mu.Unlock()
			if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh}); err != nil {
				t.Fatal(err)
			}
		},
		"update": func(_ *testing.T, r *Runner, f *fakeBackend) {
			f.mu.Lock()
			f.info.Engine, f.info.KernelVersion, f.info.Name = "docker 99.0", "99.0", "another-name"
			f.mu.Unlock()
			expireInfo(r)
		},
		"gvisor setup": func(_ *testing.T, r *Runner, f *fakeBackend) {
			f.mu.Lock()
			f.info.Runtimes = []string{"runc", "runsc", "runsc-kvm"}
			f.mu.Unlock()
			expireInfo(r)
		},
		"socket path": func(t *testing.T, r *Runner, _ *fakeBackend) {
			if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRefresh, Endpoint: chosenHost}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, event := range events {
		t.Run(name, func(t *testing.T) {
			f := seedImages(newFake())
			r := newEngineTestRunner(t, tempHome(t), twoEngines(f, f), Config{})
			keep, gone, temp := shellDen(t, r, "keep"), shellDen(t, r, "gone"), createEphemeral(t, r, "temp")
			event(t, r, f)
			for _, id := range []string{keep.ID, gone.ID, temp.ID} {
				if b := getDen(t, r, id); b.State != model.StateRunning || b.EngineOther {
					t.Fatalf("den %s shows %s %q", b.Name, b.State, b.Error)
				}
			}
			// It is still the home engine: a container that a user removed is removed, and a delete works.
			for _, id := range []string{gone.ID, temp.ID} {
				if err := f.Remove(ctx, denContainer(f, id).ID); err != nil {
					t.Fatal(err)
				}
			}
			if b := getDen(t, r, gone.ID); b.State != model.StateError || b.Error != msgContainerGone || b.EngineOther {
				t.Fatalf("a removed container shows %s %q", b.State, b.Error)
			}
			wantGone(t, r, f, temp.ID, msgContainerGone)
			for _, id := range []string{gone.ID, keep.ID} {
				if err := r.Delete(ctx, id); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}
			if f.count() != 0 {
				t.Fatalf("%d containers left", f.count())
			}
		})
	}
}

// A factory reset gives an engine a new identity at the same socket. The user can remove the dens from Knoll.
func TestResetEngine(t *testing.T) {
	ctx := context.Background()
	socket := newSocket(seedImages(newFake()))
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	a, b := shellDen(t, r, "a"), createEphemeral(t, r, "b")
	before := []store.Record{stored(t, r, a.ID), stored(t, r, b.ID)}
	socket.set(secondEngine())
	expireInfo(r)
	for _, rec := range before {
		wantElsewhere(t, r, rec)
		wantDetail(t, "delete", r.Delete(ctx, rec.ID), model.DetailEngineOther)
		if err := r.Forget(ctx, rec.ID); err != nil {
			t.Fatalf("forget: %v", err)
		}
		if _, err := r.Get(ctx, rec.ID); Code(err) != model.ErrNotFound {
			t.Fatalf("get after forget: %v", err)
		}
	}
	shellDen(t, r, "a") // the name is free again
}

// Dens of Knoll 0.3.1 have no home engine in knoll.db. Only a container is a proof.
func TestUpdateFromVersionWithoutHomeEngine(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	r := newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	keep, temp := shellDen(t, r, "keep"), createEphemeral(t, r, "temp")
	old := func() {
		for _, id := range []string{keep.ID, temp.ID} {
			if err := r.store.SetHomeEngine(ctx, id, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	old()
	before := []store.Record{stored(t, r, keep.ID), stored(t, r, temp.ID)}
	r.Close()

	// The first start after the update is in another engine: it takes nothing over and deletes nothing.
	r = newEngineTestRunner(t, home, twoEngines(nil, other), Config{})
	for _, rec := range before {
		wantElsewhere(t, r, rec)
		wantDetail(t, "delete", r.Delete(ctx, rec.ID), model.DetailEngineOther)
	}
	r.Close()

	// In the right engine the containers prove it.
	r = newEngineTestRunner(t, home, twoEngines(nil, own), Config{})
	for _, id := range []string{keep.ID, temp.ID} {
		if b := getDen(t, r, id); b.State != model.StateRunning || stored(t, r, id).HomeEngine != own.info.Identity {
			t.Fatalf("den %s: %s, home engine %q", b.Name, b.State, stored(t, r, id).HomeEngine)
		}
	}
	// Then a removed container is removed.
	if err := own.Remove(ctx, denContainer(own, keep.ID).ID); err != nil {
		t.Fatal(err)
	}
	if b := getDen(t, r, keep.ID); b.State != model.StateError || b.Error != msgContainerGone {
		t.Fatalf("a removed container shows %s %q", b.State, b.Error)
	}
}

// A creation of 0.3.1 that failed before it had a container has nothing in any engine: the normal delete works.
func TestDeleteOfAFailedCreationOfAnOldVersion(t *testing.T) {
	ctx := context.Background()
	r := newTestRunner(t, tempHome(t), seedImages(newFake()), Config{})
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Image: "example/missing:1"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateError)
	if err := r.store.SetHomeEngine(ctx, b.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := getDen(t, r, b.ID); got.EngineOther || !strings.Contains(got.Error, "pull access denied") {
		t.Fatalf("den %+v", got)
	}
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
}

// One socket path leads to another engine, and back, in one process. The info of the engine is cached.
func TestEngineChangesBehindOnePath(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	keep, temp := shellDen(t, r, "keep"), createEphemeral(t, r, "temp")
	before := []store.Record{stored(t, r, keep.ID), stored(t, r, temp.ID)}
	for round := range 2 {
		socket.set(other) // the cache still has the identity of own
		if round == 1 {
			expireInfo(r)
		}
		for _, rec := range before {
			wantElsewhere(t, r, rec)
		}
		socket.set(own)
		if round == 1 {
			expireInfo(r)
		}
		for _, rec := range before {
			if b := getDen(t, r, rec.ID); b.State != model.StateRunning || b.EngineOther {
				t.Fatalf("round %d: den %s shows %s %q", round, b.Name, b.State, b.Error)
			}
		}
	}

	// The socket changes between the list of one engine and the question which engine it is.
	other.listed = func() { socket.set(own) }
	socket.set(other)
	for _, rec := range before {
		if b := getDen(t, r, rec.ID); b.Error == msgContainerGone {
			t.Fatalf("den %s shows %q", b.Name, b.Error)
		}
		socket.set(other)
		if err := r.Delete(ctx, rec.ID); err == nil && denContainer(own, rec.ID) != nil {
			t.Fatalf("the delete of %s says that it worked", rec.Name)
		}
	}
	other.listed = nil
	socket.set(own)
	expireInfo(r)
	for _, rec := range before {
		if denContainer(own, rec.ID) != nil {
			stored(t, r, rec.ID)
		}
	}
}

// The engine changes in the middle of a restart: the start does not find the container.
func TestEngineChangesDuringRestart(t *testing.T) {
	ctx := context.Background()
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	keep, temp := shellDen(t, r, "keep"), createEphemeral(t, r, "temp")
	own.stopped = func() { socket.set(other) }
	for _, b := range []model.Den{keep, temp} {
		socket.set(own)
		expireInfo(r)
		_, err := r.Restart(ctx, b.ID)
		wantDetail(t, "restart of "+b.Name, err, model.DetailEngineOther)
		if rec := stored(t, r, b.ID); rec.Error != "" {
			t.Fatalf("the record of %s has the error %q", b.Name, rec.Error)
		}
	}
}

// Podman gives another ID at each call, so Knoll cannot know which engine it is. It never says "removed".
func TestEngineWithoutIdentity(t *testing.T) {
	noSweep(t)
	ctx := context.Background()
	f := seedImages(newFake())
	f.newIdentity = true
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	keep, gone, temp := shellDen(t, r, "keep"), shellDen(t, r, "gone"), createEphemeral(t, r, "temp")
	if h := stored(t, r, keep.ID).HomeEngine; h != homeUnknown {
		t.Fatalf("home engine %q", h)
	}
	for _, id := range []string{gone.ID, temp.ID} {
		if err := f.Remove(ctx, denContainer(f, id).ID); err != nil {
			t.Fatal(err)
		}
		wantElsewhere(t, r, stored(t, r, id))
		if err := r.Forget(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if b := getDen(t, r, keep.ID); b.State != model.StateRunning {
		t.Fatalf("a den that runs shows %s %q", b.State, b.Error)
	}
	// A temporary den that stops is there, and goes.
	temp = createEphemeral(t, r, "temp")
	f.exit(temp.ID)
	wantGone(t, r, f, temp.ID, "its main process ended")
	// A creation whose container does not run yet, and one that failed, can be deleted. TestDeleteBeforeTheCreateCall
	// has the creation without a container.
	block := make(chan struct{})
	f.set(func() { f.startBlock = block })
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the container", func() bool { return stored(t, r, b.ID).ContainerID != "" })
	if got := getDen(t, r, b.ID); got.State != model.StateCreating {
		t.Fatalf("a new den shows %s %q", got.State, got.Error)
	}
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatalf("delete of a creation: %v", err)
	}
	close(block)
	f.set(func() { f.startBlock = nil })
	if b, err = r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Image: "example/missing:1"}); err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateError)
	for _, id := range []string{b.ID, keep.ID} {
		if err := r.Delete(ctx, id); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if f.count() != 0 {
		t.Fatalf("%d containers left", f.count())
	}
}

// Forget is only for a den elsewhere. The den comes back when its engine is used again.
func TestForget(t *testing.T) {
	// noticed: the runner knows about the other engine before the call, or it still has the info of the first one.
	for _, noticed := range []bool{true, false} {
		t.Run(fmt.Sprintf("noticed %v", noticed), func(t *testing.T) {
			ctx := context.Background()
			own, other := seedImages(newFake()), secondEngine()
			socket := newSocket(own)
			r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
			b, gone := shellDen(t, r, "keep"), shellDen(t, r, "gone")
			if _, err := r.SetPort(ctx, b.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "local"); err != nil {
				t.Fatal(err)
			}
			// The engine in use has the container, or is the home engine of a den without one.
			if err := own.Remove(ctx, denContainer(own, gone.ID).ID); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{b.ID, gone.ID} {
				wantDetail(t, "forget in the home engine", r.Forget(ctx, id), "")
				stored(t, r, id)
			}
			if err := r.Forget(WithLink(ctx, "team"), b.ID); Code(err) != model.ErrNotFound {
				t.Fatalf("forget through a link that does not have the den: %v", err)
			}
			if noticed {
				useEngine(t, r, socket, other)
			} else {
				socket.set(other)
			}
			if err := r.Forget(ctx, b.ID); err != nil {
				t.Fatal(err)
			}
			if ps, err := r.store.Ports(ctx, b.ID); err != nil || len(ps) != 0 {
				t.Fatalf("ports after forget %v, %v", ps, err)
			}
			if denContainer(own, b.ID) == nil {
				t.Fatal("forget removed the container")
			}
			useEngine(t, r, socket, own)
			if got := getDen(t, r, b.ID); got.Name != "keep" || got.State != model.StateRunning || len(got.Ports) != 0 {
				t.Fatalf("the den that came back: %+v", got)
			}
		})
	}
}

// Knoll asks which engine it is only when it must conclude something.
func TestNoExtraEngineCalls(t *testing.T) {
	ctx := context.Background()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	waitStarted(t, f)
	b := shellDen(t, r, "keep")
	calls := func(what string, infos, lists int, fn func() error) {
		t.Helper()
		f.mu.Lock()
		i, l := f.infos, f.lists
		f.mu.Unlock()
		if err := fn(); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.infos-i != infos || f.lists-l != lists {
			t.Errorf("%s: %d info and %d list calls, want %d and %d", what, f.infos-i, f.lists-l, infos, lists)
		}
	}
	calls("list", 0, 1, func() error { _, err := r.List(ctx); return err })
	calls("exec", 0, 1, func() error { _, err := r.Exec(ctx, b.ID, model.ExecRequest{Shell: "true"}); return err })
	expireInfo(r)
	calls("list with an old info", 1, 1, func() error { _, err := r.List(ctx); return err })
	calls("delete", 1, 1, func() error { return r.Delete(ctx, b.ID) }) // is it still the engine of the den?
}

// A creation that a stop of Knoll interrupted is decided by its own engine only.
func TestInterruptedCreationWaitsForItsEngine(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
	b := shellDen(t, r, "keep")
	if err := r.store.SetState(ctx, b.ID, model.StateCreating, ""); err != nil {
		t.Fatal(err)
	}
	before := stored(t, r, b.ID)
	r.Close()
	socket.set(other)
	r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
	wantElsewhere(t, r, before)
	useEngine(t, r, socket, own)
	if got := getDen(t, r, b.ID); got.State != model.StateRunning {
		t.Fatalf("den shows %s %q", got.State, got.Error)
	}
}

// The journal of an interrupted clone waits for the engine that has the source and the leftovers.
func TestCloneRecoveryWaitsForItsEngine(t *testing.T) {
	ctx := context.Background()
	for _, forget := range []bool{false, true} {
		t.Run(fmt.Sprintf("forget %v", forget), func(t *testing.T) {
			home := tempHome(t)
			own, other := cloneFake(), secondEngine()
			socket := newSocket(own)
			r := newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
			src := cloneSourceDen(t, r, own, "dev")
			stopDens(t, r, src.Den)
			ref := cloneRepository + "aaaaaaaaaaaa:000000000000"
			if _, err := own.Commit(ctx, src.ContainerID, ref, nil, false); err != nil {
				t.Fatal(err)
			}
			identity := own.info.Identity
			partial := store.Record{Den: model.Den{ID: "aaaaaaaaaaaa", Name: "dev-copy", Kind: model.KindShell, Engine: model.EngineDocker,
				Isolation: model.RuntimeRunc, Image: src.Image, State: model.StateCreating, CreatedAt: time.Now()}, Managed: true, ContainerImage: ref, HomeEngine: identity}
			d := cloneData{Name: "dev-copy", SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, Mode: "stop", RootFS: model.RootFSKeep,
				HomeVolume: true, SourceRunning: true, SourceStopped: true, CommitRef: ref, HomesKnown: true, SourceHome: identity, TargetHome: identity}
			if err := r.store.InsertClone(ctx, partial, nil, store.Clone{ID: partial.ID, SourceID: src.ID, Direction: store.CloneLocal, Phase: phaseSnapshotted, Data: mustJSON(t, d)}); err != nil {
				t.Fatal(err)
			}
			if err := r.createCloneContainer(ctx, own, &partial, true); err != nil {
				t.Fatal(err)
			}
			r.Close()

			socket.set(other)
			r = newEngineTestRunner(t, home, twoEngines(nil, socket), Config{})
			r.recoverClones(ctx)
			if _, err := r.store.Clone(ctx, partial.ID); err != nil {
				t.Fatalf("another engine ended the journal row: %v", err)
			}
			stored(t, r, partial.ID)
			if forget {
				// The engine is gone for good: without its dens, the row has nothing to wait for.
				for _, id := range []string{src.ID, partial.ID} {
					if err := r.Forget(ctx, id); err != nil {
						t.Fatal(err)
					}
				}
				waitFor(t, "the end of the journal row", func() bool { rows, err := r.store.Clones(ctx); return err == nil && len(rows) == 0 })
				return
			}
			socket.set(own)
			expireInfo(r)
			getDen(t, r, src.ID)
			waitFor(t, "the end of the journal row", func() bool { rows, err := r.store.Clones(ctx); return err == nil && len(rows) == 0 })
			if b := getDen(t, r, src.ID); b.State != model.StateRunning {
				t.Fatalf("the source shows %s %q", b.State, b.Error)
			}
			if own.count() != 1 || len(cloneImages(own)) != 0 {
				t.Fatalf("leftovers: %d containers, images %v", own.count(), cloneImages(own))
			}
		})
	}
}

// Runtimes tells how many dens wait for another engine and where it was. A team sees only its own dens.
func TestEnginesShowDensElsewhere(t *testing.T) {
	ctx := context.Background()
	home := tempHome(t)
	own, other := seedImages(newFake()), secondEngine()
	setEndpoint(t, home, chosenHost)
	r := newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	shellDen(t, r, "a")
	linkDen(t, r, "team", model.CreateDenRequest{Name: "b"})
	if e := engineByID(t, mustEngines(t, r), model.EngineDocker); len(e.OtherEngines) != 0 {
		t.Fatalf("other engines %+v", e.OtherEngines)
	}
	r.Close()
	loseConfig(t, home)
	r = newEngineTestRunner(t, home, twoEngines(own, other), Config{})
	for link, want := range map[string]int{"": 2, "team": 1, "other": 0} {
		c := ctx
		if link != "" {
			c = WithLink(ctx, link)
		}
		es, err := r.Engines(c)
		if err != nil {
			t.Fatal(err)
		}
		got := engineByID(t, es, model.EngineDocker).OtherEngines
		if want == 0 && len(got) == 0 {
			continue
		}
		endpoint := chosenHost
		if link != "" {
			endpoint = "" // only the operator of the node gets it
		}
		if len(got) != 1 || got[0].Dens != want || got[0].Endpoint != endpoint {
			t.Errorf("link %q: other engines %+v, want %d dens at %q", link, got, want, endpoint)
		}
	}
}
