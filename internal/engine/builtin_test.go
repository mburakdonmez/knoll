package engine

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakePlatform is an in-memory platform. Long actions block on gate when set.
type fakePlatform struct {
	mu        sync.Mutex
	status    model.EngineStatus
	calls     []string
	thenStart bool
	gate      chan struct{}
	failWith  error
	res       model.EngineResources
	noSize    bool // the engine shares the host (Linux, Windows)
	upgrades  int  // reads of daemon.json: one for each configuration update
	endpoint  string
	config    []byte // daemon.json; nil: one with runscArgs
	mtime     time.Time
	writes    int
	reloads   int
	restarts  int
	onReload  func() error
	onRestart func() error
}

func (f *fakePlatform) requirements(res model.EngineResources) []model.Requirement {
	return []model.Requirement{req(model.RequirementCPU, "cpus", new(res.CPUs <= 8))}
}
func (f *fakePlatform) host() model.Capacity {
	return model.Capacity{CPUs: 8, MemoryMB: 16384, DiskFreeMB: 20 * 1024}
}
func (f *fakePlatform) resources() *model.EngineResources {
	if f.noSize {
		return nil
	}
	return &model.EngineResources{CPUs: 1}
}

func (f *fakePlatform) probe(context.Context) probeResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := probeResult{Status: f.status}
	if f.status == model.EngineRunning {
		r.Endpoint = f.endpoint
		if r.Endpoint == "" {
			r.Endpoint = "unix:///fake.sock"
		}
	}
	return r
}

func (f *fakePlatform) installPlan(bool) []stepSpec {
	return []stepSpec{{id: "dl", label: "Download", bytes: 100 << 20}, {id: "install", label: "Install", secs: 10}}
}
func (f *fakePlatform) startPlan(model.EngineResources) []stepSpec {
	return []stepSpec{{id: "start", label: "Start", secs: 10}}
}

func (f *fakePlatform) step(ctx context.Context, name string, t *tracker, to model.EngineStatus) error {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	gate, fail := f.gate, f.failWith
	f.mu.Unlock()
	t.begin(name)
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail != nil {
		return fail
	}
	t.done(name)
	f.mu.Lock()
	f.status = to
	f.mu.Unlock()
	return nil
}

func (f *fakePlatform) install(ctx context.Context, res model.EngineResources, thenStart bool, t *tracker) error {
	f.mu.Lock()
	f.thenStart, f.res = thenStart, res
	f.mu.Unlock()
	t.begin("dl")
	t.received("dl", 50<<20)
	return f.step(ctx, "install", t, model.EngineStopped)
}
func (f *fakePlatform) start(ctx context.Context, _ model.EngineResources, t *tracker) error {
	return f.step(ctx, "start", t, model.EngineRunning)
}
func (f *fakePlatform) stop(ctx context.Context) error {
	return f.step(ctx, "stop", nil, model.EngineStopped)
}
func (f *fakePlatform) remove(ctx context.Context) error {
	return f.step(ctx, "remove", nil, model.EngineNotInstalled)
}
func (f *fakePlatform) cleanup(_ context.Context, op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "cleanup "+op)
	return nil
}
func (f *fakePlatform) readConfig(context.Context) ([]byte, time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.upgrades++
	if f.config == nil {
		f.config = []byte(`{"runtimes":{"runsc":{"path":"/x/runsc","runtimeArgs":["--platform=systrap","--overlay2=none","--allow-suid"]}}}`)
	}
	return f.config, f.mtime, nil
}
func (f *fakePlatform) writeConfig(_ context.Context, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	f.config = data
	return nil
}
func (f *fakePlatform) reload(context.Context) error {
	f.mu.Lock()
	f.reloads++
	fn := f.onReload
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}
func (f *fakePlatform) restart(context.Context) error {
	f.mu.Lock()
	f.restarts++
	fn := f.onRestart
	f.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return nil
}

func do(t *testing.T, b *builtin, action string) {
	t.Helper()
	if err := b.Do(context.Background(), model.EngineActionRequest{Action: action}); err != nil {
		t.Fatalf("Do(%s): %v", action, err)
	}
	b.wait()
}

// waitInfo polls Info until ok holds.
func waitInfo(t *testing.T, b *builtin, ok func(model.Engine) bool) model.Engine {
	t.Helper()
	var e model.Engine
	for range 400 {
		if e = b.Info(context.Background()); ok(e) {
			return e
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout, last info %+v", e)
	return e
}

func TestLifecycle(t *testing.T) {
	f := &fakePlatform{status: model.EngineNotInstalled}
	b := newBuiltin(f)
	ctx := context.Background()

	e := b.Info(ctx)
	if e.ID != model.EngineBuiltin || e.Name != engineName || e.Status != model.EngineNotInstalled {
		t.Fatalf("info = %+v", e)
	}
	if !slices.Equal(e.Actions, []string{"set_default", "install"}) || len(e.Isolations) != 0 {
		t.Fatalf("actions %v isolations %v", e.Actions, e.Isolations)
	}
	if e.Host == nil || e.Host.CPUs != 8 || e.Resources == nil || e.Resources.MemoryMB != DefaultMemoryMB {
		t.Fatalf("host %+v resources %+v", e.Host, e.Resources)
	}
	if _, err := b.DockerHost(ctx); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("DockerHost before install: %v", err)
	}

	do(t, b, model.EngineActionInstall)
	if e := b.Info(ctx); e.Status != model.EngineStopped || !slices.Equal(e.Actions, []string{"set_default", "start", "remove"}) {
		t.Fatalf("after install: %s %v", e.Status, e.Actions)
	}
	if f.thenStart {
		t.Fatal("install alone must not ask to keep the engine up")
	}

	do(t, b, model.EngineActionStart)
	e = b.Info(ctx)
	if e.Status != model.EngineRunning || e.Endpoint != "unix:///fake.sock" || !slices.Equal(e.Isolations, []string{"runsc", "runc"}) {
		t.Fatalf("after start: %+v", e)
	}
	if h, err := b.DockerHost(ctx); err != nil || h != "unix:///fake.sock" {
		t.Fatalf("DockerHost = %q, %v", h, err)
	}
	if f.upgrades != 1 {
		t.Fatalf("a started engine gets its configuration updated once, got %d", f.upgrades)
	}

	do(t, b, model.EngineActionStop)
	if e := b.Info(ctx); e.Status != model.EngineStopped {
		t.Fatalf("after stop: %s", e.Status)
	}
	do(t, b, model.EngineActionRemove)
	if e := b.Info(ctx); e.Status != model.EngineNotInstalled {
		t.Fatalf("after remove: %s", e.Status)
	}
	want := []string{"install", "start", "stop", "remove"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
}

func TestUseInstallsThenStarts(t *testing.T) {
	f := &fakePlatform{status: model.EngineNotInstalled}
	b := newBuiltin(f)
	req := model.EngineActionRequest{Action: model.EngineActionSetDefault, Resources: &model.EngineResources{MemoryMB: 2048}}
	if err := b.Do(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	b.wait()
	if !slices.Equal(f.calls, []string{"install", "start"}) || !f.thenStart {
		t.Fatalf("calls %v thenStart %v", f.calls, f.thenStart)
	}
	// Zero fields take the platform's current values, then the defaults.
	want := model.EngineResources{CPUs: 1, MemoryMB: 2048, DiskGB: DefaultDiskGB}
	if f.res != want {
		t.Fatalf("resources %+v, want %+v", f.res, want)
	}
	// use on a running engine starts nothing; it updates the configuration.
	do(t, b, model.EngineActionSetDefault)
	if len(f.calls) != 2 || f.upgrades != 2 {
		t.Fatalf("calls %v upgrades %d", f.calls, f.upgrades)
	}
}

func TestProgressSteps(t *testing.T) {
	gate := make(chan struct{})
	f := &fakePlatform{status: model.EngineNotInstalled, gate: gate}
	b := newBuiltin(f)
	ctx := context.Background()
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionSetDefault}); err != nil {
		t.Fatal(err)
	}
	e := waitInfo(t, b, func(e model.Engine) bool { return e.Progress != nil && e.Progress.Step == "Download, Install" })
	p := e.Progress
	if e.Status != model.EngineInstalling || len(p.Steps) != 3 {
		t.Fatalf("during install: %+v", e)
	}
	ids := []string{p.Steps[0].ID, p.Steps[1].ID, p.Steps[2].ID}
	if !slices.Equal(ids, []string{"dl", "install", "start"}) || p.Steps[2].State != model.StepPending {
		t.Fatalf("install and start steps must be listed at once: %+v", p.Steps)
	}
	var sum float64
	for _, s := range p.Steps {
		sum += s.Weight
	}
	if sum < 99.99 || sum > 100.01 {
		t.Fatalf("weights add up to %v", sum)
	}
	if p.BytesTotal != 100<<20 || p.BytesDone != 50<<20 {
		t.Fatalf("bytes %d / %d", p.BytesDone, p.BytesTotal)
	}
	// Half of the download is in: percent is half the download weight.
	if want := p.Steps[0].Weight / 2; p.Percent < want-0.01 || p.Percent > want+5 {
		t.Fatalf("percent %v, want about %v", p.Percent, want)
	}
	if !slices.Equal(e.Actions, []string{"cancel", "remove"}) {
		t.Fatalf("actions during install: %v", e.Actions)
	}
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStart}); !errors.Is(err, ErrConflict) {
		t.Fatalf("start while installing: %v", err)
	}
	if _, err := b.DockerHost(ctx); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("DockerHost while installing: %v", err)
	}
	close(gate)
	b.wait()
	if e := b.Info(ctx); e.Status != model.EngineRunning || e.Progress != nil {
		t.Fatalf("after use: %+v", e)
	}
}

func TestCancelInstall(t *testing.T) {
	f := &fakePlatform{status: model.EngineNotInstalled, gate: make(chan struct{})}
	b := newBuiltin(f)
	ctx := context.Background()
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionSetDefault}); err != nil {
		t.Fatal(err)
	}
	waitInfo(t, b, func(e model.Engine) bool { return e.Status == model.EngineInstalling })
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
		t.Fatal(err)
	}
	b.wait()
	e := b.Info(ctx)
	if e.Status != model.EngineNotInstalled || e.Detail != "" || e.Progress != nil {
		t.Fatalf("after cancel: %+v", e)
	}
	if !slices.Equal(f.calls, []string{"install", "cleanup install"}) {
		t.Fatalf("calls %v", f.calls)
	}
	// Cancel when idle does nothing; install afterwards works.
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.gate = nil
	f.mu.Unlock()
	do(t, b, model.EngineActionInstall)
	if e := b.Info(ctx); e.Status != model.EngineStopped {
		t.Fatalf("install after cancel: %+v", e)
	}
}

func TestCancelStart(t *testing.T) {
	f := &fakePlatform{status: model.EngineStopped, gate: make(chan struct{})}
	b := newBuiltin(f)
	ctx := context.Background()
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStart}); err != nil {
		t.Fatal(err)
	}
	waitInfo(t, b, func(e model.Engine) bool { return e.Status == model.EngineStarting })
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionCancel}); err != nil {
		t.Fatal(err)
	}
	b.wait()
	if e := b.Info(ctx); e.Status != model.EngineStopped || e.Detail != "" {
		t.Fatalf("after cancel: %+v", e)
	}
	if !slices.Equal(f.calls, []string{"start", "cleanup start"}) {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestRemoveCancelsInstall(t *testing.T) {
	f := &fakePlatform{status: model.EngineNotInstalled, gate: make(chan struct{})}
	b := newBuiltin(f)
	ctx := context.Background()
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionInstall}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.gate = nil // remove itself does not block
	f.mu.Unlock()
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionRemove}); err != nil {
		t.Fatal(err)
	}
	b.wait()
	e := b.Info(ctx)
	if e.Status != model.EngineNotInstalled || e.Detail != "" {
		t.Fatalf("after cancel+remove: %+v", e)
	}
	if !slices.Equal(f.calls, []string{"install", "remove"}) {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestErrorWithHelp(t *testing.T) {
	help := []model.HelpItem{commandHelp("Set up as root", "sudo sh x")}
	f := &fakePlatform{status: model.EngineNotInstalled, failWith: &helpError{msg: "root needed", help: help}}
	b := newBuiltin(f)
	ctx := context.Background()
	do(t, b, model.EngineActionInstall)
	e := b.Info(ctx)
	if e.Status != model.EngineError || e.Detail != "root needed" || !slices.Equal(e.Help, help) {
		t.Fatalf("error info: %+v", e)
	}
	if e.Progress == nil || e.Progress.Steps[1].State != model.StepFailed {
		t.Fatalf("the failed step must stay visible: %+v", e.Progress)
	}
	if !slices.Contains(e.Actions, model.EngineActionInstall) || !slices.Contains(e.Actions, model.EngineActionRefresh) {
		t.Fatalf("error actions: %v", e.Actions)
	}
	// The user runs the printed commands: the probe changes and the error goes.
	f.mu.Lock()
	f.status = model.EngineStopped
	f.mu.Unlock()
	b.mu.Lock()
	b.invalidateLocked()
	b.mu.Unlock()
	if e := b.Info(ctx); e.Status != model.EngineStopped || e.Detail != "" || e.Progress != nil {
		t.Fatalf("after fix: %+v", e)
	}
}

func TestRefreshClearsError(t *testing.T) {
	f := &fakePlatform{status: model.EngineNotInstalled, failWith: errors.New("boom")}
	b := newBuiltin(f)
	do(t, b, model.EngineActionInstall)
	if e := b.Info(context.Background()); e.Status != model.EngineError {
		t.Fatalf("want error, got %s", e.Status)
	}
	do(t, b, model.EngineActionRefresh)
	if e := b.Info(context.Background()); e.Status != model.EngineNotInstalled {
		t.Fatalf("after refresh: %s", e.Status)
	}
}

func TestResourceLimits(t *testing.T) {
	b := newBuiltin(&fakePlatform{status: model.EngineNotInstalled})
	ctx := context.Background()
	for _, r := range []model.EngineResources{
		{CPUs: 9},         // host has 8
		{MemoryMB: 512},   // under 1 GB
		{MemoryMB: 20000}, // host has 16 GB
		{DiskGB: 5},       // under 10 GB
		{DiskGB: 40 + 21}, // 20 GB free over the 40 GB default
		{CPUs: -1},
	} {
		err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionInstall, Resources: &r})
		if !errors.Is(err, ErrBadRequest) {
			t.Errorf("%+v: want bad request, got %v", r, err)
		}
	}
	shared := newBuiltin(&fakePlatform{status: model.EngineNotInstalled, noSize: true})
	err := shared.Do(ctx, model.EngineActionRequest{Action: model.EngineActionInstall, Resources: &model.EngineResources{CPUs: 2}})
	if !errors.Is(err, ErrBadRequest) {
		t.Errorf("resources on a shared host: want bad request, got %v", err)
	}
	if e := shared.Info(ctx); e.Resources != nil || e.Host == nil {
		t.Errorf("a shared host has no resources but a host: %+v", e)
	}
	do(t, b, model.EngineActionInstall) // no resources: the defaults
}

func TestDoValidation(t *testing.T) {
	b := newBuiltin(&fakePlatform{status: model.EngineNotInstalled})
	ctx := context.Background()
	if err := b.Do(ctx, model.EngineActionRequest{Action: "dance"}); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("unknown action: %v", err)
	}
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStart}); !errors.Is(err, ErrConflict) {
		t.Fatalf("start when not installed: %v", err)
	}
	if err := b.Do(ctx, model.EngineActionRequest{Action: model.EngineActionStop}); err != nil {
		t.Fatalf("stop when not installed is a no-op: %v", err)
	}

	u := newBuiltin(&fakePlatform{status: model.EngineUnsupported})
	if err := u.Do(ctx, model.EngineActionRequest{Action: model.EngineActionInstall}); !errors.Is(err, ErrConflict) {
		t.Fatalf("install when unsupported: %v", err)
	}
	if e := u.Info(ctx); len(e.Actions) != 0 || e.Resources != nil || e.Host != nil {
		t.Fatalf("unsupported info: %+v", e)
	}
}
