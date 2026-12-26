// Package runner manages the dens of this node through a backend per engine.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Config of a runner. See docs/ARCHITECTURE.md.
type Config struct {
	Home           string // $KNOLL_HOME
	NodeID         string // stable; empty reads or creates $KNOLL_HOME/node-id
	NodeName       string // empty uses the host name
	DefaultRuntime string // default isolation: auto, runc, runsc
	// BuiltinOff turns the built-in engine off (--builtin-engine=off): the runner uses only the Docker
	// engines it is given and never probes, installs, starts, upgrades or reloads the built-in one.
	BuiltinOff bool
	Version    string // empty uses buildinfo.Version
	// Jobs is the node job queue. Nil: the runner makes one and closes it on Close.
	Jobs *jobs.Queue
	// PortIdleTimeout closes port connections without traffic (0: the default, negative: never).
	PortIdleTimeout time.Duration
	// Updater updates this node's Knoll. Nil: the node does not update itself.
	Updater Updater
	// Secrets resolves the team secrets of a den start. Nil: dens
	// with secrets do not start.
	Secrets SecretResolver
	// MetricsOff turns the metrics collector off (config metrics: off). The
	// metrics endpoints then answer with empty data.
	MetricsOff bool
	// MetricsHistoryDays keeps the hourly history this long (0: 365 days).
	MetricsHistoryDays int
	// Entrances reaches the relays of the links for den entrances. Nil:
	// entrances to dens of other nodes do not work.
	Entrances EntranceRelay
	// Clones carries clones to other nodes through the relay of a link. Nil:
	// a clone to another node answers 503 "this node has no relay link".
	Clones CloneRelay
	// LinkGate refuses new dens of the links that the server removes. Nil: it refuses none.
	LinkGate *LinkGate
	// EngineBack is called when an engine answers for the first time, again, or in place of another one. It must not
	// wait. Nil: nobody needs it.
	EngineBack func()
}

// Updater is the Knoll updater of the process that runs the runner.
type Updater interface {
	// NodeUpdate is the update state for NodeInfo, or nil without an updater.
	NodeUpdate() *model.UpdateStatus
	// Upgrade starts an update that a remote user asked for (POST /api/v1/upgrade).
	Upgrade(ctx context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error)
}

// Upgrade is POST /api/v1/upgrade: it updates this node's Knoll.
func (r *Runner) Upgrade(ctx context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error) {
	if r.cfg.Updater == nil || r.cfg.Updater.NodeUpdate() == nil {
		return model.UpgradeResponse{}, conflict("This node does not update itself")
	}
	res, err := r.cfg.Updater.Upgrade(ctx, req)
	r.logUpgrade(ctx, req, err)
	return res, err
}

// Runner owns the dens of one node. Every engine that answers is usable
// at the same time; each den stays on the engine it was created on.
type Runner struct {
	cfg     Config
	nodeID  string
	store   *store.Store
	deps    deps
	log     *slog.Logger
	img     *imageManager
	jobs    *jobs.Queue
	ownJobs bool

	ctx         context.Context // cancelled by Close; parent of background work
	cancel      context.CancelFunc
	closeCtx    context.Context // ends at the start of Close, before ctx
	stopClosing context.CancelFunc
	wg          sync.WaitGroup

	enqMu     sync.Mutex // an enqueue with the note of its id. Take it before mu. No cleanup of a job runs under it
	mu        sync.Mutex
	closed    bool                // after Close: no new background work
	locks     map[string]*denLock // per den, see lock and lockQuiet
	creating  map[string]*createOp
	jobIDs    map[string]string     // jobs this runner queued that can end or start again -> engine of an auto image update ("" otherwise)
	portConns portConns             // open connections of forwarded ports
	ents      entrances             // den entrances
	touched   map[string]time.Time  // den -> last LastActiveAt write (see touch)
	inputs    map[string]*inputLock // see lockInput
	started   map[string]time.Time  // container -> last start (see startedBefore)
	gone      map[string]goneDen    // dens deleted when they stopped, for goneKeep (see deleteStopped)
	now       func() time.Time
	vnc       map[string]int // den -> open VNC connections (see openVNC)
	sessions  sessions       // open terminals and VNC connections of each den (see closeSessions)
	metrics   *metrics
	act       *activity.Log

	// Clones (under mu): sources being copied, clone jobs of this process, incoming clones.
	snapshotting      map[string]cloneSnap
	cloneRuns         map[string]*cloneRun
	clonesIn          map[string]*cloneIn
	cloneWhys         map[string]cloneWhy // incoming clones that ended without success
	cloneRecovering   bool
	cloneRecoverAgain bool
	cloneMu           chan struct{} // one journal recovery at a time; also the phase writes of incoming clones (see lockClones)

	engineMu       sync.Mutex             // no call to an engine runs while it is held (look.go)
	conns          map[string]*engineConn // one per engine id, the map never changes
	builtin        builtinCard
	def            string // persisted default engine; "" picks the first that answers
	dockerEndpoint string // persisted custom Docker endpoint
	docker         dockerProbe
	dockerPin      string            // while a gVisor job restarts Docker: the only endpoint that the Docker probe tries
	wanted         wantedEndpoint    // the Docker endpoint that Knoll goes back to when it answers again (wantLocked)
	wantedAt       time.Time         // the last try of wanted
	wantedTry      bool              // a try of wanted runs
	isolation      map[string]string // persisted default isolation per engine (runc, runsc)
	gv             gvisorCache       // gVisor driver of the Docker engine
	gvDrops        int               // counts dropGVisorCache: a read that started before does not go in gv
	gvRead         chan struct{}     // closed at the end of the read of gv that runs now, nil: none

	recMu   sync.Mutex
	recs    map[string]*liveRec      // node recordings that run, by id
	streams map[string]chan struct{} // record/stream calls with a stream id: "<den>/<sid>" -> stop
	// encoderStart overrides the encoder start timeout in tests.
	encoderStart time.Duration
	resumed      chan struct{} // closed when the recordings of the last process go on or ended (resumeRecordings)
}

type createOp struct {
	cancel context.CancelFunc
	done   chan struct{}
}

const engineInfoTTL = 10 * time.Second

// New opens the store and connects to every engine that answers. Without an
// engine New still succeeds: creates then fail until one is set up.
func New(ctx context.Context, cfg Config) (*Runner, error) {
	return newRunner(ctx, cfg, dockerDeps(builtinManager(cfg.Home, cfg.BuiltinOff), engine.NewGVisorEnv(cfg.Home)))
}

func newRunner(ctx context.Context, cfg Config, d deps) (*Runner, error) {
	if cfg.Home == "" {
		return nil, errors.New("runner: Config.Home is empty")
	}
	switch cfg.DefaultRuntime {
	case "", model.RuntimeAuto, model.RuntimeRunc, model.RuntimeRunsc:
	default:
		return nil, fmt.Errorf("runner: unknown default isolation %q (use auto, runc or runsc)", cfg.DefaultRuntime)
	}
	if cfg.Version == "" {
		cfg.Version = buildinfo.Version
	}
	if cfg.NodeName == "" {
		cfg.NodeName, _ = os.Hostname()
	}
	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return nil, fmt.Errorf("runner: create home: %w", err)
	}
	nodeID := cfg.NodeID
	if nodeID == "" {
		id, err := loadNodeID(cfg.Home)
		if err != nil {
			return nil, err
		}
		nodeID = id
	}
	st, err := store.Open(filepath.Join(cfg.Home, "knoll.db"))
	if err != nil {
		return nil, fmt.Errorf("runner: %w", err)
	}
	act, err := openActivity(cfg.Home, true)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("runner: %w", err)
	}
	rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	closing, stopClosing := context.WithCancel(rctx)
	r := &Runner{
		cfg: cfg, nodeID: nodeID, store: st, deps: d, act: act,
		log:    slog.Default().With("component", "runner"),
		ctx:    rctx,
		cancel: cancel, closeCtx: closing, stopClosing: stopClosing,
		locks: map[string]*denLock{}, creating: map[string]*createOp{}, jobIDs: map[string]string{},
		snapshotting: map[string]cloneSnap{}, cloneRuns: map[string]*cloneRun{}, clonesIn: map[string]*cloneIn{}, cloneWhys: map[string]cloneWhy{},
		cloneMu: make(chan struct{}, 1),
		conns:   map[string]*engineConn{},
		jobs:    cfg.Jobs,
		touched: map[string]time.Time{}, started: map[string]time.Time{}, gone: map[string]goneDen{}, now: time.Now,
		recs: map[string]*liveRec{}, streams: map[string]chan struct{}{}, resumed: make(chan struct{}),
		vnc: map[string]int{}, sessions: sessions{}, inputs: map[string]*inputLock{}, metrics: newMetrics(),
	}
	r.initEntrances()
	if r.jobs == nil {
		r.jobs, r.ownJobs = jobs.New(nodeID), true
	}
	for _, id := range engineIDs {
		r.conns[id] = &engineConn{id: id, reconciled: map[string]bool{}, quiet: map[string]bool{}}
	}
	r.img = newImageManager(r)
	if err := r.loadEngineChoice(); err != nil {
		st.Close()
		act.Close()
		cancel()
		if r.ownJobs {
			r.jobs.Close()
		}
		return nil, err
	}
	r.startBuiltinAtBoot(ctx)
	r.watchIdlePorts()
	r.resumeRecordings()
	r.recoverClonesSoon()
	r.removeStaleExports()
	r.watchClonesIn()
	r.registerLogs(ctx)
	r.loadEntrances(ctx)
	r.watchEntrances()
	r.watchDeleteOnStop()
	if !cfg.MetricsOff {
		r.startMetrics()
	}
	if ready := r.readyEngines(ctx); len(ready) == 0 {
		r.log.Warn("no runtime answers yet; creates fail until one is set up", "default", r.def)
	}
	return r, nil
}

// loadNodeID reads $home/node-id, creating it with a random id when missing.
func loadNodeID(home string) (string, error) {
	path := filepath.Join(home, "node-id")
	data, err := os.ReadFile(path)
	if err == nil {
		if id := strings.TrimSpace(string(data)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("runner: read node id: %w", err)
	}
	id := randomHex(8)
	if err := os.WriteFile(path, []byte(id+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("runner: write node id: %w", err)
	}
	return id, nil
}

// NodeID is the stable id of this node.
func (r *Runner) NodeID() string { return r.nodeID }

// Jobs is the job queue of this node.
func (r *Runner) Jobs() *jobs.Queue { return r.jobs }

// Closed reports whether Close was called.
func (r *Runner) Closed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// track registers background work that Close waits for. It fails after Close.
func (r *Runner) track() (done func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, false
	}
	r.wg.Add(1)
	return r.wg.Done, true
}

// trackLook is track for a look at an engine. It works until Close ends r.ctx: the jobs that Close cancels, and the calls
// that still run, need the engine.
func (r *Runner) trackLook() (done func(), ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil {
		return nil, false
	}
	r.wg.Add(1)
	return r.wg.Done, true
}

// enqueue queues a job of this runner; Close cancels it. After Close it refuses the job (503): nothing would cancel it.
// An update that is about to restart Knoll refuses it (409).
//
// A closed queue cancels the job in the call. The cleanup then runs here, after the unlock: Close does not wait for it
// before it ends r.ctx, but it waits for it before it closes the store.
func (r *Runner) enqueue(s jobs.Spec) (model.Job, error) {
	done, ok := r.track()
	if !ok {
		return model.Job{}, ErrClosed
	}
	defer done()
	clean := s.OnCancel
	if clean == nil {
		return r.enqueueNoted(s)
	}
	var mu sync.Mutex // another goroutine can cancel the job during the call
	inCall, canceled := true, false
	s.OnCancel = func() {
		mu.Lock()
		if inCall {
			canceled = true
			mu.Unlock()
			return
		}
		mu.Unlock()
		clean()
	}
	j, err := r.enqueueNoted(s)
	mu.Lock()
	inCall = false
	mu.Unlock()
	if canceled {
		clean()
	}
	return j, err
}

// enqueueNoted queues a job and notes its id for Close.
func (r *Runner) enqueueNoted(s jobs.Spec) (model.Job, error) {
	r.enqMu.Lock()
	defer r.enqMu.Unlock()
	if r.Closed() {
		return model.Job{}, ErrClosed
	}
	j, err := r.jobs.Enqueue(s)
	if err != nil {
		return model.Job{}, err
	}
	canAct := map[string]bool{} // a cancel or a retry: an ended job without a retry goes
	for _, j := range r.jobs.List() {
		canAct[j.ID] = len(j.Actions) > 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.jobIDs, func(id, _ string) bool { return !canAct[id] })
	if _, ok := r.jobIDs[j.ID]; !ok {
		r.jobIDs[j.ID] = ""
	}
	return j, nil
}

// markAuto notes that js are an auto image update of engine.
func (r *Runner) markAuto(js []model.Job, engine string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, j := range js {
		r.jobIDs[j.ID] = engine
	}
}

// CloseSoon tells that Close comes soon. Work in an engine that does not answer then ends after callWait. knoll serve calls
// it before it ends the job queue.
func (r *Runner) CloseSoon() { r.stopClosing() }

// Close stops background work and closes the store and the engine clients.
// Dens keep running. Jobs of the runner are canceled: the queue may
// outlive it.
func (r *Runner) Close() error {
	r.CloseSoon()           // an image update check that waits for an engine ends now
	r.img.autoJobsMu.Lock() // an auto image update queues and records all its jobs, or none
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.img.autoJobsMu.Unlock()
	r.enqMu.Lock() // each job is in the snapshot, or enqueue refuses it
	r.mu.Lock()
	ids := maps.Clone(r.jobIDs)
	r.mu.Unlock()
	r.enqMu.Unlock()
	r.cancelJobs(ids)
	r.mu.Lock() // no look starts after this, see trackLook
	r.cancel()
	r.mu.Unlock()
	r.closeEntrances()
	if r.ownJobs {
		r.jobs.Close()
	}
	r.wg.Wait()
	r.closePortConns("", 0, "", "", ReasonStopped)
	r.engineMu.Lock()
	for _, c := range r.conns {
		c.use(nil)
	}
	r.engineMu.Unlock()
	return errors.Join(r.store.Close(), r.act.Close())
}

// cancelJobs cancels the active jobs in ids. An auto image update that did
// not finish is forgotten, so the next runner queues it again.
func (r *Runner) cancelJobs(ids map[string]string) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	for _, j := range r.jobs.List() {
		auto, ok := ids[j.ID]
		if !ok || (j.State != model.JobQueued && j.State != model.JobRunning) {
			continue
		}
		var ended *jobs.Error // the job ended after the read, for example a load with its download
		if _, err := r.jobs.Cancel(ctx, j.ID); err != nil && !errors.As(err, &ended) {
			r.log.Warn("cancel job at close", "job", j.ID, "err", err)
		}
		if auto != "" {
			if err := r.img.forgetImageUpdate(auto); err != nil {
				r.log.Warn("forget image update", "engine", auto, "err", err)
			}
		}
	}
}

// denLock serializes the work on one den.
type denLock struct {
	sync.Mutex
	changes atomic.Bool // the holder changes the den (lock, tryLock), not lockQuiet
}

func (l *denLock) unlock() {
	l.changes.Store(false)
	l.Unlock()
}

func (r *Runner) denLock(id string) *denLock {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.locks[id]
	if !ok {
		l = &denLock{}
		r.locks[id] = l
	}
	return l
}

// lock serializes lifecycle changes of one den. The den is busy: a sync with the engine leaves its state alone.
func (r *Runner) lock(id string) func() {
	l := r.denLock(id)
	l.Lock()
	l.changes.Store(true)
	return l.unlock
}

// tryLock is lock when the lock of the den is free.
func (r *Runner) tryLock(id string) (func(), bool) {
	l := r.denLock(id)
	if !l.TryLock() {
		return nil, false
	}
	l.changes.Store(true)
	return l.unlock, true
}

// lockQuiet is lock for background work that does not start or stop the den. The den is not busy, so a sync
// saves its true state meanwhile: the holder must not write a state that it read before (see store.SetRunningError).
func (r *Runner) lockQuiet(id string) func() {
	l := r.denLock(id)
	l.Lock()
	return l.unlock
}

// busy reports dens with a lifecycle change in progress, without the creations (busyOf).
func (r *Runner) busy() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]bool{}
	for id := range r.snapshotting {
		out[id] = true
	}
	for id, l := range r.locks {
		if l.changes.Load() {
			out[id] = true
		}
	}
	return out
}

// Info describes this node: its engines, the default one, and whether the
// default engine and its knoll images are ready. OS and Arch are those of the
// host; each ready engine has its own (Docker Desktop and the built-in VM run Linux).
func (r *Runner) Info(ctx context.Context) (model.NodeInfo, error) {
	ni := model.NodeInfo{
		ID: r.nodeID, Name: r.cfg.NodeName, Version: r.cfg.Version, Backend: "docker",
		OS: runtime.GOOS, Arch: runtime.GOARCH, Engines: []model.NodeEngine{}, Images: []model.NodeImage{},
		APIFeatures: model.NodeFeatures(),
	}
	if r.cfg.Updater != nil {
		ni.Update = r.cfg.Updater.NodeUpdate()
	}
	recs, err := r.list(ctx)
	if err != nil {
		return ni, err
	}
	counts := engineCounts(ctx, recs)
	ready := r.readyEngines(ctx)
	ni.DefaultEngine, _ = r.defaultEngine(ctx)
	isoDefs := map[string]string{}
	for _, id := range engineIDs {
		isoDefs[id] = r.isolationDefault(id)
	}
	for _, id := range engineIDs {
		ne := model.NodeEngine{ID: id, Name: engineName(id), Default: id == ni.DefaultEngine,
			Isolations: []string{}, Kinds: []model.DenKind{}, Dens: counts[id]}
		if e, ok := ready[id]; ok {
			info := e.info
			ne.Ready = true
			ne.Engine, ne.OS, ne.Arch = info.Engine, info.OS, info.Arch
			ne.Isolations = usableIsolations(info)
			ne.DefaultIsolation = effectiveIsolation(isoDefs[id], info)
			ne.Hints = hints(info)
			if info.OS == "linux" {
				ne.Kinds = []model.DenKind{model.KindDesktop, model.KindShell}
			}
			c := r.nodeCapacity(info, e.endpoint)
			ne.Capacity = &c
			ne.DefaultResources = &model.DefaultResources{
				Desktop: defaultResources(model.KindDesktop, c),
				Shell:   defaultResources(model.KindShell, c),
			}
		}
		ni.Dens.Total += ne.Dens.Total
		ni.Dens.Running += ne.Dens.Running
		if ne.Default {
			ni.Engines = append([]model.NodeEngine{ne}, ni.Engines...)
		} else {
			ni.Engines = append(ni.Engines, ne)
		}
	}
	if def := ni.Engine(ni.DefaultEngine); def != nil && def.Ready {
		ni.Ready = len(def.Kinds) > 0
		be := ready[def.ID].be
		if ready[def.ID].slow {
			be = nil
		}
		for _, k := range def.Kinds {
			st, usable := r.imageStatus(ctx, def.ID, be, k)
			ni.Images = append(ni.Images, model.NodeImage{Kind: k, Status: st})
			ni.Ready = ni.Ready && usable
		}
	}
	ni.ImageUpdateMode, ni.ImageSource = r.imageUpdateMode(), r.imageSource()
	return ni, nil
}

// usableIsolations lists the isolations dens can ask for on this engine.
func usableIsolations(info backend.EngineInfo) []string {
	out := []string{}
	for _, rt := range []string{model.RuntimeRunc, model.RuntimeRunsc} {
		if info.HasRuntime(rt) {
			out = append(out, rt)
		}
	}
	return out
}

// hints are short notes about an engine. They never ask the user to edit
// engine configuration files.
func hints(info backend.EngineInfo) []string {
	var out []string
	if info.OS != "" && info.OS != "linux" {
		out = append(out, "The engine runs "+info.OS+" containers. Dens need Linux containers: switch the engine to Linux containers.")
	}
	if !info.HasRuntime(model.RuntimeRunsc) {
		out = append(out, "Dens use runc on this runtime. For gVisor isolation, use the Built-in runtime.")
	}
	return out
}

// selectIsolation resolves the isolation (OCI runtime) of a new den.
func selectIsolation(requested, defaultRuntime string, info backend.EngineInfo) (string, error) {
	rt := requested
	if rt == "" {
		rt = defaultRuntime
	}
	switch rt {
	case "", model.RuntimeAuto:
		if info.HasRuntime(model.RuntimeRunsc) {
			return model.RuntimeRunsc, nil
		}
		if info.HasRuntime(model.RuntimeRunc) {
			return model.RuntimeRunc, nil
		}
		return "", badRequest("the runtime offers neither runsc nor runc (it has: %s)", strings.Join(info.Runtimes, ", "))
	case model.RuntimeRunc, model.RuntimeRunsc:
		if !info.HasRuntime(rt) {
			return "", badRequest("isolation %s is not available on this runtime (available: %s)", rt, strings.Join(usableIsolations(info), ", "))
		}
		return rt, nil
	}
	return "", badRequest("unknown isolation %q (use auto, runc or runsc)", rt)
}

// knollKind reports whether image is the knoll image of kind (any version).
func knollKind(image string, kind model.DenKind) bool {
	return strings.HasPrefix(image, images.Repository+string(kind)+":")
}
