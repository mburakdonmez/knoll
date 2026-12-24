package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/update"
)

// EngineManager is the built-in engine (internal/engine.Manager).
type EngineManager interface {
	Info(ctx context.Context) model.Engine
	Do(ctx context.Context, req model.EngineActionRequest) error
	DockerHost(ctx context.Context) (string, error)
}

// deps are the outside pieces of engine handling, replaced in tests.
type deps struct {
	dial       func(host string) (backend.Backend, error)
	dialTLS    func(host, certDir string) (backend.Backend, error)
	candidates func(custom string) []docker.Candidate
	searched   func() string
	builtin    EngineManager // nil: this build has no built-in engine
	// gvisorEnv and detectGVisor add gVisor to the Docker engine (engine.DetectGVisor).
	gvisorEnv    *engine.GVisorEnv
	detectGVisor func(ctx context.Context, env *engine.GVisorEnv, f engine.DockerFacts) engine.GVisorDriver
	// release is the source of the release image tarballs.
	release func(home string) *update.Source
}

func dockerDeps(builtin EngineManager, gvisorEnv *engine.GVisorEnv) deps {
	return deps{
		dial:         func(host string) (backend.Backend, error) { return docker.New(host) },
		dialTLS:      func(host, dir string) (backend.Backend, error) { return docker.NewTLS(host, dir) },
		candidates:   docker.Candidates,
		searched:     docker.SearchedPlaces,
		builtin:      builtin,
		gvisorEnv:    gvisorEnv,
		detectGVisor: engine.DetectGVisor,
		release: func(home string) *update.Source {
			s, _ := update.LoadSettings(home)
			return update.NewSource(s)
		},
	}
}

// tlsProvider is implemented by built-in engines that speak mutual TLS
// (Windows); TLSDir has ca.pem, cert.pem and key.pem, or is "".
type tlsProvider interface{ TLSDir() string }

func (r *Runner) dialBuiltin(host string) (backend.Backend, error) {
	if tp, ok := r.deps.builtin.(tlsProvider); ok {
		if dir := tp.TLSDir(); dir != "" {
			return r.deps.dialTLS(host, dir)
		}
	}
	return r.deps.dial(host)
}

const (
	configDefaultEngine  = "default_engine"
	configLegacyEngine   = "engine" // before many engines: the one active engine
	configDockerEndpoint = "docker_endpoint"

	dockerProbeTTL = 5 * time.Second
	probeTimeout   = 3 * time.Second

	msgNoRuntime = "No runtime on this node. Set one up in Runtimes."
)

// engineIDs are the engine options of every node, in display order.
var engineIDs = []string{model.EngineDocker, model.EngineBuiltin}

func knownEngine(id string) bool { return slices.Contains(engineIDs, id) }

// engineConn is the connection to one engine. Every engine that answers is
// usable at the same time.
type engineConn struct {
	id         string
	be         backend.Backend // the connection in use, nil without one; see use
	host       string          // endpoint of the connection in use, or of the last one
	info       *backend.EngineInfo
	infoAt     time.Time
	err        error           // why the engine is not ready
	identity   string          // of the engine that answered last; "": it has none
	saved      [2]string       // the identity and endpoint in the store (engine_endpoints)
	reconciled map[string]bool // engines already reconciled, by key
}

// use replaces the connection (nil: none) and closes the one before. A call that holds that one ends in its engine.
func (c *engineConn) use(be backend.Backend) {
	old := c.be
	c.be = be
	if old != nil && old != be {
		old.Close()
	}
}

// key names the engine that answered last: its identity, or its endpoint when it has none.
func (c *engineConn) key() string {
	if c.identity != "" {
		return "identity " + c.identity
	}
	return "endpoint " + c.host
}

// dockerProbe is the last result of looking for a Docker engine.
type dockerProbe struct {
	at         time.Time
	found      bool
	host       string
	source     string
	isolations []string
	detail     string
	denied     bool             // a socket exists but the user may not use it
	missed     docker.Candidate // the first selected endpoint that did not answer
}

// wantedEndpoint is a Docker endpoint that Knoll goes back to. host "" is none.
type wantedEndpoint struct {
	host  string
	named bool // docker.Candidate.Named: Knoll goes there also when the engine in use has dens
}

func errNoRuntime() error { return errorf(model.ErrUnavailable, msgNoRuntime) }

func engineName(id string) string {
	switch id {
	case model.EngineDocker:
		return "Docker"
	case model.EngineBuiltin:
		return "Built-in (gVisor)"
	}
	return id
}

// loadEngineChoice reads the default engine and the custom Docker endpoint.
// A config.json of a build with one active engine ("engine") is migrated to
// "default_engine".
func (r *Runner) loadEngineChoice() error {
	var def, legacy, endpoint string
	if _, err := configfile.Get(r.cfg.Home, configDefaultEngine, &def); err != nil {
		return fmt.Errorf("runner: read config.json: %w", err)
	}
	if _, err := configfile.Get(r.cfg.Home, configLegacyEngine, &legacy); err != nil {
		return fmt.Errorf("runner: read config.json: %w", err)
	}
	if _, err := configfile.Get(r.cfg.Home, configDockerEndpoint, &endpoint); err != nil {
		return fmt.Errorf("runner: read config.json: %w", err)
	}
	if legacy != "" {
		if def == "" {
			def = legacy
		}
		err := configfile.Update(r.cfg.Home, func(raw map[string]json.RawMessage) error {
			delete(raw, configLegacyEngine)
			if def != "" && knownEngine(def) {
				b, _ := json.Marshal(def)
				raw[configDefaultEngine] = b
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("runner: migrate config.json key engine: %w", err)
		}
		r.log.Info("config.json: engine is now default_engine", "default_engine", def)
	}
	if def != "" && !knownEngine(def) {
		r.log.Warn("ignoring unknown default engine in config.json", "default_engine", def)
		def = ""
	}
	r.def, r.dockerEndpoint = def, endpoint
	return r.loadIsolations()
}

// probeDockerLocked looks for a Docker engine. It returns a backend when one
// answers (the caller owns it). A failed probe is cached for dockerProbeTTL
// unless force is set. A probe whose ctx ended says nothing, so it is not cached. Callers hold engineMu.
func (r *Runner) probeDockerLocked(ctx context.Context, force bool) (backend.Backend, error) {
	if !force && !r.docker.at.IsZero() && time.Since(r.docker.at) < dockerProbeTTL && !r.docker.found {
		return nil, errors.New(r.docker.detail)
	}
	p := dockerProbe{at: time.Now()}
	var tried []string
	cands := r.deps.candidates(r.dockerEndpoint)
	if r.dockerPin != "" {
		cands = pinCandidates(cands, r.dockerPin)
	}
	miss := func(c docker.Candidate) {
		if c.Selected && p.missed.Host == "" {
			p.missed = c
		}
	}
	for _, c := range cands {
		be, err := r.deps.dial(c.Host)
		if err != nil {
			miss(c)
			tried = append(tried, fmt.Sprintf("%s (%s): %v", c.Host, c.Source, err))
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		info, err := be.Info(pctx)
		cancel()
		if err == nil {
			p.found, p.host, p.source, p.isolations = true, c.Host, c.Source, usableIsolations(info)
			r.docker = p
			return be, nil
		}
		be.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		miss(c)
		if strings.Contains(err.Error(), "permission denied") {
			p.denied = true
		}
		tried = append(tried, fmt.Sprintf("%s (%s): %v", c.Host, c.Source, err))
	}
	if len(tried) == 0 {
		p.detail = "No Docker engine found (" + r.deps.searched() + ")."
	} else {
		p.detail = "Docker did not answer: " + strings.Join(tried, "; ")
	}
	r.docker = p
	return nil, errors.New(p.detail)
}

// wantedRetry is how often Knoll tries the wanted Docker endpoint again. Tests make it shorter.
var wantedRetry = 30 * time.Second

// wantLocked sets the endpoint that Knoll goes back to (mayGoBackLocked) after a probe: the selected endpoint that did
// not answer, else lost, the one that was in use and stopped answering ("": none). Callers hold engineMu.
func (r *Runner) wantLocked(lost string) {
	switch host := r.docker.host; {
	case r.docker.missed.Host != "":
		r.wanted = wantedEndpoint{host: r.docker.missed.Host, named: r.docker.missed.Named}
	case r.wanted.host == host:
		r.wanted = wantedEndpoint{}
	case lost != "" && lost != host:
		r.wanted = wantedEndpoint{host: lost}
	}
}

// mayGoBackLocked reports whether Knoll can go to the wanted endpoint now: a runtime job of Docker is for the engine in
// use, and only an endpoint that the user named for Knoll takes it away from an engine with dens. Callers hold engineMu.
func (r *Runner) mayGoBackLocked(c *engineConn) bool {
	if r.wanted.host == "" || c.be == nil || r.dockerPin != "" {
		return false
	}
	if _, busy := r.runtimeJob(model.EngineDocker); busy {
		return false
	}
	return r.wanted.named || !r.hasDensLocked(c)
}

// hasDensLocked reports whether the engine in use is the home engine of a den, or can be it, or whether a creation
// runs there. Callers hold engineMu.
func (r *Runner) hasDensLocked(c *engineConn) bool {
	creating := r.creatingDens() // before the read, see busyOf
	recs, err := r.store.List(r.ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(recs, func(rec store.Record) bool {
		switch home := homeIdentity(rec); {
		case home != "":
			return home == c.identity
		case rec.Engine != c.id:
			return false
		}
		return creating[rec.ID] || c.identity == "" && !neverCreated(rec)
	})
}

// retryWantedLocked goes back to the wanted Docker endpoint when it answers again. The try runs without engineMu: an
// endpoint that does not answer must not hold up other calls. Callers hold engineMu.
func (r *Runner) retryWantedLocked(c *engineConn) {
	if time.Since(r.wantedAt) < wantedRetry || !r.mayGoBackLocked(c) {
		return
	}
	done, ok := r.track()
	if !ok {
		return
	}
	r.wantedAt = time.Now()
	host := r.wanted.host
	go func() {
		defer done()
		r.tryWanted(c, host)
	}()
}

func (r *Runner) tryWanted(c *engineConn, host string) {
	be, err := r.deps.dial(host)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, probeTimeout)
	info, err := be.Info(ctx)
	cancel()
	if err != nil {
		be.Close()
		return
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if r.wanted.host != host || !r.mayGoBackLocked(c) {
		be.Close() // something changed during the try
		return
	}
	r.log.Info("the Docker endpoint from before answers again", "endpoint", host, "before", c.host)
	r.docker = dockerProbe{at: time.Now(), found: true, host: host, source: "the endpoint from before", isolations: usableIsolations(info)}
	r.gv = gvisorCache{}
	r.wanted = wantedEndpoint{}
	r.attachLocked(c, host, be)
	_, _ = r.infoLocked(r.ctx, c) // reconciles now
}

// pinCandidates keeps only the candidate of host, the Docker engine that a gVisor job restarts:
// another engine that answers during the restart (for example Docker Desktop) is not that engine.
func pinCandidates(cands []docker.Candidate, host string) []docker.Candidate {
	for _, c := range cands {
		if c.Host == host {
			return []docker.Candidate{c}
		}
	}
	return []docker.Candidate{{Host: host, Source: "the engine that restarts"}}
}

// connectLocked attaches the backend of engine c when it answers. Callers hold engineMu.
func (r *Runner) connectLocked(ctx context.Context, c *engineConn) error {
	switch c.id {
	case model.EngineDocker:
		if c.be != nil {
			return nil
		}
		be, err := r.probeDockerLocked(ctx, false)
		if err != nil {
			return err
		}
		r.wantLocked(c.host) // it had a connection before: that endpoint stopped answering
		r.attachLocked(c, r.docker.host, be)
		return nil
	case model.EngineBuiltin:
		if r.deps.builtin == nil {
			return errors.New("this build has no built-in engine")
		}
		host, err := r.deps.builtin.DockerHost(ctx)
		if err != nil {
			return fmt.Errorf("built-in engine: %w", err)
		}
		if c.host == host && c.be != nil {
			return nil
		}
		be, err := r.dialBuiltin(host)
		if err != nil {
			return fmt.Errorf("built-in engine: %w", err)
		}
		r.attachLocked(c, host, be)
		return nil
	}
	return fmt.Errorf("unknown engine %q", c.id)
}

func (r *Runner) attachLocked(c *engineConn, host string, be backend.Backend) {
	if c.host != host || c.be == nil {
		r.log.Info("engine attached", "engine", c.id, "endpoint", host)
		r.engineConnected(c.id)
	}
	c.host, c.info = host, nil
	c.use(be)
}

// detachLocked drops the backend of c, for example after it stopped answering.
func (r *Runner) detachLocked(c *engineConn) {
	c.use(nil)
	c.info = nil
	if c.id == model.EngineDocker {
		r.docker = dockerProbe{}
	}
}

// infoLocked returns the cached info of engine c, refreshed every
// engineInfoTTL. The first answer of each engine reconciles the store with it. When the engine in use stopped
// answering, it connects one more time: only when no engine answers then, the engine is down.
func (r *Runner) infoLocked(ctx context.Context, c *engineConn) (backend.EngineInfo, error) {
	if c.info != nil && c.be != nil && time.Since(c.infoAt) < engineInfoTTL {
		return *c.info, nil
	}
	if c.id == model.EngineDocker {
		r.retryWantedLocked(c)
	}
	var info backend.EngineInfo
	for try := 1; ; try++ {
		err := r.connectLocked(ctx, c)
		if err != nil && ctx.Err() != nil {
			return backend.EngineInfo{}, ctx.Err()
		}
		if err != nil {
			c.info, c.err = nil, err
			return backend.EngineInfo{}, err
		}
		if info, err = stableInfo(ctx, c.be, c.identity); err == nil {
			break
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return backend.EngineInfo{}, ctx.Err() // the caller went away: this says nothing about the engine
		}
		r.log.Warn("engine stopped answering", "engine", c.id, "endpoint", c.host, "err", err)
		r.detachLocked(c)
		c.err = err
		if try > 1 || ctx.Err() != nil {
			return backend.EngineInfo{}, err
		}
	}
	wasDown, before := c.err != nil, c.identity
	c.info, c.infoAt, c.err, c.identity = &info, time.Now(), nil, info.Identity
	r.saveEndpointLocked(ctx, c)
	switched := before != c.identity && len(c.reconciled) > 0
	if switched {
		r.log.Warn("another engine answers for this runtime: the dens of the engine before wait for it", "engine", c.id, "endpoint", c.host)
	}
	if !c.reconciled[c.key()] {
		if err := r.reconcile(ctx, c.id, c.be, info.Identity); err != nil {
			if errors.Is(err, errEngineChanged) {
				c.info = nil
			}
			r.log.Warn("compare the dens with an engine", "engine", c.id, "endpoint", c.host, "err", err)
			return info, &reconcileError{err}
		}
		c.reconciled[c.key()] = true
	} else if wasDown || switched {
		r.engineBack(ctx, c.id, c.identity, c.be)
	}
	if switched { // the dens and the clones that waited for this engine
		r.kickEntrances("")
		r.recoverClonesSoon()
	}
	return info, nil
}

// reconcileError: the engine answers, but Knoll could not compare its dens with it.
type reconcileError struct{ err error }

func (e *reconcileError) Error() string { return "reconcile: " + e.err.Error() }
func (e *reconcileError) Unwrap() error { return e.err }

// saveEndpointLocked keeps the endpoint of the Docker engine in use, so that Engines can tell where it was when
// another one is in use. The user cannot select an endpoint of the built-in engine.
func (r *Runner) saveEndpointLocked(ctx context.Context, c *engineConn) {
	now := [2]string{c.identity, c.host}
	if c.id != model.EngineDocker || c.identity == "" || c.saved == now {
		return
	}
	if err := r.store.SetEngineEndpoint(ctx, c.identity, c.host); err != nil {
		r.log.Warn("save the endpoint of an engine", "engine", c.id, "err", err)
		return
	}
	c.saved = now
}

// defaultEngineLocked is the engine new dens use: the chosen default,
// else the first engine that answers. "" when none.
func (r *Runner) defaultEngineLocked(ctx context.Context) string {
	if r.def != "" {
		return r.def
	}
	for _, id := range engineIDs {
		if _, err := r.infoLocked(ctx, r.conns[id]); err == nil {
			return id
		}
	}
	return ""
}

// defaultEngine is the engine new dens use ("" when none).
func (r *Runner) defaultEngine() string {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.defaultEngineLocked(r.ctx)
}

// engineBackend returns the backend and info of a ready engine; id "" is the
// default engine. It fails with not_found for an unknown id, 503 when the
// node has no engine at all, and 409 engine_not_ready when id does not answer.
// The backend is the connection in use now. A call or a job that holds it stays with that engine, also when Knoll
// goes to another one before its end.
func (r *Runner) engineBackend(ctx context.Context, id string) (string, backend.Backend, backend.EngineInfo, error) {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if id == "" {
		if id = r.defaultEngineLocked(ctx); id == "" {
			return "", nil, backend.EngineInfo{}, errNoRuntime()
		}
	}
	c, ok := r.conns[id]
	if !ok {
		return "", nil, backend.EngineInfo{}, notFound("no runtime %q (use docker or builtin)", id)
	}
	info, err := r.infoLocked(ctx, c)
	if err != nil {
		if errors.Is(err, context.Canceled) && ctx.Err() != nil {
			return id, nil, backend.EngineInfo{}, ctx.Err()
		}
		if re := (*reconcileError)(nil); errors.As(err, &re) {
			return id, nil, backend.EngineInfo{}, &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: id, answers: true,
				Message: fmt.Sprintf("The %s runtime answers, but Knoll could not read its dens. Try again.", engineName(id))}
		}
		return id, nil, backend.EngineInfo{}, engineNotReady(id, "The %s runtime is not running. Start it in Runtimes.", engineName(id))
	}
	return id, c.be, info, nil
}

// engineBackendNow is engineBackend for a delete: it does not use the saved result of a look that found no Docker
// engine, because that engine can answer again.
func (r *Runner) engineBackendNow(ctx context.Context, id string) (backend.Backend, error) {
	r.engineMu.Lock()
	if !r.docker.found {
		r.docker.at = time.Time{}
	}
	r.engineMu.Unlock()
	_, be, _, err := r.engineBackend(ctx, id)
	return be, err
}

// readyEngines returns the info of every engine that answers, by id.
func (r *Runner) readyEngines(ctx context.Context) map[string]backend.EngineInfo {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	out := map[string]backend.EngineInfo{}
	for _, id := range engineIDs {
		if info, err := r.infoLocked(ctx, r.conns[id]); err == nil {
			out[id] = info
		}
	}
	return out
}

// Engines lists the engine options of this node (GET /api/v1/engines).
func (r *Runner) Engines(ctx context.Context) ([]model.Engine, error) {
	recs, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	counts := engineCounts(ctx, recs)
	others, err := r.otherEngines(ctx, recs)
	if err != nil {
		return nil, err
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	for _, id := range engineIDs {
		_, _ = r.infoLocked(ctx, r.conns[id]) // connect when possible, so statuses are current
	}
	es := r.enginesLocked(ctx)
	for i := range es {
		es[i].Dens, es[i].OtherEngines = counts[es[i].ID], others[es[i].ID]
	}
	return es, nil
}

// engineCounts counts the visible dens of recs (from list) per engine. Running
// counts only dens whose engine answers.
func engineCounts(ctx context.Context, recs []store.Record) map[string]model.DenCounts {
	out := map[string]model.DenCounts{}
	for _, rec := range recs {
		if !visible(ctx, rec) {
			continue
		}
		c := out[rec.Engine]
		c.Total++
		if rec.State == model.StateRunning {
			c.Running++
		}
		out[rec.Engine] = c
	}
	return out
}

func (r *Runner) enginesLocked(ctx context.Context) []model.Engine {
	def := r.defaultEngineLocked(ctx)
	dc := r.conns[model.EngineDocker]
	if dc.be == nil {
		if be, err := r.probeDockerLocked(ctx, false); err == nil {
			be.Close()
		}
	}
	d := model.Engine{
		ID:          model.EngineDocker,
		Name:        engineName(model.EngineDocker),
		Description: "Docker Desktop, OrbStack, Colima or Docker Engine.",
		Default:     def == model.EngineDocker,
		Isolations:  []string{},
		// set_default needs a Docker that answers (or a custom endpoint in the request).
		Actions: []string{model.EngineActionRefresh},
	}

	var b model.Engine
	if r.deps.builtin == nil {
		b = model.Engine{
			ID: model.EngineBuiltin, Name: engineName(model.EngineBuiltin),
			Description: "Docker Engine with gVisor, run by Knoll.",
			Status:      model.EngineUnsupported, Detail: "This build of Knoll has no built-in engine.",
		}
	} else {
		b = r.deps.builtin.Info(ctx)
		b.ID = model.EngineBuiltin
		if b.Name == "" {
			b.Name = engineName(model.EngineBuiltin)
		}
	}
	b.Default = def == model.EngineBuiltin
	if b.Isolations == nil {
		b.Isolations = []string{}
	}
	if b.Actions == nil {
		b.Actions = []string{}
	}
	if b.Default {
		b.Actions = slices.DeleteFunc(slices.Clone(b.Actions), func(a string) bool { return a == model.EngineActionSetDefault })
	}
	if j, ok := r.runtimeJob(model.EngineBuiltin); ok {
		b.JobID = j.ID
		if j.Target == model.EngineActionUpdateGVisor && j.State == model.JobRunning && b.Progress == nil {
			b.Progress = j.Progress
		}
	}
	if b.Versions != nil {
		b.AutoUpdate = &model.EngineAutoUpdate{On: r.engineAutoUpdateOn(), Last: r.lastGVisorUpdate()}
		b.Actions = append(slices.Clone(b.Actions), model.EngineActionSetAutoUpdate)
	}
	if bc := r.conns[model.EngineBuiltin]; b.Status == model.EngineRunning && bc.be != nil && bc.info != nil {
		b.DefaultIsolation = effectiveIsolation(r.isolationDefaultLocked(model.EngineBuiltin), *bc.info)
		if len(usableIsolations(*bc.info)) > 1 {
			b.Actions = append(slices.Clone(b.Actions), model.EngineActionSetIsolation)
		}
	}

	if r.docker.found {
		d.Status, d.Endpoint, d.Isolations = model.EngineRunning, r.docker.host, r.docker.isolations
		var info *backend.EngineInfo
		if dc.be != nil && dc.info != nil {
			info = dc.info
			d.Isolations = usableIsolations(*info)
			d.DefaultIsolation = effectiveIsolation(r.isolationDefaultLocked(model.EngineDocker), *info)
		}
		if !d.Default {
			d.Actions = []string{model.EngineActionSetDefault, model.EngineActionRefresh}
		}
		if len(d.Isolations) > 1 {
			d.Actions = append(d.Actions, model.EngineActionSetIsolation)
		}
		var more []string
		d.GVisor, more = r.gvisorLocked(ctx, info)
		d.Actions = append(d.Actions, more...)
	} else {
		d.Status, d.Detail = model.EngineNotFound, r.docker.detail
		d.Help = dockerHelp(runtime.GOOS, r.docker.denied, slices.Contains(b.Actions, model.EngineActionSetDefault))
	}
	if j, ok := r.runtimeJob(model.EngineDocker); ok { // a gVisor job
		d.JobID = j.ID
		if j.State == model.JobRunning {
			d.Progress = j.Progress
		}
		if !r.docker.found {
			d.Status, d.Detail, d.Help = model.EngineStarting, "Docker restarts to apply the gVisor change.", nil
			d.Actions = []string{model.EngineActionCancel}
		}
	}
	// Recommended is a first-choice hint: only while no default is saved, and
	// only on an engine that does not run yet.
	if r.def == "" {
		b.Recommended = !r.docker.found && b.Status != model.EngineUnsupported && b.Status != model.EngineRunning
	}
	return []model.Engine{d, b}
}

// dockerHelp lists the ways to get a Docker engine: install links, commands,
// and "Use Built-in" when the built-in engine can be set up now.
func dockerHelp(goos string, denied, builtin bool) []model.HelpItem {
	link := func(label, url string) model.HelpItem {
		return model.HelpItem{Kind: model.HelpLink, Label: label, URL: url}
	}
	command := func(label, cmd string) model.HelpItem {
		return model.HelpItem{Kind: model.HelpCommand, Label: label, Command: cmd}
	}
	var out []model.HelpItem
	if denied {
		out = append(out, command("Let this user use Docker, then sign in again", "sudo usermod -aG docker $USER"))
	}
	switch goos {
	case "darwin":
		out = append(out,
			link("Docker Desktop", "https://www.docker.com/products/docker-desktop/"),
			link("OrbStack", "https://orbstack.dev/download"),
			link("Colima", "https://github.com/abiosoft/colima#installation"),
			link("Rancher Desktop", "https://rancherdesktop.io/"))
	case "windows":
		out = append(out,
			link("Docker Desktop", "https://www.docker.com/products/docker-desktop/"),
			link("Rancher Desktop", "https://rancherdesktop.io/"))
	default:
		out = append(out,
			link("Docker Engine", "https://docs.docker.com/engine/install/"),
			command("Start Docker", "sudo systemctl enable --now docker"))
	}
	if builtin {
		out = append(out, model.HelpItem{Kind: model.HelpAction, Label: "Use Built-in", Engine: model.EngineBuiltin, Action: model.EngineActionSetDefault})
	}
	return out
}

// EngineAction runs an action on an engine (POST /api/v1/engines/{id}).
func (r *Runner) EngineAction(ctx context.Context, id string, req model.EngineActionRequest) (model.Engine, error) {
	if !knownEngine(id) {
		return model.Engine{}, notFound("no runtime %q (use docker or builtin)", id)
	}
	var err error
	var jobID string // a runtime job queued by this call
	switch {
	case req.Action == model.EngineActionSetIsolation:
		err = r.setIsolation(ctx, id, req.Isolation)
	case id == model.EngineDocker && gvisorAction(req.Action):
		jobID, err = r.enqueueGVisor(ctx, req.Action)
	case id == model.EngineDocker && req.Action == model.EngineActionCancel:
		if !r.cancelRuntimeJobs(ctx, model.EngineDocker) {
			err = conflict("no gVisor job of the Docker runtime runs")
		}
	case id == model.EngineDocker:
		err = r.dockerAction(ctx, req)
	default:
		jobID, err = r.builtinAction(ctx, req)
	}
	if err != nil {
		return model.Engine{}, err
	}
	engines, err := r.Engines(ctx)
	if err != nil {
		return model.Engine{}, err
	}
	for _, e := range engines {
		if e.ID == id {
			if e.JobID == "" {
				e.JobID = jobID // the job may have ended already
			}
			return e, nil
		}
	}
	return model.Engine{}, notFound("no runtime %q", id)
}

func validEndpoint(ep string) bool {
	for _, p := range []string{"unix://", "tcp://", "npipe://"} {
		if strings.HasPrefix(ep, p) && len(ep) > len(p) {
			return true
		}
	}
	return false
}

func (r *Runner) dockerAction(ctx context.Context, req model.EngineActionRequest) error {
	if req.Endpoint != "" && !validEndpoint(req.Endpoint) {
		return badRequest("endpoint must start with unix://, tcp:// or npipe:// (got %q)", req.Endpoint)
	}
	switch req.Action {
	case model.EngineActionRefresh, model.EngineActionSetDefault:
	default:
		return badRequest("the docker runtime supports the actions set_default, refresh, set_isolation, cancel, add_gvisor, update_gvisor and remove_gvisor (got %q)", req.Action)
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	r.gv = gvisorCache{}
	prevEndpoint := r.dockerEndpoint
	if req.Endpoint != "" {
		r.dockerEndpoint = req.Endpoint
	}
	be, err := r.probeDockerLocked(ctx, true)
	if err != nil || (req.Endpoint != "" && r.docker.host != req.Endpoint) {
		r.dockerEndpoint = prevEndpoint
		if be != nil {
			be.Close()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if req.Action == model.EngineActionRefresh && req.Endpoint == "" {
			r.detachLocked(r.conns[model.EngineDocker])
			return nil // the status says not_found with the detail
		}
		if req.Endpoint != "" {
			return conflict("the endpoint %s does not answer. Make sure that Docker runs there", req.Endpoint)
		}
		return conflict("no Docker engine answers. Start Docker, then select Check again")
	}
	if req.Endpoint != "" && req.Endpoint != prevEndpoint {
		if err := configfile.Set(r.cfg.Home, configDockerEndpoint, req.Endpoint); err != nil {
			be.Close()
			return err
		}
	}
	if req.Action == model.EngineActionSetDefault {
		if err := r.setDefaultLocked(model.EngineDocker); err != nil {
			be.Close()
			return err
		}
	}
	c := r.conns[model.EngineDocker]
	if req.Endpoint != "" {
		r.wanted = wantedEndpoint{} // the user selected an endpoint
	} else {
		lost := ""
		if c.host != r.docker.host && !answers(ctx, c.be) {
			lost = c.host
		}
		r.wantLocked(lost)
	}
	r.attachLocked(c, r.docker.host, be)
	return nil
}

// answers reports whether the engine behind be answers. nil does not.
func answers(ctx context.Context, be backend.Backend) bool {
	if be == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, err := be.Info(ctx)
	return err == nil
}

// setDefaultLocked persists the default engine. Dens of other engines are
// not touched.
func (r *Runner) setDefaultLocked(id string) error {
	if r.def == id {
		return nil
	}
	if err := configfile.Set(r.cfg.Home, configDefaultEngine, id); err != nil {
		return fmt.Errorf("save the default runtime: %w", err)
	}
	r.def = id
	r.log.Info("default engine", "engine", id)
	return nil
}

func (r *Runner) builtinAction(ctx context.Context, req model.EngineActionRequest) (string, error) {
	if r.deps.builtin == nil {
		return "", conflict("this build of Knoll has no built-in engine")
	}
	if req.Endpoint != "" {
		return "", badRequest("endpoint applies to the docker runtime only")
	}
	m := r.deps.builtin
	c := r.conns[model.EngineBuiltin]
	switch req.Action {
	case model.EngineActionRefresh:
		r.engineMu.Lock()
		c.info = nil
		r.engineMu.Unlock()
		return "", engineErr(m.Do(ctx, req))
	case model.EngineActionSetDefault:
		info := m.Info(ctx)
		if info.Status == model.EngineUnsupported {
			return "", conflict("the built-in engine cannot run here: %s", info.Detail)
		}
		if info.Status != model.EngineRunning {
			j, err := r.enqueueRuntime(model.EngineBuiltin, req.Action, req.Resources, nil)
			return j.ID, err
		}
		if err := m.Do(ctx, model.EngineActionRequest{Action: model.EngineActionSetDefault, Resources: req.Resources}); err != nil {
			return "", engineErr(err)
		}
		r.engineMu.Lock()
		defer r.engineMu.Unlock()
		return "", r.setDefaultLocked(model.EngineBuiltin)
	case model.EngineActionInstall, model.EngineActionStart:
		if j, ok := r.jobs.Find(model.JobRuntime, model.EngineBuiltin, req.Action); ok {
			return j.ID, nil
		}
		if info := m.Info(ctx); !slices.Contains(info.Actions, req.Action) {
			return "", conflict("The Built-in runtime cannot %s now (%s)", req.Action, info.Status)
		}
		j, err := r.enqueueRuntime(model.EngineBuiltin, req.Action, req.Resources, nil)
		return j.ID, err
	case model.EngineActionCancel:
		if r.cancelRuntimeJobs(ctx, model.EngineBuiltin) {
			return "", nil
		}
		return "", engineErr(m.Do(ctx, req))
	case model.EngineActionStop, model.EngineActionRemove:
		r.cancelRuntimeJobs(ctx, model.EngineBuiltin)
		r.engineMu.Lock()
		r.detachLocked(c)
		r.engineMu.Unlock()
		return "", engineErr(m.Do(ctx, req))
	case model.EngineActionUpdateGVisor:
		return r.enqueueBuiltinGVisor(ctx, false)
	case model.EngineActionSetAutoUpdate:
		return "", r.setEngineAutoUpdate(req.AutoUpdate)
	}
	return "", badRequest("unknown runtime action %q", req.Action)
}

// cancelRuntimeJobs cancels the queued and running runtime jobs of engine id.
// It reports whether there were any.
func (r *Runner) cancelRuntimeJobs(ctx context.Context, id string) bool {
	found := false
	for j, ok := r.runtimeJob(id); ok; j, ok = r.runtimeJob(id) {
		found = true
		if _, err := r.jobs.Cancel(ctx, j.ID); err != nil {
			r.log.Warn("cancel runtime job", "job", j.ID, "err", err)
			break
		}
	}
	return found
}

// denBackend returns the backend of the engine that has the container of a den. It
// answers a conflict that names the engine when it does not answer, and 409
// engine_other when the container is in another engine. Every call that uses a den takes its backend here.
func (r *Runner) denBackend(ctx context.Context, rec store.Record) (backend.Backend, error) {
	_, be, info, err := r.engineBackend(ctx, rec.Engine)
	if err != nil {
		if Code(err) == model.ErrNotFound || Code(err) == model.ErrUnavailable {
			return nil, conflict("den %s runs on the unknown runtime %q", rec.Name, rec.Engine)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if e := (*Error)(nil); errors.As(err, &e) && e.answers {
			return nil, err
		}
		return nil, engineNotReady(rec.Engine, "den %s runs on the %s runtime, which is not running. Start it in Runtimes.", rec.Name, engineName(rec.Engine))
	}
	if rec.State == model.StateCreating && r.isCreating(rec.ID) {
		return be, nil // the caller sees the state creating
	}
	return be, r.checkHome(ctx, be, info.Identity, rec)
}
