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
		dial:         func(host string) (backend.Backend, error) { return dialed(docker.New(host)) },
		dialTLS:      func(host, dir string) (backend.Backend, error) { return dialed(docker.NewTLS(host, dir)) },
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

// dialed is a dial result without the trap of a nil *docker.Backend in an interface that is not nil.
func dialed(b *docker.Backend, err error) (backend.Backend, error) {
	if err != nil {
		return nil, err
	}
	return b, nil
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
	conn       int             // counts the connections: tells whether be is still the one of a call
	look       *engineLook     // the look that runs now, nil: none
	info       *backend.EngineInfo
	infoAt     time.Time
	answeredAt time.Time       // the last answer to a look
	late       bool            // a look gave no answer in time since the last answer: what waits starts again at the next one
	quiet      map[string]bool // endpoints without a good answer since a late one (awayLocked)
	isNew      bool            // no good look since the connection (engineConnected)
	cleaned    bool            // the encoders of the last process are gone (removeEncoders)
	listLate   bool            // the engine did not answer a container list in time: the next look asks for it too
	slowList   bool            // the last list needed longer than callWait: the looks sync the dens (lookLists)
	listAt     time.Time       // the end of the last list of a look
	forgot     int             // counts the dens that a user removed from Knoll only (forgetRecord)
	err        error           // why the engine is not ready; nil for a time limit
	identity   string          // of the engine that answered last; "": it has none
	saved      [2]string       // the identity and endpoint in the store (engine_endpoints)
	reconciled map[string]bool // engines already reconciled, by key
}

// use replaces the connection (nil: none) and closes the one before. A call that holds that one ends in its engine.
func (c *engineConn) use(be backend.Backend) {
	old := c.be
	c.be = be
	c.conn++
	if old != nil && old != be {
		old.Close()
	}
}

// engineKey names an engine in engineConn.reconciled: its identity, or its endpoint when it has none.
func engineKey(identity, host string) string {
	if identity != "" {
		return "identity " + identity
	}
	return "endpoint " + host
}

// dockerProbe is the last result of looking for a Docker engine.
type dockerProbe struct {
	at         time.Time
	found      bool
	host       string
	source     string
	named      bool // host is an endpoint that the user named for Knoll
	isolations []string
	detail     string           // why none answers; with found: the first endpoint that Knoll cannot use, for example a bad DOCKER_HOST
	denied     bool             // a socket exists but the user may not use it
	missed     docker.Candidate // the first selected endpoint that did not answer
	silent     string           // the first endpoint that gave no answer and is not proven to be away
	unusable   string           // why Knoll cannot use the endpoint silent at all, "": it can ask it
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

// wantedRetry is how often Knoll tries the wanted Docker endpoint again. Tests make it shorter.
var wantedRetry = 30 * time.Second

// wantLocked sets the endpoint that Knoll goes back to (mayGoBackLocked) after a probe: the selected endpoint that did
// not answer, else lost, the one that was in use and stopped answering ("": none), else one that is silent. Callers
// hold engineMu.
func (r *Runner) wantLocked(lost string) {
	switch host := r.docker.host; {
	case r.docker.missed.Host != "":
		r.wanted = wantedEndpoint{host: r.docker.missed.Host, named: r.docker.missed.Named}
	case r.wanted.host == host:
		r.wanted = wantedEndpoint{}
	case lost != "" && lost != host:
		r.wanted = wantedEndpoint{host: lost}
	case r.docker.silent != "":
		r.wanted = wantedEndpoint{host: r.docker.silent}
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
// runs there. Until the first look at a connection ends (no info), it can be the home of each den. Callers hold engineMu.
func (r *Runner) hasDensLocked(c *engineConn) bool {
	creating := r.creatingDens() // before the read, see busyOf
	recs, err := r.store.List(r.ctx)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(recs, func(rec store.Record) bool {
		switch home := homeIdentity(rec); {
		case home != "" && c.info != nil:
			return home == c.identity
		case rec.Engine != c.id:
			return false
		}
		return creating[rec.ID] || (c.identity == "" || c.info == nil) && !neverCreated(rec)
	})
}

// retryWantedLocked goes back to the wanted Docker endpoint when it answers again. The try runs without engineMu: an
// endpoint that does not answer must not hold up other calls. Callers hold engineMu.
func (r *Runner) retryWantedLocked(c *engineConn) {
	if r.wantedTry || time.Since(r.wantedAt) < wantedRetry || !r.mayGoBackLocked(c) {
		return
	}
	done, ok := r.track()
	if !ok {
		return
	}
	r.wantedAt, r.wantedTry = time.Now(), true
	host := r.wanted.host
	go func() {
		defer done()
		if r.tryWanted(c, host) {
			_, _ = r.engine(r.ctx, c.id) // compares the dens now
		}
	}()
}

// tryWanted asks the wanted endpoint, and again while it is silent. It reports whether Knoll went back.
func (r *Runner) tryWanted(c *engineConn, host string) bool {
	be, err := r.deps.dial(host)
	var info backend.EngineInfo
	for pass := 1; err == nil; pass++ {
		limit := laterTry(pass)
		if pass == 1 {
			limit = probeTimeout
		}
		start := time.Now()
		if info, err = ask(r.ctx, limit, be.Info); err == nil {
			break
		}
		r.engineMu.Lock()
		c.awayLocked(host, err, start) // a late answer counts here too
		r.engineMu.Unlock()
		if !isSilent(err) {
			break
		}
		select {
		case <-r.ctx.Done():
		case <-time.After(tryPause):
		}
		r.engineMu.Lock()
		if r.ctx.Err() == nil && r.wanted.host == host {
			err = nil // ask again
		}
		r.engineMu.Unlock()
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	r.wantedTry = false
	if err != nil || r.wanted.host != host || !r.mayGoBackLocked(c) {
		if be != nil {
			be.Close()
		}
		return false
	}
	r.log.Info("the Docker endpoint from before answers again", "endpoint", host, "before", c.host)
	r.docker = dockerProbe{at: time.Now(), found: true, host: host, source: "the endpoint from before", isolations: usableIsolations(info)}
	r.gv = gvisorCache{}
	r.wanted = wantedEndpoint{}
	delete(c.quiet, host)
	r.attachLocked(c, host, be)
	return true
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

// attachLocked makes be the connection of c. A look of the connection before ends. Callers hold engineMu.
func (r *Runner) attachLocked(c *engineConn, host string, be backend.Backend) {
	c.dropLookLocked()
	r.connectedLocked(c, host, be)
}

func (r *Runner) connectedLocked(c *engineConn, host string, be backend.Backend) {
	if c.host != host || c.be == nil {
		r.log.Info("engine attached", "engine", c.id, "endpoint", host)
		c.isNew = true
	}
	c.host, c.info, c.listLate, c.answeredAt = host, nil, false, time.Time{}
	c.slowList = false
	if c.id == model.EngineDocker {
		c.answeredAt = time.Now() // it answered the probe
	}
	c.use(be)
}

// detachLocked drops the connection of c and its look, for example before the engine stops. Callers hold engineMu.
func (r *Runner) detachLocked(c *engineConn) {
	c.dropLookLocked()
	r.disconnectLocked(c)
}

func (r *Runner) disconnectLocked(c *engineConn) {
	c.use(nil)
	c.info, c.listLate = nil, false
	if c.id == model.EngineDocker {
		r.docker = dockerProbe{}
	}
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

// defaultEngine is the engine new dens use: the chosen default, else the first engine that answers. "" when none:
// the error then tells that an engine is silent, or that ctx ended.
func (r *Runner) defaultEngine(ctx context.Context) (string, error) {
	r.engineMu.Lock()
	def := r.def
	r.engineMu.Unlock()
	if def != "" {
		return def, nil
	}
	r.askAll(engineIDs...)
	var silent error
	for _, id := range engineIDs {
		_, err := r.engine(ctx, id)
		if err == nil {
			return id, nil
		}
		if isSilent(err) && silent == nil {
			silent = engineSilent(id)
		}
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", silent
}

// readyEngine is engine for a call of a user; id "" is the default engine. It fails with not_found for an unknown id,
// 503 without any engine, and 409 engine_not_ready when id does not run or does not answer. A call or a job that
// holds the connection stays with that engine, also when Knoll goes to another one before its end.
func (r *Runner) readyEngine(ctx context.Context, id string) (liveEngine, error) {
	if id == "" {
		var err error
		if id, err = r.defaultEngine(ctx); err != nil {
			return liveEngine{}, err
		} else if id == "" {
			return liveEngine{}, errNoRuntime()
		}
	}
	if r.conns[id] == nil {
		msg := fmt.Sprintf("no runtime %q (use docker or builtin)", id)
		return liveEngine{}, &Error{Code: model.ErrNotFound, Message: msg, away: errors.New(msg)}
	}
	e, err := r.engine(ctx, id)
	re, away := (*reconcileError)(nil), (*awayError)(nil)
	switch {
	case err == nil:
		return e, nil
	case ctx.Err() != nil:
		err = ctx.Err()
	case r.ctx.Err() != nil || err == errClosing:
		err = errClosing
	case errors.As(err, &re):
		err = &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: id, answers: true,
			Message: fmt.Sprintf("The %s runtime answers, but Knoll could not read its dens. Try again.", engineName(id))}
	case errors.As(err, &away):
		err = &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: id, away: away,
			Message: fmt.Sprintf("The %s runtime is not running. Start it in Runtimes.", engineName(id))}
	default: // silent, or an error that proves nothing
		err = engineSilent(id)
	}
	return liveEngine{id: id}, err
}

// engineBackend is readyEngine for a caller that needs only the connection and the info.
func (r *Runner) engineBackend(ctx context.Context, id string) (string, backend.Backend, backend.EngineInfo, error) {
	e, err := r.readyEngine(ctx, id)
	return e.id, e.be, e.info, err
}

// engineBackendNow is engineBackend for a delete: it does not use the saved result of a look that found no Docker
// engine, because that engine can answer again.
func (r *Runner) engineBackendNow(ctx context.Context, id string) (backend.Backend, error) {
	for try := 1; ; try++ {
		r.engineMu.Lock()
		c := r.conns[id]
		joins := c != nil && c.look != nil
		if !r.docker.found {
			r.docker.at = time.Time{}
		}
		r.engineMu.Unlock()
		_, be, _, err := r.engineBackend(ctx, id)
		if err == nil || !joins || try > 1 || isSilent(err) || ctx.Err() != nil || r.ctx.Err() != nil {
			return be, err
		}
		// The look started before this call: it can be older than the engine.
	}
}

// readyEngines returns every engine that answers, by id.
func (r *Runner) readyEngines(ctx context.Context) map[string]liveEngine {
	r.askAll(engineIDs...)
	out := map[string]liveEngine{}
	for _, id := range engineIDs {
		if e, err := r.engine(ctx, id); err == nil {
			out[id] = e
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
	es := r.engineCards(ctx)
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

// builtinCard is the last answer of the manager of the built-in engine (Info).
type builtinCard struct {
	info model.Engine
	done chan struct{} // closed at the end of the call that runs now, nil: none
}

// builtinInfo asks the manager of the built-in engine, one call at a time. A caller waits at most callWait for the
// answer to a call that started after it came, and not at all with wait false: then it gets the last answer.
func (r *Runner) builtinInfo(ctx context.Context, wait bool) model.Engine {
	t := time.NewTimer(callWait)
	defer t.Stop()
	r.engineMu.Lock()
	joined := r.builtin.done
	r.engineMu.Unlock()
	for {
		r.engineMu.Lock()
		done := r.builtin.done
		if done == nil {
			end, ok := r.track()
			if !ok {
				defer r.engineMu.Unlock()
				return r.builtin.info
			}
			done = make(chan struct{})
			r.builtin.done = done
			go func() {
				defer end()
				info := r.deps.builtin.Info(r.ctx)
				r.engineMu.Lock()
				defer r.engineMu.Unlock()
				r.builtin = builtinCard{info: info}
				close(done)
			}()
		}
		last := r.builtin.info
		r.engineMu.Unlock()
		if !wait && last.Status != "" {
			return last
		}
		select {
		case <-done:
			if done != joined {
				r.engineMu.Lock()
				defer r.engineMu.Unlock()
				return r.builtin.info
			}
		case <-ctx.Done():
			return last
		case <-t.C:
			return last
		}
	}
}

// engineCards are the rows of Engines. It asks the engines before it takes engineMu.
func (r *Runner) engineCards(ctx context.Context) []model.Engine {
	r.askAll(engineIDs...)
	def, _ := r.defaultEngine(ctx)
	live, derr := r.engine(ctx, model.EngineDocker)
	blive, berr := r.engine(ctx, model.EngineBuiltin)
	var manager model.Engine
	if r.deps.builtin != nil {
		manager = r.builtinInfo(ctx, !isSilent(berr))
	}
	var gv *model.EngineGVisor
	var gvActions []string
	if derr == nil {
		gv, gvActions = r.gvisorCard(ctx, live)
	}
	_, scoped := LinkFromContext(ctx)
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	dc := r.conns[model.EngineDocker]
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
		b = manager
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
	} else if isSilent(berr) && slices.Contains([]model.EngineStatus{"", model.EngineRunning, model.EngineStopped, model.EngineError}, b.Status) {
		bc := r.conns[model.EngineBuiltin]
		b.Status, b.Detail, b.Help, b.NoAnswerSince = model.EngineError, bc.noAnswerDetailLocked("", scoped), nil, bc.noAnswerSinceLocked()
		if !slices.Contains(b.Actions, model.EngineActionRefresh) {
			b.Actions = append(slices.Clone(b.Actions), model.EngineActionRefresh)
		}
	} else if berr == nil && blive.slow && b.Status == model.EngineStopped {
		b.Status = model.EngineRunning // it only answers late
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

	switch {
	case isSilent(derr):
		if d.Endpoint = r.docker.silent; dc.be != nil {
			d.Endpoint = dc.host
		}
		d.Status, d.Detail, d.NoAnswerSince = model.EngineNotFound, dc.noAnswerDetailLocked(d.Endpoint, scoped), dc.noAnswerSinceLocked()
		if dc.be == nil && r.docker.unusable != "" { // to wait or to restart Docker does not help
			if d.Detail = strings.TrimRight(r.docker.unusable, ". ") + "."; scoped {
				d.Detail = "Knoll cannot use the Docker endpoint of this node. The operator of the node must correct it."
			}
		}
	case r.docker.found:
		d.Status, d.Endpoint, d.Isolations = model.EngineRunning, r.docker.host, r.docker.isolations
		if !scoped {
			d.Detail = r.docker.detail
		}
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
		d.GVisor = gv
		d.Actions = append(d.Actions, gvActions...)
	default:
		d.Status, d.Detail = model.EngineNotFound, r.docker.detail
		d.Help = dockerHelp(runtime.GOOS, r.docker.denied, slices.Contains(b.Actions, model.EngineActionSetDefault))
	}
	if j, ok := r.runtimeJob(model.EngineDocker); ok { // a gVisor job
		d.JobID = j.ID
		if j.State == model.JobRunning {
			d.Progress = j.Progress
		}
		if d.Status == model.EngineNotFound {
			d.Status, d.Detail, d.Help, d.NoAnswerSince = model.EngineStarting, "Docker restarts to apply the gVisor change.", nil, nil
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

// noAnswerSinceLocked is since when an engine that is silent gives no answer. Callers hold engineMu.
func (c *engineConn) noAnswerSinceLocked() *time.Time {
	at := c.answeredAt
	if at.IsZero() && c.look != nil {
		at = c.look.start
	}
	if at.IsZero() {
		return nil
	}
	at = at.UTC().Round(time.Second)
	return &at
}

// noAnswerDetailLocked tells what to do about an engine that is silent. endpoint is of a Docker engine. The caller of a
// link (scoped) gets no endpoint and no error of the engine: these are for the operator of the node.
func (c *engineConn) noAnswerDetailLocked(endpoint string, scoped bool) string {
	what, way := "The "+engineName(c.id)+" runtime", "stop the runtime and start it again."
	if c.id == model.EngineDocker {
		way = "start or restart Docker, or select another endpoint."
		if !scoped && endpoint != "" {
			what = "The Docker engine at " + endpoint
		}
	}
	switch {
	case c.err == nil:
		what += " takes calls and does not answer them."
	case scoped:
		what += " does not answer correctly."
	default:
		what += " does not answer correctly: " + strings.TrimRight(c.err.Error(), ". ") + "."
	}
	return what + " Its dens are not lost, and Knoll asks it again. Wait, or " + way +
		" If it does not come back, you can remove a den from Knoll only: knoll den rm --forget."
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
	r.dropGVisorCache()
	if req.Endpoint != "" {
		return r.useDockerEndpoint(ctx, req)
	}
	r.engineMu.Lock()
	r.askAgainLocked(r.conns[model.EngineDocker])
	r.engineMu.Unlock()
	_, err := r.engineWithin(ctx, model.EngineDocker, callWait) // also leaves an engine that is away
	re := (*reconcileError)(nil)
	if ctx.Err() == nil {
		r.firstDocker(ctx, err == nil || errors.As(err, &re)) // a slow engine answers too
		_, err = r.engine(ctx, model.EngineDocker)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case req.Action == model.EngineActionRefresh:
		return nil // the status tells the result
	case isSilent(err):
		return engineSilent(model.EngineDocker)
	case err != nil && !errors.As(err, &re):
		return conflict("no Docker engine answers. Start Docker, then select Check again")
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return r.setDefaultLocked(model.EngineDocker)
}

// useDockerEndpoint goes to the endpoint that the user selected, when it answers.
func (r *Runner) useDockerEndpoint(ctx context.Context, req model.EngineActionRequest) error {
	be, err := r.deps.dial(req.Endpoint)
	var info backend.EngineInfo
	if err == nil {
		if info, err = ask(ctx, probeTimeout, be.Info); err != nil {
			be.Close()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return conflict("the endpoint %s does not answer. Make sure that Docker runs there", req.Endpoint)
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if r.dockerPin != "" && r.dockerPin != req.Endpoint {
		be.Close()
		return conflict("a gVisor job restarts Docker now. Wait until it ends, or cancel it")
	}
	if req.Endpoint != r.dockerEndpoint {
		if err := configfile.Set(r.cfg.Home, configDockerEndpoint, req.Endpoint); err != nil {
			be.Close()
			return err
		}
		r.dockerEndpoint = req.Endpoint
	}
	if req.Action == model.EngineActionSetDefault {
		if err := r.setDefaultLocked(model.EngineDocker); err != nil {
			be.Close()
			return err
		}
	}
	r.docker = dockerProbe{at: time.Now(), found: true, host: req.Endpoint, source: "custom endpoint", named: true, isolations: usableIsolations(info)}
	r.wanted = wantedEndpoint{} // the user selected an endpoint
	c := r.conns[model.EngineDocker]
	r.attachLocked(c, req.Endpoint, be)
	delete(c.quiet, req.Endpoint) // the others can still hang
	return nil
}

// firstDocker goes to the first Docker endpoint in the order that answers, for Check again. An engine in use that has
// dens stays, as in mayGoBackLocked: only an endpoint that the user named for Knoll takes it away. answers tells
// whether the engine in use answers. Without one, the look asked each endpoint already.
func (r *Runner) firstDocker(ctx context.Context, answers bool) {
	c := r.conns[model.EngineDocker]
	r.engineMu.Lock()
	cur, conn := c.host, c.conn
	stays := c.be == nil || r.dockerPin != ""
	if _, busy := r.runtimeJob(model.EngineDocker); busy {
		stays = true
	}
	dens := stays || r.hasDensLocked(c)
	r.engineMu.Unlock()
	if stays {
		return
	}
	passed := false // the engine in use
	be, p, err := r.probeDocker(ctx, probeTimeout, func(cand docker.Candidate) bool {
		if cand.Host == cur {
			passed = true
			return false
		}
		if passed {
			return !answers && !dens
		}
		return cand.Named || !dens
	})
	if ctx.Err() != nil {
		if be != nil {
			be.Close()
		}
		return
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if err != nil {
		if p.missed.Host != "" && c.conn == conn {
			r.wanted = wantedEndpoint{host: p.missed.Host, named: p.missed.Named}
		}
		return
	}
	_, busy := r.runtimeJob(model.EngineDocker)
	if c.conn != conn || busy || r.dockerPin != "" || !p.named && r.hasDensLocked(c) {
		be.Close() // something changed during the look
		return
	}
	lost := ""
	if !answers {
		lost = cur
	}
	r.docker = p
	r.wantLocked(lost)
	r.attachLocked(c, p.host, be)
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
		err := m.Do(ctx, req)
		r.engineMu.Lock()
		r.askAgainLocked(c)
		r.engineMu.Unlock()
		return "", engineErr(err)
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
		if err := m.Do(ctx, req); err != nil {
			return "", engineErr(err)
		}
		r.engineMu.Lock()
		defer r.engineMu.Unlock()
		r.detachLocked(c)
		clear(c.quiet) // the user stops it: then a refused connection is a proof again
		return "", nil
	case model.EngineActionUpdateGVisor:
		return r.enqueueBuiltinGVisor(ctx, false)
	case model.EngineActionSetAutoUpdate:
		return "", r.setEngineAutoUpdate(req.AutoUpdate)
	}
	return "", badRequest("unknown runtime action %q", req.Action)
}

// actsOn reports whether a runtime job for engine id waits or runs, or a gVisor job restarts Docker. An engine that is
// away then comes back soon. For an action of the manager without a job, the proof that the engine is away is ErrBusy.
func (r *Runner) actsOn(id string) bool {
	if _, busy := r.runtimeJob(id); busy {
		return true
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	return id == model.EngineDocker && r.dockerPin != ""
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
	if isSilent(err) {
		return nil, denSilent(rec)
	}
	if err == errClosing {
		return nil, err
	}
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

// denSilent is the 409 of a call on a den whose engine is silent.
func denSilent(rec store.Record) error {
	return &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: rec.Engine, silent: true,
		Message: fmt.Sprintf("den %s runs on the %s runtime, which does not answer. Wait until it answers, or start or restart the runtime, then try again.", rec.Name, engineName(rec.Engine))}
}

// refuseSilent answers denSilent when the engine of den id is known to be silent. A call that changes a den makes it
// before it waits for the lock of the den: work that waits for the engine can hold it.
func (r *Runner) refuseSilent(ctx context.Context, id string) error {
	rec, err := r.store.Get(ctx, id)
	if err != nil || !visible(ctx, rec) || !r.knownSilent(rec.Engine) {
		return nil // the call itself tells the rest
	}
	return denSilent(rec)
}
