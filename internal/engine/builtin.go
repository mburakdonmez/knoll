package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// probeResult is the state of the engine on this machine.
type probeResult struct {
	Status   model.EngineStatus // unsupported, not_installed, stopped, running or error
	Detail   string
	Help     []model.HelpItem
	Endpoint string // Docker endpoint, when running
	Ping     error  // why the endpoint gave no answer to the ping, when installed
}

// noAnswer reports whether the ping failed and does not prove that the engine is stopped.
func (r probeResult) noAnswer() bool { return r.Ping != nil && backend.Proof(r.Ping) == nil }

// platform is the OS-specific part of the builtin engine. probe is quick;
// the other methods do long work and honor ctx.
type platform interface {
	// requirements are checked on this machine for an engine of size res.
	requirements(res model.EngineResources) []model.Requirement
	host() model.Capacity
	probe(ctx context.Context) probeResult
	// installPlan and startPlan list the steps that install and start report.
	installPlan(thenStart bool) []stepSpec
	startPlan(res model.EngineResources) []stepSpec
	// install sets the engine up. thenStart tells that start follows, so the
	// engine may stay up instead of being stopped at the end.
	install(ctx context.Context, res model.EngineResources, thenStart bool, t *tracker) error
	start(ctx context.Context, res model.EngineResources, t *tracker) error
	stop(ctx context.Context) error
	remove(ctx context.Context) error
	// cleanup runs after the user canceled op (install or start). It keeps
	// the downloads, so that the next install continues.
	cleanup(ctx context.Context, op string) error
	// readConfig returns daemon.json of the engine and its modification time.
	readConfig(ctx context.Context) ([]byte, time.Time, error)
	writeConfig(ctx context.Context, data []byte) error
	// reload makes the running dockerd read daemon.json again (SIGHUP).
	reload(ctx context.Context) error
	// restart restarts dockerd and waits until it answers.
	restart(ctx context.Context) error
	// resources is the configured VM size, or nil when the engine shares the host.
	resources() *model.EngineResources
}

// helpError is a failure the user can fix with the given help.
type helpError struct {
	msg  string
	help []model.HelpItem
}

func (e *helpError) Error() string { return e.msg }

const probeTTL = 2 * time.Second

// builtin is the platform-independent state machine.
type builtin struct {
	p platform

	mu       sync.Mutex
	op       string // running action, "" when idle
	track    *tracker
	cancel   context.CancelFunc
	canceled bool // the user canceled the running action
	done     chan struct{}

	lastErr      error
	lastHelp     []model.HelpItem
	lastProgress *model.Progress    // steps of the failed action
	errAtProbe   model.EngineStatus // probe status when lastErr happened

	probed   probeResult
	probedAt time.Time

	upgrading  bool
	checked    bool      // the configuration of the running engine was checked by this process
	argsSince  time.Time // engine time since when runsc runs with runscArgs; zero: unknown
	gvisorBusy bool      // UpdateGVisor runs
}

func newBuiltin(p platform) *builtin { return &builtin{p: p} }

// TLSDir implements TLSProvider for platforms with a TLS endpoint.
func (b *builtin) TLSDir() string {
	if t, ok := b.p.(interface{ tlsDir() string }); ok {
		return t.tlsDir()
	}
	return ""
}

// probeLocked returns a cached probe, refreshed after probeTTL.
func (b *builtin) probeLocked(ctx context.Context) probeResult {
	updates := b.upgrading || b.gvisorBusy // they can restart the engine: an old probe is wrong soon
	if !updates && !b.probedAt.IsZero() && time.Since(b.probedAt) < probeTTL {
		return b.probed
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	pr := b.p.probe(pctx)
	if err := ctx.Err(); err != nil { // the caller went away: this says nothing, and nobody else must get it
		return probeResult{Status: model.EngineError, Ping: err}
	}
	b.probed, b.probedAt = pr, time.Now()
	if b.lastErr != nil && b.probed.Status != b.errAtProbe {
		// The machine changed since the failure, so the error is stale.
		b.clearErrLocked()
	}
	return b.probed
}

func (b *builtin) invalidateLocked() { b.probedAt = time.Time{} }

func (b *builtin) clearErrLocked() { b.lastErr, b.lastHelp, b.lastProgress = nil, nil, nil }

// opStatus is the status shown while an action runs.
func opStatus(op string) model.EngineStatus {
	switch op {
	case model.EngineActionInstall:
		return model.EngineInstalling
	case model.EngineActionStart:
		return model.EngineStarting
	default: // stop, remove, cancel
		return model.EngineStopping
	}
}

func installed(s model.EngineStatus) bool {
	return s == model.EngineStopped || s == model.EngineRunning
}

// actionsFor lists the actions allowed in a status. inst tells whether the
// engine is installed, for the error status.
func actionsFor(s model.EngineStatus, inst bool) []string {
	switch s {
	case model.EngineNotInstalled:
		return []string{model.EngineActionSetDefault, model.EngineActionInstall}
	case model.EngineStopped:
		return []string{model.EngineActionSetDefault, model.EngineActionStart, model.EngineActionRemove}
	case model.EngineRunning:
		return []string{model.EngineActionSetDefault, model.EngineActionStop, model.EngineActionRemove}
	case model.EngineInstalling, model.EngineStarting:
		return []string{model.EngineActionCancel, model.EngineActionRemove}
	case model.EngineError:
		if inst {
			return []string{model.EngineActionSetDefault, model.EngineActionStart, model.EngineActionRemove, model.EngineActionRefresh}
		}
		return []string{model.EngineActionSetDefault, model.EngineActionInstall, model.EngineActionRemove, model.EngineActionRefresh}
	}
	return []string{}
}

// size is the VM size the engine runs with or would use, nil when the
// engine shares the host.
func (b *builtin) size() *model.EngineResources {
	r := b.p.resources()
	if r == nil {
		return nil
	}
	m := mergeResources(defaultResources(), r)
	return &m
}

func (b *builtin) Info(ctx context.Context) model.Engine {
	b.mu.Lock()
	defer b.mu.Unlock()
	res := b.size()
	reqRes := defaultResources()
	if res != nil {
		reqRes = *res
	}
	host := b.p.host()
	e := model.Engine{
		ID:           model.EngineBuiltin,
		Name:         engineName,
		Description:  engineDescription,
		Isolations:   []string{},
		Requirements: b.p.requirements(reqRes),
		Resources:    res,
		Host:         &host,
	}
	if b.op != "" {
		e.Status = opStatus(b.op)
		e.Progress = b.track.snapshot()
		e.Actions = actionsFor(e.Status, false)
		if b.op != model.EngineActionInstall && b.op != model.EngineActionStart {
			e.Actions = []string{}
		}
		return e
	}
	pr := b.probeLocked(ctx)
	e.Status, e.Detail, e.Help = pr.Status, pr.Detail, pr.Help
	inst := installed(pr.Status)
	if b.lastErr != nil {
		e.Status, e.Detail, e.Help, e.Progress = model.EngineError, b.lastErr.Error(), b.lastHelp, b.lastProgress
	}
	if e.Status == model.EngineRunning {
		e.Isolations = append([]string(nil), engineRuntimes...)
		e.Endpoint = pr.Endpoint
	}
	if e.Status == model.EngineUnsupported {
		e.Resources, e.Host = nil, nil
	}
	e.Actions = actionsFor(e.Status, inst)
	if e.Status == model.EngineError && pr.Status == model.EngineRunning {
		e.Actions = []string{model.EngineActionSetDefault, model.EngineActionStop, model.EngineActionRemove, model.EngineActionRefresh}
	}
	if pr.noAnswer() { // a start does nothing for an engine that hangs
		e.Actions = []string{model.EngineActionStop, model.EngineActionRemove, model.EngineActionRefresh}
	}
	if inst {
		e.Versions = b.versions()
	}
	switch {
	case b.gvisorBusy:
		e.Actions = slices.DeleteFunc(e.Actions, func(a string) bool {
			return a == model.EngineActionStop || a == model.EngineActionRemove
		})
	case e.Status == model.EngineRunning && gvisorOutdated(e.Versions):
		e.Actions = append(e.Actions, model.EngineActionUpdateGVisor)
	}
	b.checkLocked(pr)
	return e
}

func (b *builtin) DockerHost(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.op != "" {
		return "", fmt.Errorf("%w (%s)", ErrBusy, opStatus(b.op))
	}
	pr := b.probeLocked(ctx)
	if pr.noAnswer() {
		return "", ErrNoAnswer
	}
	if pr.Status != model.EngineRunning || pr.Endpoint == "" {
		if b.upgrading || b.gvisorBusy {
			return "", fmt.Errorf("%w (updating)", ErrBusy)
		}
		return "", backend.WithProof(fmt.Errorf("%w (%s)", ErrNotRunning, pr.Status), backend.Proof(pr.Ping))
	}
	b.checkLocked(pr)
	return pr.Endpoint, nil
}

// checkResources validates a requested VM size against this machine.
func (b *builtin) checkResources(want *model.EngineResources) error {
	if want == nil || *want == (model.EngineResources{}) {
		return nil
	}
	cur := b.size()
	if cur == nil {
		return fmt.Errorf("%w: CPUs, memory and disk can be set on macOS only (here the runtime uses the whole machine)", ErrBadRequest)
	}
	h := b.p.host()
	if want.CPUs < 0 || (want.CPUs > 0 && h.CPUs > 0 && want.CPUs > h.CPUs) {
		return fmt.Errorf("%w: CPUs must be 1 to %d", ErrBadRequest, h.CPUs)
	}
	if want.MemoryMB < 0 || (want.MemoryMB > 0 && want.MemoryMB < 1024) || (h.MemoryMB > 0 && want.MemoryMB > h.MemoryMB) {
		return fmt.Errorf("%w: memory must be 1 to %d GB", ErrBadRequest, h.MemoryMB/1024)
	}
	if want.DiskGB < 0 || (want.DiskGB > 0 && want.DiskGB < 10) {
		return fmt.Errorf("%w: the disk must be 10 GB or more", ErrBadRequest)
	}
	if want.DiskGB > cur.DiskGB && h.DiskFreeMB > 0 && (want.DiskGB-cur.DiskGB)*1024 > h.DiskFreeMB {
		return fmt.Errorf("%w: a %d GB disk does not fit: %d GB is free", ErrBadRequest, want.DiskGB, h.DiskFreeMB/1024)
	}
	return nil
}

func (b *builtin) Do(ctx context.Context, req model.EngineActionRequest) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch req.Action {
	case model.EngineActionSetDefault, model.EngineActionInstall, model.EngineActionStart,
		model.EngineActionStop, model.EngineActionRemove, model.EngineActionRefresh, model.EngineActionCancel:
	default:
		return fmt.Errorf("%w: unknown action %q", ErrBadRequest, req.Action)
	}
	switch req.Action {
	case model.EngineActionRefresh:
		if b.op == "" {
			b.clearErrLocked()
			b.invalidateLocked()
			if b.probeLocked(ctx).Status == model.EngineRunning {
				b.upgradeLocked()
			}
		}
		b.invalidateLocked()
		return nil
	case model.EngineActionCancel:
		switch b.op {
		case "", model.EngineActionCancel:
			return nil
		case model.EngineActionInstall, model.EngineActionStart:
			b.canceled = true
			b.cancel()
			return nil
		}
		return fmt.Errorf("%w: cannot cancel while the engine is %s", ErrConflict, opStatus(b.op))
	}
	if b.op != "" {
		cancelable := b.op == model.EngineActionInstall || b.op == model.EngineActionStart
		if req.Action != model.EngineActionRemove || !cancelable {
			return fmt.Errorf("%w: the engine is busy (%s)", ErrConflict, opStatus(b.op))
		}
		// Remove during install or start: cancel it, then remove.
		b.cancel()
		done := b.done
		b.mu.Unlock()
		<-done
		b.mu.Lock()
		if b.op != "" {
			return fmt.Errorf("%w: the engine is busy (%s)", ErrConflict, opStatus(b.op))
		}
	}
	b.invalidateLocked()
	pr := b.probeLocked(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if pr.Status == model.EngineUnsupported {
		return fmt.Errorf("%w: %s", ErrConflict, pr.Detail)
	}
	if req.Action != model.EngineActionStop && req.Action != model.EngineActionRemove {
		if err := b.checkResources(req.Resources); err != nil {
			return err
		}
	}
	resources := mergeResources(defaultResources(), b.p.resources())
	resources = mergeResources(resources, req.Resources)

	var steps []string
	switch req.Action {
	case model.EngineActionInstall:
		if installed(pr.Status) {
			return nil
		}
		steps = []string{model.EngineActionInstall}
	case model.EngineActionStart:
		switch pr.Status {
		case model.EngineRunning:
			b.upgradeLocked()
			return nil
		case model.EngineNotInstalled:
			return fmt.Errorf("%w: the built-in engine is not installed", ErrConflict)
		}
		steps = []string{model.EngineActionStart}
	case model.EngineActionSetDefault:
		switch pr.Status {
		case model.EngineRunning:
			b.upgradeLocked()
			return nil
		case model.EngineStopped:
			steps = []string{model.EngineActionStart}
		default: // not installed, or error: install repairs, then start
			steps = []string{model.EngineActionInstall, model.EngineActionStart}
		}
	case model.EngineActionStop:
		if pr.Status == model.EngineStopped && !pr.noAnswer() || pr.Status == model.EngineNotInstalled {
			return nil
		}
		steps = []string{model.EngineActionStop}
	case model.EngineActionRemove:
		steps = []string{model.EngineActionRemove}
	}
	if b.upgrading {
		return fmt.Errorf("%w: the engine is updating its configuration. Try again in a minute", ErrConflict)
	}
	if b.gvisorBusy {
		return fmt.Errorf("%w: the engine is updating gVisor. Try again in a minute", ErrConflict)
	}
	b.clearErrLocked()
	b.canceled = false
	b.track = newTracker(b.plan(steps, resources))
	opCtx, cancel := context.WithCancel(context.Background())
	b.cancel, b.done = cancel, make(chan struct{})
	b.op = steps[0]
	go b.run(opCtx, steps, resources, b.track, b.done)
	return nil
}

// plan lists the steps of all actions in ops.
func (b *builtin) plan(ops []string, res model.EngineResources) []stepSpec {
	var specs []stepSpec
	for i, op := range ops {
		switch op {
		case model.EngineActionInstall:
			specs = append(specs, b.p.installPlan(i+1 < len(ops))...)
		case model.EngineActionStart:
			specs = append(specs, b.p.startPlan(res)...)
		case model.EngineActionStop:
			specs = append(specs, stepSpec{id: "stop", label: "Stop", secs: 10})
		case model.EngineActionRemove:
			specs = append(specs, stepSpec{id: "remove", label: "Remove", secs: 10})
		}
	}
	return specs
}

func (b *builtin) run(ctx context.Context, ops []string, res model.EngineResources, t *tracker, done chan struct{}) {
	defer close(done)
	var err error
	last := ""
	for i, op := range ops {
		last = op
		if i > 0 {
			b.mu.Lock()
			b.op = op
			b.mu.Unlock()
		}
		switch op {
		case model.EngineActionInstall:
			err = b.p.install(ctx, res, i+1 < len(ops), t)
		case model.EngineActionStart:
			err = b.p.start(ctx, res, t)
		case model.EngineActionStop:
			t.begin("stop")
			err = b.p.stop(ctx)
		case model.EngineActionRemove:
			t.begin("remove")
			err = b.p.remove(ctx)
		}
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			break
		}
	}
	b.mu.Lock()
	canceled := b.canceled && errors.Is(err, context.Canceled)
	if canceled {
		b.op = model.EngineActionCancel
		b.track = newTracker([]stepSpec{{id: "cleanup", label: "Clean up", secs: 10}})
		b.track.begin("cleanup")
		b.mu.Unlock()
		cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err = b.p.cleanup(cctx, last)
		cancel()
		b.mu.Lock()
	} else if err != nil {
		t.failActive()
	}
	defer b.mu.Unlock()
	b.op, b.track, b.cancel, b.canceled = "", nil, nil, false
	b.invalidateLocked()
	if err != nil && !errors.Is(err, context.Canceled) {
		b.errAtProbe = b.probeLocked(context.Background()).Status
		b.lastErr = err
		if !canceled {
			b.lastProgress = t.snapshot()
		}
		var he *helpError
		if errors.As(err, &he) {
			b.lastHelp = he.help
		}
		return
	}
	if err == nil && b.probeLocked(context.Background()).Status == model.EngineRunning {
		b.upgradeLocked()
	}
}

// checkLocked updates the configuration of an engine that already ran when
// this process started, once.
func (b *builtin) checkLocked(pr probeResult) {
	if !b.checked && pr.Status == model.EngineRunning {
		b.upgradeLocked()
	}
}

// upgradeLocked updates the configuration of the running engine in the
// background, once at a time.
func (b *builtin) upgradeLocked() {
	if b.upgrading || b.op != "" || b.gvisorBusy {
		return
	}
	b.upgrading, b.checked = true, true
	host, tlsDir := b.probed.Endpoint, b.TLSDir()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		since, err := upgradeRunsc(ctx, b.p, host, tlsDir)
		if err != nil {
			slog.Warn("built-in engine: configuration update failed", "err", err)
		}
		b.mu.Lock()
		if err == nil {
			b.argsSince = since
		}
		b.upgrading = false
		b.invalidateLocked()
		b.mu.Unlock()
	}()
}

// RunscArgsSince is the engine time since when dockerd starts runsc with
// the current arguments. A runsc container started before it needs a
// restart. Zero: not known.
func (b *builtin) RunscArgsSince() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.argsSince
}

// wait blocks until the running action and a running upgrade end (tests).
func (b *builtin) wait() {
	for {
		b.mu.Lock()
		done, op, up := b.done, b.op, b.upgrading
		b.mu.Unlock()
		switch {
		case op != "" && done != nil:
			<-done
		case up:
			time.Sleep(time.Millisecond)
		default:
			return
		}
	}
}
