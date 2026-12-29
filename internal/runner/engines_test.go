package runner

import (
	"context"
	"fmt"
	"path/filepath"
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

const (
	fakeDockerHost  = "unix:///fake/docker.sock"
	fakeBuiltinHost = "unix:///fake/builtin.sock"
)

// fakeDeps wires the docker option to dockerBE (nil: no socket found) and the
// builtin option to builtin, whose engine is builtinBE.
func fakeDeps(dockerBE, builtinBE *fakeBackend, builtin *fakeEngine) deps {
	dial := func(host string) (backend.Backend, error) {
		switch {
		case host == fakeDockerHost && dockerBE != nil:
			return dockerBE, nil
		case host == fakeBuiltinHost && builtinBE != nil:
			return builtinBE, nil
		}
		return &fakeBackend{infoErr: awayErr("dial " + host + ": connect: no such file")}, nil
	}
	d := deps{
		dial:    dial,
		dialTLS: func(host, _ string) (backend.Backend, error) { return dial(host) },
		candidates: func(custom string) []docker.Candidate {
			var out []docker.Candidate
			if custom != "" {
				out = append(out, docker.Candidate{Host: custom, Source: "custom endpoint", Selected: true, Named: true})
			}
			if dockerBE != nil {
				out = append(out, docker.Candidate{Host: fakeDockerHost, Source: "socket"})
			}
			return out
		},
		searched: func() string { return "DOCKER_HOST, docker context, /fake/docker.sock" },
	}
	if builtin != nil {
		d.builtin = builtin
	}
	return d
}

// fakeEngine is a built-in engine whose actions end at once, or with hold
// set, stay busy until finish or a cancel.
type fakeEngine struct {
	mu        sync.Mutex
	status    model.EngineStatus
	actions   []string
	hold      bool
	prev      model.EngineStatus // before the busy action
	target    model.EngineStatus // after the busy action
	argsSince time.Time          // RunscArgsSince
}

func (e *fakeEngine) Info(context.Context) model.Engine {
	e.mu.Lock()
	defer e.mu.Unlock()
	eng := model.Engine{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: e.status, Isolations: []string{"runsc", "runc"}}
	switch e.status {
	case model.EngineNotInstalled:
		eng.Actions = []string{model.EngineActionSetDefault, model.EngineActionInstall}
	case model.EngineStopped:
		eng.Actions = []string{model.EngineActionSetDefault, model.EngineActionStart, model.EngineActionRemove}
	case model.EngineInstalling, model.EngineStarting:
		eng.Actions = []string{model.EngineActionCancel}
		eng.Progress = &model.Progress{Step: "Download", Percent: 40, BytesDone: 40, BytesTotal: 100,
			Steps: []model.ProgressStep{{ID: "download", Label: "Download", State: model.StepActive, Weight: 100, BytesDone: 40, BytesTotal: 100}}}
	default:
		eng.Actions = []string{model.EngineActionSetDefault, model.EngineActionStop}
	}
	return eng
}

// busyLocked runs an action that ends in target, now or at finish.
func (e *fakeEngine) busyLocked(during, target model.EngineStatus) {
	if !e.hold {
		e.status = target
		return
	}
	e.prev, e.target, e.status = e.status, target, during
}

// finish ends the held action.
func (e *fakeEngine) finish() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status = e.target
}

func (e *fakeEngine) Do(_ context.Context, req model.EngineActionRequest) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.actions = append(e.actions, req.Action)
	switch req.Action {
	case model.EngineActionSetDefault, model.EngineActionStart:
		if e.status != model.EngineRunning {
			e.busyLocked(model.EngineStarting, model.EngineRunning)
		}
	case model.EngineActionInstall:
		if e.status != model.EngineNotInstalled {
			return fmt.Errorf("cannot %s now", req.Action)
		}
		e.busyLocked(model.EngineInstalling, model.EngineStopped)
	case model.EngineActionCancel:
		if e.status == model.EngineInstalling || e.status == model.EngineStarting {
			e.status = e.prev
		}
	case model.EngineActionStop:
		e.status = model.EngineStopped
	case model.EngineActionRemove:
		e.status = model.EngineNotInstalled
	case model.EngineActionRefresh:
	default:
		return fmt.Errorf("cannot %s now", req.Action)
	}
	return nil
}

func (e *fakeEngine) RunscArgsSince() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.argsSince
}

func (e *fakeEngine) setArgsSince(t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.argsSince = t
}

func (e *fakeEngine) DockerHost(context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch e.status {
	case model.EngineRunning:
		return fakeBuiltinHost, nil
	case model.EngineInstalling, model.EngineStarting, model.EngineStopping:
		return "", engine.ErrBusy
	}
	return "", engine.ErrNotRunning
}

func engineByID(t *testing.T, es []model.Engine, id string) model.Engine {
	t.Helper()
	for _, e := range es {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("no engine %s in %+v", id, es)
	return model.Engine{}
}

func TestStartWithoutAnyEngine(t *testing.T) {
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, nil, nil), Config{})
	ctx := context.Background()
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.DefaultEngine != "" || info.Ready || len(info.Engines) != 2 || info.Engines[0].Ready || info.Engines[1].Ready {
		t.Fatalf("info %+v", info)
	}
	if list, err := r.List(ctx); err != nil || len(list) != 0 {
		t.Fatalf("list without engine: %v %v", list, err)
	}
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell}); Code(err) != model.ErrUnavailable || err.Error() != msgNoRuntime {
		t.Errorf("create without engine: want 503 %q, got %v", msgNoRuntime, err)
	}
	if _, err := r.Exec(ctx, "0123456789ab", model.ExecRequest{Shell: "true"}); Code(err) != model.ErrNotFound {
		t.Errorf("exec of an unknown den: want not_found, got %v", err)
	}
	es, err := r.Engines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := engineByID(t, es, model.EngineDocker)
	if d.Status != model.EngineNotFound || d.Default || d.Recommended || len(d.Help) == 0 ||
		d.Detail != "No Docker engine found (DOCKER_HOST, docker context, /fake/docker.sock)." {
		t.Fatalf("docker engine %+v", d)
	}
	b := engineByID(t, es, model.EngineBuiltin)
	if b.Status != model.EngineUnsupported || b.Recommended || len(b.Actions) != 0 {
		t.Fatalf("builtin without a manager must be unsupported: %+v", b)
	}
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetDefault}); Code(err) != model.ErrConflict {
		t.Fatalf("set_default docker without docker: want conflict, got %v", err)
	}
	// The UI shows one button per listed action: every listed action must work.
	for _, a := range d.Actions {
		if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: a}); err != nil {
			t.Errorf("docker lists %q, but it fails: %v", a, err)
		}
	}
	for _, h := range d.Help {
		if h.Kind == model.HelpAction && h.Engine == model.EngineBuiltin {
			t.Errorf("help offers the built-in engine, which this build does not have: %+v", h)
		}
	}
	if _, err := r.EngineAction(ctx, "kata", model.EngineActionRequest{Action: model.EngineActionSetDefault}); Code(err) != model.ErrNotFound {
		t.Fatalf("unknown engine: want not_found, got %v", err)
	}
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionInstall}); Code(err) != model.ErrBadRequest {
		t.Fatalf("install docker: want bad_request, got %v", err)
	}
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetDefault, Endpoint: "ssh://x"}); Code(err) != model.ErrBadRequest {
		t.Fatalf("ssh endpoint: want bad_request, got %v", err)
	}
}

// "Use Built-in" shows on the Docker card only while the built-in engine can be made the default.
func TestUseBuiltinHelp(t *testing.T) {
	eng := &fakeEngine{status: model.EngineNotInstalled}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, newFake(), eng), Config{})
	ctx := context.Background()
	es, _ := r.Engines(ctx)
	if b := engineByID(t, es, model.EngineBuiltin); !b.Recommended {
		t.Fatalf("no default yet and no Docker: recommend the built-in engine: %+v", b)
	}
	offers := func() bool {
		es, _ := r.Engines(ctx)
		for _, h := range engineByID(t, es, model.EngineDocker).Help {
			if h.Kind == model.HelpAction && h.Engine == model.EngineBuiltin && h.Action == model.EngineActionSetDefault {
				return true
			}
		}
		return false
	}
	if !offers() {
		t.Fatal("Docker missing, built-in not installed: offer Use Built-in")
	}
	e, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionSetDefault})
	if err != nil || e.JobID == "" {
		t.Fatalf("set_default of an engine that is not installed is a runtime job: %+v %v", e, err)
	}
	if j := waitJob(t, r, e.JobID); j.State != model.JobDone || j.Title != "Set up Built-in runtime" {
		t.Fatalf("job %+v", j)
	}
	if offers() {
		t.Fatal("the built-in engine is the default: no Use Built-in")
	}
	es, _ = r.Engines(ctx)
	if b := engineByID(t, es, model.EngineBuiltin); b.Recommended || !b.Default {
		t.Fatalf("the default engine is never recommended: %+v", b)
	}
}

func TestDockerNotAnswering(t *testing.T) {
	f := newFake()
	f.infoErr = awayErr("dial unix /fake/docker.sock: connect: permission denied")
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(f, nil, nil), Config{})
	es, _ := r.Engines(context.Background())
	d := engineByID(t, es, model.EngineDocker)
	if d.Status != model.EngineNotFound || !strings.Contains(d.Detail, "permission denied") || !strings.Contains(d.Detail, fakeDockerHost) {
		t.Fatalf("detail must name the endpoint and the error: %+v", d)
	}
	if d.Help[0].Kind != model.HelpCommand || !strings.Contains(d.Help[0].Command, "usermod -aG docker") {
		t.Fatalf("permission denied needs the docker group help first: %+v", d.Help)
	}
}

// Knoll uses another engine when it cannot read DOCKER_HOST, and the card shows the error. A caller of a link does not
// see it: it names an endpoint.
func TestCardShowsAnEndpointThatKnollCannotUse(t *testing.T) {
	const bad = "no host:2375"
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
	waitEngine(t, r, model.EngineDocker)
	own := engineByID(t, mustEngines(t, r), model.EngineDocker)
	if own.Status != model.EngineRunning || own.Endpoint != fakeDockerHost || !strings.Contains(own.Detail, "DOCKER_HOST") || !strings.Contains(own.Detail, "unable to parse") {
		t.Errorf("card %+v", own)
	}
	es, err := r.Engines(WithLink(context.Background(), "l1"))
	if err != nil {
		t.Fatal(err)
	}
	if team := engineByID(t, es, model.EngineDocker); team.Detail != "" {
		t.Errorf("a caller of a link gets %q", team.Detail)
	}
}

// Without another Docker engine, the card names the source of an endpoint that Knoll cannot use, and the error. To wait or
// to restart Docker does not help. The engine behind it is not proven to be away: it can have dens.
func TestCardOfAnEndpointThatKnollCannotUse(t *testing.T) {
	for name, c := range map[string]struct{ host, certs, problem string }{
		"DOCKER_HOST is no address": {"no host:2375", "", "unable to parse"},
		"DOCKER_CERT_PATH is wrong": {"tcp://192.0.2.7:2376", filepath.Join(t.TempDir(), "gone"), "DOCKER_CERT_PATH"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DOCKER_CERT_PATH", c.certs)
			d := fakeDeps(nil, nil, nil)
			d.dial = dockerDeps(nil, nil).dial
			d.candidates = func(string) []docker.Candidate {
				return []docker.Candidate{{Host: c.host, Source: "DOCKER_HOST", Selected: true, Named: true}}
			}
			r := newEngineTestRunner(t, tempHome(t), d, Config{})
			if _, err := r.readyEngine(context.Background(), model.EngineDocker); !isSilent(err) {
				t.Errorf("the engine counts as away: %v", err)
			}
			own := engineByID(t, mustEngines(t, r), model.EngineDocker)
			for _, want := range []string{c.host, "(DOCKER_HOST)", c.problem} {
				if !strings.Contains(own.Detail, want) {
					t.Errorf("the card does not name %q: %s", want, own.Detail)
				}
			}
			es, err := r.Engines(WithLink(context.Background(), "l1"))
			if err != nil {
				t.Fatal(err)
			}
			team := engineByID(t, es, model.EngineDocker)
			if strings.Contains(team.Detail, c.host) || strings.Contains(team.Detail, c.problem) {
				t.Errorf("a caller of a link gets %q", team.Detail)
			}
			for _, detail := range []string{own.Detail, team.Detail} {
				if detail == "" || strings.Contains(detail, "Wait") || strings.Contains(detail, "restart Docker") {
					t.Errorf("the card says %q", detail)
				}
			}
		})
	}
}

func TestCustomDockerEndpoint(t *testing.T) {
	f := newFake()
	home := tempHome(t)
	d := fakeDeps(nil, nil, nil)
	inner := d.dial
	d.dial = func(host string) (backend.Backend, error) {
		if host == "tcp://10.1.2.3:2375" {
			return f, nil
		}
		return inner(host)
	}
	r := newEngineTestRunner(t, home, d, Config{})
	ctx := context.Background()
	if _, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetDefault, Endpoint: "tcp://10.9.9.9:2375"}); Code(err) != model.ErrConflict {
		t.Fatalf("dead custom endpoint: want conflict, got %v", err)
	}
	e, err := r.EngineAction(ctx, model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetDefault, Endpoint: "tcp://10.1.2.3:2375"})
	if err != nil || e.Status != model.EngineRunning || !e.Default || e.Endpoint != "tcp://10.1.2.3:2375" {
		t.Fatalf("set_default with a custom endpoint: %+v %v", e, err)
	}
	var saved string
	if ok, _ := configfile.Get(home, configDockerEndpoint, &saved); !ok || saved != "tcp://10.1.2.3:2375" {
		t.Fatalf("custom endpoint not saved: %q", saved)
	}
	if info, _ := r.Info(ctx); info.DefaultEngine != model.EngineDocker || !info.Engines[0].Ready {
		t.Fatalf("info %+v", info)
	}
}

// Both engines run at once: dens stay on their engine whatever the default is.
func TestTwoEngines(t *testing.T) {
	home := tempHome(t)
	dockerBE, builtinBE := seedImages(newFake()), seedImages(newFake())
	eng := &fakeEngine{status: model.EngineNotInstalled}
	r := newEngineTestRunner(t, home, fakeDeps(dockerBE, builtinBE, eng), Config{})
	ctx := context.Background()

	info, _ := r.Info(ctx)
	if info.DefaultEngine != model.EngineDocker || !info.Ready {
		t.Fatalf("docker answers, so it is the default without a choice: %+v", info)
	}
	onDocker, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "on-docker"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, onDocker.ID, model.StateRunning)
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Engine: model.EngineBuiltin}); ErrorDetail(err).Detail != model.DetailEngineNotReady {
		t.Fatalf("create on a builtin engine that is not running: want 409 engine_not_ready, got %v", err)
	}

	e, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionSetDefault})
	if err != nil || e.JobID == "" {
		t.Fatalf("set_default builtin: %+v %v", e, err)
	}
	waitJob(t, r, e.JobID)
	if e = engineByID(t, mustEngines(t, r), model.EngineBuiltin); !e.Default || e.Status != model.EngineRunning || e.JobID != "" {
		t.Fatalf("builtin after set_default: %+v", e)
	}
	var saved string
	if ok, _ := configfile.Get(home, configDefaultEngine, &saved); !ok || saved != model.EngineBuiltin {
		t.Fatalf("default engine not saved: %q", saved)
	}
	// The docker den keeps running and stays usable.
	if got, err := r.Get(ctx, onDocker.ID); err != nil || got.State != model.StateRunning || got.Engine != model.EngineDocker {
		t.Fatalf("docker den after the default changed: %+v %v", got, err)
	}
	if _, err := r.Exec(ctx, onDocker.ID, model.ExecRequest{Shell: "true"}); err != nil {
		t.Fatalf("exec on the docker den: %v", err)
	}
	onBuiltin, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "on-builtin"})
	if err != nil || onBuiltin.Engine != model.EngineBuiltin {
		t.Fatalf("create on the default engine: %+v %v", onBuiltin, err)
	}
	alsoDocker, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "also-docker", Engine: model.EngineDocker, Isolation: "runc"})
	if err != nil || alsoDocker.Engine != model.EngineDocker {
		t.Fatalf("create on docker by request: %+v %v", alsoDocker, err)
	}
	waitState(t, r, onBuiltin.ID, model.StateRunning)
	waitState(t, r, alsoDocker.ID, model.StateRunning)
	if builtinBE.count() != 1 || dockerBE.count() != 2 {
		t.Fatalf("containers: builtin %d docker %d", builtinBE.count(), dockerBE.count())
	}
	list, _ := r.List(ctx)
	if len(list) != 3 {
		t.Fatalf("list %+v", list)
	}
	for _, b := range list {
		if b.State != model.StateRunning {
			t.Fatalf("every den runs: %+v", b)
		}
	}
	es, _ := r.Engines(ctx)
	if d := engineByID(t, es, model.EngineDocker); d.Default || d.Status != model.EngineRunning || !slicesContain(d.Actions, model.EngineActionSetDefault) || d.Dens.Running != 2 || d.Recommended {
		t.Fatalf("docker card: %+v", d)
	}
	if b := engineByID(t, es, model.EngineBuiltin); !b.Default || slicesContain(b.Actions, model.EngineActionSetDefault) || b.Dens.Running != 1 {
		t.Fatalf("builtin card: %+v", b)
	}
	info, _ = r.Info(ctx)
	if info.Engines[0].ID != model.EngineBuiltin || !info.Engines[0].Default || !info.Engines[1].Ready || info.Dens.Running != 3 {
		t.Fatalf("info lists the default first and both ready: %+v", info)
	}
	r.Close()

	// The default survives a restart; both engines are usable at once.
	r2 := newEngineTestRunner(t, home, fakeDeps(dockerBE, builtinBE, eng), Config{})
	if info, _ := r2.Info(ctx); info.DefaultEngine != model.EngineBuiltin {
		t.Fatalf("after restart: %+v", info)
	}
	// Stopping the builtin engine stops only its dens.
	if _, err := r2.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStop}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r2.Get(ctx, onBuiltin.ID); got.State != model.StateStopped || !strings.Contains(got.Error, "Built-in") {
		t.Fatalf("builtin den while builtin is stopped: %+v", got)
	}
	if got, _ := r2.Get(ctx, onDocker.ID); got.State != model.StateRunning || got.Error != "" {
		t.Fatalf("docker den while builtin is stopped: %+v", got)
	}
	if _, err := r2.Exec(ctx, onBuiltin.ID, model.ExecRequest{Shell: "true"}); ErrorDetail(err).Detail != model.DetailEngineNotReady || !strings.Contains(err.Error(), "Built-in") {
		t.Fatalf("exec on a stopped engine: want engine_not_ready naming it, got %v", err)
	}
	if _, err := r2.Create(ctx, model.CreateDenRequest{Kind: model.KindShell}); ErrorDetail(err).Engine != model.EngineBuiltin || Code(err) != model.ErrConflict {
		t.Fatalf("create on the stopped default: want 409 naming builtin, got %v", err)
	}
	if info, _ := r2.Info(ctx); info.Ready || info.DefaultEngine != model.EngineBuiltin || info.Dens.Running != 2 {
		t.Fatalf("stopped default engine: not ready, docker dens still run: %+v", info)
	}
	e, err = r2.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStart})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r2, e.JobID); j.State != model.JobDone {
		t.Fatalf("start job %+v", j)
	}
	if got := waitState(t, r2, onBuiltin.ID, model.StateRunning); got.Error != "" {
		t.Fatalf("builtin den after start: %+v", got)
	}
	if err := r2.Delete(ctx, onBuiltin.ID); err != nil {
		t.Fatal(err)
	}
	if builtinBE.count() != 0 || dockerBE.count() != 2 {
		t.Fatalf("delete removes only its own container: builtin %d docker %d", builtinBE.count(), dockerBE.count())
	}
	if _, err := r2.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: "dance"}); Code(err) != model.ErrBadRequest {
		t.Fatalf("unknown action: want bad_request, got %v", err)
	}
	if _, err := r2.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionInstall}); Code(err) != model.ErrConflict {
		t.Fatalf("manager refusal must be a conflict, got %v", err)
	}
}

func TestMigrateEngineKey(t *testing.T) {
	home := tempHome(t)
	if err := configfile.Set(home, configLegacyEngine, model.EngineBuiltin); err != nil {
		t.Fatal(err)
	}
	eng := &fakeEngine{status: model.EngineRunning}
	r := newEngineTestRunner(t, home, fakeDeps(seedImages(newFake()), seedImages(newFake()), eng), Config{})
	if info, _ := r.Info(context.Background()); info.DefaultEngine != model.EngineBuiltin {
		t.Fatalf("old key engine must become the default: %+v", info)
	}
	var def, legacy string
	if ok, _ := configfile.Get(home, configDefaultEngine, &def); !ok || def != model.EngineBuiltin {
		t.Fatalf("default_engine = %q", def)
	}
	if ok, _ := configfile.Get(home, configLegacyEngine, &legacy); ok {
		t.Fatalf("old key engine must be gone, got %q", legacy)
	}
}

func slicesContain(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func mustEngines(t *testing.T, r *Runner) []model.Engine {
	t.Helper()
	es, err := r.Engines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func ended(state string) bool {
	return state == model.JobDone || state == model.JobFailed || state == model.JobCanceled
}

// waitJob waits until job id ends and returns it.
func waitJob(t *testing.T, r *Runner, id string) model.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, ok := r.Jobs().Get(id)
		if !ok {
			t.Fatalf("no job %s", id)
		}
		if ended(j.State) {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s still %s: %+v", id, j.State, j.Progress)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitJobState waits until job id is in state.
func waitJobState(t *testing.T, r *Runner, id, state string) model.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, _ := r.Jobs().Get(id)
		if j.State == state {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s is %s, want %s", id, j.State, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitJobProgress waits until job id copies the progress of the busy fake
// engine. A job is running before its engine action starts. Only this
// progress shows that the engine action is busy.
func waitJobProgress(t *testing.T, r *Runner, id string) model.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		j, _ := r.Jobs().Get(id)
		if j.Progress != nil && j.Progress.BytesDone == 40 {
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s is %s and does not copy the engine progress: %+v", id, j.State, j.Progress)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestEngineInstallAndStartAreJobs(t *testing.T) {
	eng := &fakeEngine{status: model.EngineNotInstalled, hold: true}
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(nil, newFake(), eng), Config{})
	ctx := context.Background()

	e, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionInstall})
	if err != nil || e.JobID == "" {
		t.Fatalf("install: %+v %v", e, err)
	}
	j := waitJobProgress(t, r, e.JobID)
	if j.State != model.JobRunning || j.Kind != model.JobRuntime || j.Engine != model.EngineBuiltin || j.Target != model.EngineActionInstall || j.Title != "Install Built-in runtime" {
		t.Fatalf("job %+v", j)
	}
	if again, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionInstall}); err != nil || again.JobID != e.JobID {
		t.Fatalf("a second install joins the job: %+v %v", again, err)
	}
	if _, err := r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r, e.JobID); j.State != model.JobCanceled {
		t.Fatalf("after cancel %+v", j)
	}
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); b.Status != model.EngineNotInstalled || b.JobID != "" {
		t.Fatalf("a canceled install leaves the engine not installed: %+v", b)
	}

	eng.mu.Lock()
	eng.hold = false
	eng.mu.Unlock()
	e, err = r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionInstall})
	if err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r, e.JobID); j.State != model.JobDone {
		t.Fatalf("install %+v", j)
	}
	eng.mu.Lock()
	eng.hold = true
	eng.mu.Unlock()
	e, err = r.EngineAction(ctx, model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStart})
	if err != nil {
		t.Fatal(err)
	}
	// A finish before the start action holds the engine ends nothing. Then the job never ends.
	waitJobProgress(t, r, e.JobID)
	eng.finish()
	if j := waitJob(t, r, e.JobID); j.State != model.JobDone || j.Title != "Start Built-in runtime" {
		t.Fatalf("start %+v", j)
	}
	if _, err := r.Images(ctx, model.EngineBuiltin); err != nil {
		t.Fatalf("a started engine answers: %v", err)
	}
}

func TestRecommended(t *testing.T) {
	// Docker answers: it runs, so nothing is recommended.
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(newFake(), newFake(), &fakeEngine{status: model.EngineNotInstalled}), Config{})
	for _, e := range mustEngines(t, r) {
		if e.Recommended {
			t.Fatalf("a running engine or an engine beside a running one is not recommended: %+v", e)
		}
	}
	// No Docker, built-in runs, no default saved: not recommended either.
	r = newEngineTestRunner(t, tempHome(t), fakeDeps(nil, newFake(), &fakeEngine{status: model.EngineRunning}), Config{})
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); b.Recommended {
		t.Fatalf("running built-in: %+v", b)
	}
	// No Docker, built-in stopped: recommend it until a default is saved.
	eng := &fakeEngine{status: model.EngineStopped}
	r = newEngineTestRunner(t, tempHome(t), fakeDeps(nil, newFake(), eng), Config{})
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); !b.Recommended {
		t.Fatalf("stopped built-in without a default: %+v", b)
	}
	e, err := r.EngineAction(context.Background(), model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionSetDefault})
	if err != nil {
		t.Fatal(err)
	}
	waitJob(t, r, e.JobID)
	if _, err := r.EngineAction(context.Background(), model.EngineBuiltin, model.EngineActionRequest{Action: model.EngineActionStop}); err != nil {
		t.Fatal(err)
	}
	if b := engineByID(t, mustEngines(t, r), model.EngineBuiltin); b.Recommended || b.Status != model.EngineStopped {
		t.Fatalf("a saved default ends the recommendation: %+v", b)
	}
}
