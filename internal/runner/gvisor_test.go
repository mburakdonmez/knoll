package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

// orbFixture is a runner whose Docker engine is a fake OrbStack: a fake orbctl restart
// reloads the runtimes of the fake engine from docker.json in a temp home.
type orbFixture struct {
	r        *Runner
	f        *fakeBackend
	userHome string
	cfg      string
	mu       sync.Mutex
	restarts int
	orbctl   bool
	down     time.Duration // how long the engine does not answer after a restart
	refuse   bool          // the engine does not start with runsc in its config, like a dockerd that refuses it
}

func newOrbFixture(t *testing.T, dockerJSON string) *orbFixture {
	t.Helper()
	x := &orbFixture{f: seedImages(newFake()), userHome: t.TempDir(), orbctl: true}
	x.f.info.OperatingSystem, x.f.info.Arch, x.f.info.Runtimes = "OrbStack", "arm64", []string{"runc"}
	x.cfg = filepath.Join(x.userHome, ".orbstack", "config", "docker.json")
	if err := os.MkdirAll(filepath.Dir(x.cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if dockerJSON != "" {
		os.WriteFile(x.cfg, []byte(dockerJSON), 0o600)
		x.reload()
	}
	tarball := filepath.Join(t.TempDir(), "gvisor.tgz")
	writeGVisorTarball(t, tarball)
	env := &engine.GVisorEnv{
		Home: t.TempDir(), UserHome: x.userHome, GOOS: "darwin",
		Getenv: func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			x.mu.Lock()
			defer x.mu.Unlock()
			if name == "orbctl" && x.orbctl {
				return "/usr/local/bin/orbctl", nil
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
			if filepath.Base(name) == "orbctl" && strings.Join(args, " ") == "restart docker" {
				x.mu.Lock()
				x.restarts++
				down, refuse := x.down, x.refuse
				x.mu.Unlock()
				if b, _ := os.ReadFile(x.cfg); refuse && strings.Contains(string(b), `"runsc"`) {
					x.f.mu.Lock()
					x.f.infoErr = fmt.Errorf("%w: dial %s: connect: no such file", backend.ErrUnavailable, fakeDockerHost)
					x.f.mu.Unlock()
					return nil, errors.New("Job for docker.service failed because the control process exited with error code")
				}
				x.reload()
				x.f.mu.Lock()
				x.f.infoErr = nil
				if down > 0 {
					x.f.infoErr = fmt.Errorf("%w: dial %s: connect: no such file", backend.ErrUnavailable, fakeDockerHost)
					time.AfterFunc(down, func() {
						x.f.mu.Lock()
						x.f.infoErr = nil
						x.f.mu.Unlock()
					})
				}
				x.f.mu.Unlock()
				return nil, nil
			}
			return nil, errors.New("unexpected command " + name)
		},
		Download:     func(context.Context, string, *engine.Tracker, string) (string, error) { return tarball, nil },
		DownloadSize: func(string) int64 { return 100 },
	}
	d := fakeDeps(x.f, nil, nil)
	d.gvisorEnv, d.detectGVisor = env, engine.DetectGVisor
	x.r = newEngineTestRunner(t, t.TempDir(), d, Config{})
	return x
}

// reload is dockerd reading docker.json at its start.
func (x *orbFixture) reload() {
	var c struct {
		Runtimes map[string]json.RawMessage `json:"runtimes"`
	}
	b, _ := os.ReadFile(x.cfg)
	_ = json.Unmarshal(b, &c)
	rts := []string{"runc"}
	if c.Runtimes["runsc"] != nil {
		rts = append(rts, "runsc")
	}
	x.f.mu.Lock()
	x.f.info.Runtimes = rts
	x.f.mu.Unlock()
}

func (x *orbFixture) restartCount() int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.restarts
}

func (x *orbFixture) docker(t *testing.T) model.Engine {
	t.Helper()
	x.r.dropGVisorCache()
	e, err := x.r.findEngine(context.Background(), model.EngineDocker)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (x *orbFixture) run(t *testing.T, action string) model.Job {
	t.Helper()
	e, err := x.r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: action})
	if err != nil {
		t.Fatal(err)
	}
	if e.JobID == "" {
		t.Fatalf("%s queued no job", action)
	}
	return waitJob(t, x.r, e.JobID)
}

func writeGVisorTarball(t *testing.T, path string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"runsc", "#!/bin/sh\n"}, {"gvisor-bin/helper", "x"}} {
		tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

const userDockerJSON = `{"debug":true,"runtimes":{"kata":{"path":"/opt/kata"}}}`

func TestGVisorAddOnOrbStack(t *testing.T) {
	x := newOrbFixture(t, userDockerJSON)
	// A running container of the user: the confirm counts it.
	x.f.mu.Lock()
	x.f.conts["user1"] = &fakeContainer{Container: backend.Container{ID: "user1", Running: true, Status: "running"}}
	x.f.mu.Unlock()

	e := x.docker(t)
	if e.GVisor == nil || e.GVisor.Setup != model.GVisorOrbStack || e.GVisor.Running != 1 || e.GVisor.Latest != engine.GVisorRelease() {
		t.Fatalf("gvisor = %+v", e.GVisor)
	}
	if !slices.Contains(e.Actions, model.EngineActionAddGVisor) || slices.Contains(e.Actions, model.EngineActionRemoveGVisor) {
		t.Fatalf("actions = %v", e.Actions)
	}
	if j := x.run(t, model.EngineActionAddGVisor); j.State != model.JobDone {
		t.Fatalf("job = %s: %s", j.State, j.Error)
	}
	var m map[string]any
	b, _ := os.ReadFile(x.cfg)
	json.Unmarshal(b, &m)
	rts := m["runtimes"].(map[string]any)
	if m["debug"] != true || rts["kata"] == nil || rts["runsc"] == nil {
		t.Fatalf("docker.json = %s", b)
	}
	if bak, _ := os.ReadFile(x.cfg + ".bak-knoll"); string(bak) != userDockerJSON {
		t.Fatalf("backup = %s", bak)
	}
	if x.restartCount() != 1 {
		t.Fatalf("restarts = %d", x.restartCount())
	}
	if cs, _ := x.f.List(context.Background(), map[string]string{labelGVisorCheck: x.r.nodeID}); len(cs) > 0 {
		t.Fatalf("test container left: %+v", cs)
	}
	var rec gvisorRecord
	if ok, _ := configfile.Get(x.r.cfg.Home, configDockerGVisor, &rec); !ok || rec.Version != engine.GVisorRelease() || rec.Setup != model.GVisorOrbStack {
		t.Fatalf("record = %+v", rec)
	}
	e = x.docker(t)
	if !slices.Contains(e.Isolations, model.RuntimeRunsc) || e.DefaultIsolation != model.RuntimeRunsc {
		t.Fatalf("isolations = %v default %q", e.Isolations, e.DefaultIsolation)
	}
	if e.GVisor.Version != engine.GVisorRelease() || !e.GVisor.Present ||
		!slices.Contains(e.Actions, model.EngineActionRemoveGVisor) || slices.Contains(e.Actions, model.EngineActionAddGVisor) ||
		slices.Contains(e.Actions, model.EngineActionUpdateGVisor) {
		t.Fatalf("after add: gvisor %+v actions %v", e.GVisor, e.Actions)
	}

	// Remove: only our key goes, the default isolation runsc is dropped.
	if _, err := x.r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetIsolation, Isolation: "runsc"}); err != nil {
		t.Fatal(err)
	}
	if j := x.run(t, model.EngineActionRemoveGVisor); j.State != model.JobDone {
		t.Fatalf("remove job = %s: %s", j.State, j.Error)
	}
	b, _ = os.ReadFile(x.cfg)
	m = nil
	json.Unmarshal(b, &m)
	rts = m["runtimes"].(map[string]any)
	if rts["runsc"] != nil || rts["kata"] == nil || m["debug"] != true {
		t.Fatalf("docker.json after remove = %s", b)
	}
	if _, err := os.Stat(filepath.Join(x.userHome, ".orbstack", "knoll-gvisor")); !os.IsNotExist(err) {
		t.Fatal("gVisor files left")
	}
	if ok, _ := configfile.Get(x.r.cfg.Home, configDockerGVisor, &rec); ok {
		t.Fatal("record left")
	}
	if x.r.isolationDefault(model.EngineDocker) == model.RuntimeRunsc {
		t.Fatal("default isolation runsc left after remove")
	}
	if e := x.docker(t); !slices.Contains(e.Actions, model.EngineActionAddGVisor) || x.restartCount() != 2 {
		t.Fatalf("after remove: actions %v restarts %d", e.Actions, x.restartCount())
	}
}

func TestGVisorVerifyFailureRollsBack(t *testing.T) {
	x := newOrbFixture(t, userDockerJSON)
	x.f.execHook = func(context.Context, backend.ExecOptions) (backend.ExecResult, error) {
		return backend.ExecResult{ExitCode: 1}, nil
	}
	j := x.run(t, model.EngineActionAddGVisor)
	if j.State != model.JobFailed || !strings.Contains(j.Error, "old daemon config back") {
		t.Fatalf("job = %s: %s", j.State, j.Error)
	}
	if b, _ := os.ReadFile(x.cfg); string(b) != userDockerJSON {
		t.Fatalf("docker.json not restored: %s", b)
	}
	if x.restartCount() != 2 {
		t.Fatalf("restarts = %d, want 2 (change, rollback)", x.restartCount())
	}
	if info, _ := x.f.Info(context.Background()); info.HasRuntime(model.RuntimeRunsc) {
		t.Fatal("runsc still live")
	}
	if _, err := os.Stat(filepath.Join(x.userHome, ".orbstack", "knoll-gvisor")); !os.IsNotExist(err) {
		t.Fatal("gVisor files left after the rollback")
	}
	var rec gvisorRecord
	if ok, _ := configfile.Get(x.r.cfg.Home, configDockerGVisor, &rec); ok {
		t.Fatal("record after a failure")
	}
	if e := x.docker(t); !slices.Contains(e.Actions, model.EngineActionAddGVisor) {
		t.Fatalf("actions = %v", e.Actions)
	}
}

// TestGVisorRefusedConfigRollsBack: Docker does not start with the new config (systemctl restart fails).
// Knoll puts the old config back and restarts Docker again.
func TestGVisorRefusedConfigRollsBack(t *testing.T) {
	x := newOrbFixture(t, userDockerJSON)
	x.mu.Lock()
	x.refuse = true
	x.mu.Unlock()
	j := x.run(t, model.EngineActionAddGVisor)
	if j.State != model.JobFailed || !strings.Contains(j.Error, "control process exited") || !strings.Contains(j.Error, "old daemon config back") {
		t.Fatalf("job = %s: %s", j.State, j.Error)
	}
	if b, _ := os.ReadFile(x.cfg); string(b) != userDockerJSON {
		t.Fatalf("docker.json not restored: %s", b)
	}
	if x.restartCount() != 2 {
		t.Fatalf("restarts = %d, want 2 (refused, rollback)", x.restartCount())
	}
	if _, err := x.f.Info(context.Background()); err != nil {
		t.Fatalf("Docker does not answer after the rollback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(x.userHome, ".orbstack", "knoll-gvisor")); !os.IsNotExist(err) {
		t.Fatal("gVisor files left after the rollback")
	}
}

// TestGVisorWaitsForTheEngineThatRestarts: while the restarted engine does not answer, another engine
// (Docker Desktop on /var/run/docker.sock) answers with runsc. The wait and the check must not use it.
func TestGVisorWaitsForTheEngineThatRestarts(t *testing.T) {
	x := newOrbFixture(t, userDockerJSON)
	x.docker(t) // attached to fakeDockerHost
	const otherHost = "unix:///fake/desktop.sock"
	other := seedImages(newFake()) // runc and runsc
	dial, candidates := x.r.deps.dial, x.r.deps.candidates
	x.r.deps.dial = func(host string) (backend.Backend, error) {
		if host == otherHost {
			return other, nil
		}
		return dial(host)
	}
	x.r.deps.candidates = func(custom string) []docker.Candidate {
		return append(candidates(custom), docker.Candidate{Host: otherHost, Source: "socket"})
	}
	x.mu.Lock()
	x.down = time.Second
	x.mu.Unlock()

	if j := x.run(t, model.EngineActionAddGVisor); j.State != model.JobDone {
		t.Fatalf("job = %s: %s", j.State, j.Error)
	}
	x.r.engineMu.Lock()
	host := x.r.conns[model.EngineDocker].host
	x.r.engineMu.Unlock()
	if host != fakeDockerHost {
		t.Fatalf("Docker endpoint after the add = %s, want %s", host, fakeDockerHost)
	}
	other.mu.Lock()
	created := other.seq
	other.mu.Unlock()
	if created != 0 || x.restartCount() != 1 {
		t.Fatalf("containers on the other engine = %d, restarts = %d", created, x.restartCount())
	}
	if e := x.docker(t); e.Endpoint != fakeDockerHost || !slices.Contains(e.Isolations, model.RuntimeRunsc) {
		t.Fatalf("engine = %s isolations %v", e.Endpoint, e.Isolations)
	}
}

func TestGVisorUpdateOffered(t *testing.T) {
	x := newOrbFixture(t, "")
	old := filepath.Join(x.userHome, ".orbstack", "knoll-gvisor", "20250101.0", "runsc")
	os.MkdirAll(filepath.Dir(old), 0o755)
	os.WriteFile(old, []byte("x"), 0o755)
	os.WriteFile(x.cfg, []byte(`{"runtimes":{"runsc":{"path":"`+old+`"}}}`), 0o600)
	x.reload()
	e := x.docker(t)
	if e.GVisor.Version != "20250101.0" || !slices.Contains(e.Actions, model.EngineActionUpdateGVisor) {
		t.Fatalf("gvisor %+v actions %v", e.GVisor, e.Actions)
	}
	if j := x.run(t, model.EngineActionUpdateGVisor); j.State != model.JobDone {
		t.Fatalf("job = %s: %s", j.State, j.Error)
	}
	if _, err := os.Stat(filepath.Dir(old)); !os.IsNotExist(err) {
		t.Fatal("the old release stays")
	}
	if e := x.docker(t); e.GVisor.Version != engine.GVisorRelease() || slices.Contains(e.Actions, model.EngineActionUpdateGVisor) {
		t.Fatalf("after update: %+v %v", e.GVisor, e.Actions)
	}
}

func TestGVisorLeavesOtherSetups(t *testing.T) {
	// runsc that the user set up: shown, never changed.
	x := newOrbFixture(t, `{"runtimes":{"runsc":{"path":"/Users/me/.orbstack/runsc/runsc"}}}`)
	e := x.docker(t)
	if e.GVisor == nil || !e.GVisor.Present || e.GVisor.Version != "" || slices.ContainsFunc(e.Actions, gvisorAction) {
		t.Fatalf("user runsc: gvisor %+v actions %v", e.GVisor, e.Actions)
	}
	if _, err := x.r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionRemoveGVisor}); Code(err) != model.ErrConflict {
		t.Fatalf("remove of the user runsc: %v", err)
	}

	// Not OrbStack (a remote Linux Docker): no gVisor actions.
	y := newOrbFixture(t, "")
	y.f.mu.Lock()
	y.f.info.OperatingSystem = "Ubuntu 24.04.3 LTS"
	y.f.mu.Unlock()
	y.r.engineMu.Lock()
	y.r.conns[model.EngineDocker].info = nil
	y.r.engineMu.Unlock()
	if e := y.docker(t); e.GVisor != nil || slices.ContainsFunc(e.Actions, gvisorAction) {
		t.Fatalf("not OrbStack: %+v %v", e.GVisor, e.Actions)
	}
	if _, err := y.r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionAddGVisor}); Code(err) != model.ErrConflict {
		t.Fatalf("add on another engine: %v", err)
	}

	// OrbStack without orbctl: the problem shows, nothing changes.
	z := newOrbFixture(t, userDockerJSON)
	z.orbctl = false
	e = z.docker(t)
	if e.GVisor == nil || !strings.Contains(e.GVisor.Problem, "orbctl") || slices.ContainsFunc(e.Actions, gvisorAction) {
		t.Fatalf("no orbctl: %+v %v", e.GVisor, e.Actions)
	}
	if _, err := z.r.EngineAction(context.Background(), model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionAddGVisor}); err == nil || !strings.Contains(err.Error(), "orbctl") {
		t.Fatalf("add without orbctl: %v", err)
	}
	if b, _ := os.ReadFile(z.cfg); string(b) != userDockerJSON {
		t.Fatal("docker.json changed")
	}
}

func TestEngineDefaultIsolation(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, t.TempDir(), f, Config{})
	ctx := context.Background()
	e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetIsolation, Isolation: "runc"})
	if err != nil {
		t.Fatal(err)
	}
	if e.DefaultIsolation != "runc" || !slices.Contains(e.Actions, model.EngineActionSetIsolation) {
		t.Fatalf("engine = %+v", e)
	}
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	if b.Isolation != "runc" {
		t.Fatalf("isolation = %s, want the engine default runc", b.Isolation)
	}
	if b, _ := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Isolation: "runsc"}); b.Isolation != "runsc" {
		t.Fatalf("an explicit isolation wins: %s", b.Isolation)
	}
	ni, _ := r.Info(ctx)
	if ne := ni.Engine(model.EngineDocker); ne == nil || ne.DefaultIsolation != "runc" {
		t.Fatalf("node engine = %+v", ne)
	}
	// It survives a restart of the runner.
	r2 := newTestRunner(t, r.cfg.Home, f, Config{NodeID: r.nodeID})
	if r2.isolationDefault(model.EngineDocker) != "runc" {
		t.Fatal("isolation not saved")
	}
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetIsolation, Isolation: "kata"}); Code(err) != model.ErrBadRequest {
		t.Fatalf("unknown isolation: %v", err)
	}
	f.mu.Lock()
	f.info.Runtimes = []string{"runc"}
	f.mu.Unlock()
	r.engineMu.Lock()
	r.conns[model.EngineDocker].info = nil
	r.engineMu.Unlock()
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetIsolation, Isolation: "runsc"}); Code(err) != model.ErrConflict {
		t.Fatalf("runsc on an engine without it: %v", err)
	}
	if e, _ := r.findEngine(ctx, model.EngineDocker); slices.Contains(e.Actions, model.EngineActionSetIsolation) {
		t.Fatal("set_isolation offered with one isolation")
	}
}
