package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// An engine can take a call and never answer it (docs/ARCHITECTURE.md, "An engine that does not answer"). So no call
// to an engine runs while engineMu is held: a look asks one engine in the background, and callers wait for it for a
// short time. A time limit never proves that an engine, or a container in it, is gone.

// Limits for an engine that does not answer. Tests make them shorter.
var (
	callWait     = 4 * time.Second  // a caller waits this long for an engine that does not answer
	probeTimeout = 3 * time.Second  // one endpoint of a look for a Docker engine
	silentAfter  = 30 * time.Second // from the last answer until an engine that does not answer is silent; before, it is slow
	tryLimit     = 8 * time.Second  // the second try of a silent engine; see laterTry
	tryPause     = time.Second      // between two tries
	readLimit    = 30 * time.Second // one short read (info, list, inspect, image list) outside a path that serves all engines
	answerCheck  = 10 * time.Second // how often whileAnswers asks the engine
)

// laterTry is the limit of a try after the first one. An old connection can stay dead after the engine is back, so it is
// short at first. It grows to readLimit: a slow engine comes back, and fewer calls wait in an engine that hangs.
func laterTry(pass int) time.Duration {
	limit := tryLimit
	for ; pass > 2 && limit < readLimit; pass-- {
		limit *= 2
	}
	return min(limit, readLimit)
}

// errNoAnswer: an engine did not answer a call in the limit, or its error does not prove that it is away (awayLocked).
// Nothing is known then.
var errNoAnswer error = &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, silent: true,
	Message: "The runtime does not answer. Wait until it answers, then try again."}

// engineSilent is errNoAnswer for engine id.
func engineSilent(id string) error {
	return &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: id, silent: true,
		Message: silentText(id) + " Wait until it answers, or restart it, then try again."}
}

func silentText(id string) string {
	return fmt.Sprintf("The %s runtime does not answer.", engineName(id))
}

func isSilent(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.silent
}

// awayError is the error of a look that proved that the engine is away. Any other error says nothing about the engine,
// for example errClosing.
type awayError struct{ error }

func (e *awayError) Unwrap() error { return e.error }

// awayProof is the proof in an error of readyEngine that the engine is away, or nil.
func awayProof(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e.away
	}
	return nil
}

// ask makes one call to an engine with a limit. errNoAnswer: the limit came first.
func ask[T any](ctx context.Context, limit time.Duration, call func(context.Context) (T, error)) (T, error) {
	lctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	v, err := call(lctx)
	if err != nil && ctx.Err() == nil && lctx.Err() != nil {
		err = errNoAnswer
	}
	return v, err
}

func inspect(ctx context.Context, be backend.Backend, id string) (backend.Container, error) {
	return ask(ctx, readLimit, func(ctx context.Context) (backend.Container, error) { return be.Inspect(ctx, id) })
}

// liveEngine is an engine that a call can use, with the connection that is in use now.
type liveEngine struct {
	id       string
	be       backend.Backend
	info     backend.EngineInfo
	endpoint string
	conn     int  // engineConn.conn
	slow     bool // it did not answer the last look yet: only calls for one of its dens go to it
}

// engineLook is one refresh of the info of an engine. It ends only when the engine answers, is away, or was replaced.
type engineLook struct {
	start  time.Time // a caller waits until callWait after it
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	early  chan struct{} // closed when the info is known, and only the list of a slowList goes on
	// After done:
	engine   liveEngine
	err      error // the engine is away, or a reconcileError
	replaced bool  // another connection is in use, or a new look runs: look again
}

// awayLocked is the only rule for "the engine is away". err is of a call to endpoint host of engine c, which began at
// start. Everything that is not proven counts as silent. The accept queue of an engine that hangs fills up, and then its
// socket refuses connections too. So after a late answer, only a socket that does not exist is a proof, until the
// endpoint gives a good answer, the user selects it, or Knoll stops or starts the built-in engine. Callers hold engineMu.
func (c *engineConn) awayLocked(host string, err error, start time.Time) bool {
	if isSilent(err) || time.Since(start) >= callWait {
		c.quiet[c.quietKey(host)] = true
	}
	switch {
	case errors.Is(err, backend.ErrNoSocket):
		return true
	case errors.Is(err, backend.ErrAway):
		return !c.quiet[c.quietKey(host)]
	}
	return errors.Is(err, engine.ErrNotRunning) // the manager knows it: not installed, stopped, or an action of Knoll runs (ErrBusy)
}

// quietKey names an endpoint in engineConn.quiet. The built-in engine has one, also before Knoll knows it.
func (c *engineConn) quietKey(host string) string {
	if c.id == model.EngineBuiltin {
		return ""
	}
	return host
}

// notAnsweredLocked notes a try that proved nothing. Callers hold engineMu.
func (c *engineConn) notAnsweredLocked(err error) {
	c.late, c.err = true, nil
	if !isSilent(err) {
		c.err = err
	}
}

// goodLocked saves the answer of the engine to a look. Callers hold engineMu.
func (c *engineConn) goodLocked(info backend.EngineInfo) {
	now := time.Now()
	c.info, c.infoAt, c.answeredAt, c.err, c.identity, c.listLate, c.late = &info, now, now, nil, info.Identity, false, false
	delete(c.quiet, c.quietKey(c.host))
}

// fresh reports whether the info of c needs no look. Callers hold engineMu.
func (c *engineConn) fresh() bool {
	return c.info != nil && c.be != nil && !c.listLate && time.Since(c.infoAt) < engineInfoTTL
}

// liveLocked is the engine in use. Callers hold engineMu, and c has a connection and an info.
func (c *engineConn) liveLocked() liveEngine {
	return liveEngine{id: c.id, be: c.be, info: *c.info, endpoint: c.host, conn: c.conn}
}

// lookLocked returns the look that runs now, or starts one. The error tells why no look is necessary (the last one
// found no Docker engine a moment ago) or possible. Callers hold engineMu.
func (r *Runner) lookLocked(c *engineConn) (*engineLook, error) {
	if c.look != nil {
		return c.look, nil
	}
	if c.id == model.EngineDocker && c.be == nil && !r.docker.found && r.docker.silent == "" && !r.docker.at.IsZero() && time.Since(r.docker.at) < dockerProbeTTL {
		return nil, &awayError{errors.New(r.docker.detail)}
	}
	return r.startLookLocked(c, time.Now())
}

// startLookLocked starts a look of c. start: see engineLook. Callers hold engineMu, and no look of c runs.
func (r *Runner) startLookLocked(c *engineConn, start time.Time) (*engineLook, error) {
	done, ok := r.trackLook()
	if !ok {
		return nil, errClosing
	}
	l := &engineLook{start: start, done: make(chan struct{}), early: make(chan struct{})}
	l.ctx, l.cancel = context.WithCancel(r.ctx)
	c.look = l
	go func() {
		defer done()
		r.runLook(l, c)
	}()
	return l, nil
}

// dropLookLocked ends the look of c: what it finds does not count any more. Callers hold engineMu.
func (c *engineConn) dropLookLocked() {
	if c.look == nil {
		return
	}
	if time.Since(c.look.start) >= callWait {
		c.late = true
		if c.err == nil {
			c.quiet[c.quietKey(c.host)] = true
		}
	}
	c.look.cancel()
	c.look = nil
}

// expireLocked makes the next call ask engine c, and not use what is known. It joins a look that runs. Callers hold
// engineMu.
func (r *Runner) expireLocked(c *engineConn) {
	c.infoAt = time.Time{}
	if c.id == model.EngineDocker && !r.docker.found {
		r.docker.at = time.Time{}
	}
}

// askAgainLocked is expireLocked for a click of the user: a silent engine gets a new try now, because the one that runs
// can wait for a dead connection. Other callers still do not wait for it. Callers hold engineMu.
func (r *Runner) askAgainLocked(c *engineConn) {
	r.expireLocked(c)
	if l := c.look; l != nil && time.Since(l.start) > callWait {
		c.dropLookLocked()
		_, _ = r.startLookLocked(c, l.start)
	}
}

// askAll starts a look of each engine that needs one, so that callers wait for all of them at the same time.
func (r *Runner) askAll(ids ...string) {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	for _, id := range ids {
		if c := r.conns[id]; !c.fresh() {
			_, _ = r.lookLocked(c)
		}
	}
}

// engine returns engine id. It waits at most callWait, and not at all for an engine that is known to be late. The
// error is silent (isSilent), a reconcileError, the error of ctx, or tells why the engine is away.
func (r *Runner) engine(ctx context.Context, id string) (liveEngine, error) {
	return r.engineWithin(ctx, id, 0)
}

// engineNow is engine for a caller that needs an answer from since or later, and no slow engine. A loop that waits keeps
// its since: an answer can come between two of its calls.
func (r *Runner) engineNow(ctx context.Context, id string, since time.Time) (liveEngine, error) {
	r.engineMu.Lock()
	c := r.conns[id]
	at := c.infoAt
	r.expireLocked(c)
	if !at.Before(since) {
		c.infoAt = at
	}
	r.engineMu.Unlock()
	e, err := r.engineWithin(ctx, id, callWait)
	if err == nil && e.slow {
		err = errNoAnswer
	}
	return e, err
}

// engineWithin is engine for a caller that waits at least as long as least, also for a late engine.
func (r *Runner) engineWithin(ctx context.Context, id string, least time.Duration) (liveEngine, error) {
	called := time.Now()
	c := r.conns[id]
	for {
		r.engineMu.Lock()
		if c.fresh() {
			e := c.liveLocked()
			r.engineMu.Unlock()
			return e, nil
		}
		if err := ctx.Err(); err != nil {
			r.engineMu.Unlock()
			return liveEngine{}, err
		}
		l, err := r.lookLocked(c)
		r.engineMu.Unlock()
		if err != nil {
			return liveEngine{}, err
		}
		if wait := max(callWait-time.Since(l.start), least-time.Since(called)); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-l.done:
			case <-l.early:
			case <-ctx.Done():
			case <-t.C:
			}
			t.Stop()
		}
		select {
		case <-l.done:
			if l.replaced && r.ctx.Err() == nil {
				continue
			}
			return l.engine, l.err
		default:
		}
		if err := ctx.Err(); err != nil {
			return liveEngine{}, err
		}
		r.engineMu.Lock()
		if c.look != l || c.fresh() {
			r.engineMu.Unlock()
			continue
		}
		var e liveEngine
		err = errNoAnswer
		if c.slowLocked() {
			e, err = c.liveLocked(), nil
			e.slow = true
		}
		r.engineMu.Unlock()
		return e, err
	}
}

// slowLocked reports whether an engine that is late still counts as one that answers. One whose last try gave an error
// does not. Callers hold engineMu.
func (c *engineConn) slowLocked() bool {
	return c.be != nil && c.info != nil && c.err == nil && time.Since(c.answeredAt) < silentAfter
}

// knownSilent reports whether engine id is silent, without a look.
func (r *Runner) knownSilent(id string) bool {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	c := r.conns[id]
	return c != nil && c.look != nil && time.Since(c.look.start) >= callWait && !c.fresh() && !c.slowLocked()
}

// lateList notes that e did not answer a container list in time: the next look asks for the list too. The call that
// saw it waited already, so nobody waits for this look.
func (r *Runner) lateList(e liveEngine) {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	c := r.conns[e.id]
	if c.conn != e.conn {
		return
	}
	c.listLate, c.late, c.quiet[c.quietKey(c.host)] = true, true, true
	if c.look == nil {
		_, _ = r.startLookLocked(c, time.Now().Add(-callWait))
	}
}

// lookLists reports whether the looks sync the dens of e, because its lists always need longer than callWait. Then
// nobody else asks for a list. It starts the next look when the last list is old: this one holds up no call (answered).
func (r *Runner) lookLists(e liveEngine) bool {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	c := r.conns[e.id]
	if c.conn != e.conn || !c.slowList {
		return false
	}
	if c.look == nil && time.Since(c.listAt) >= engineInfoTTL {
		c.listLate = true
		_, _ = r.startLookLocked(c, time.Now())
	}
	return true
}

// lookSync is the container list of a look, for an engine that did not answer one in time. It syncs the dens as list
// does: the next list can be late again.
func (r *Runner) lookSync(l *engineLook, c *engineConn, be backend.Backend, identity string, limit time.Duration) error {
	creating := r.creatingDens() // as in list
	recs, err := r.store.List(l.ctx)
	if err != nil {
		return nil // the next list tells it
	}
	creating = stillCreating(recs, creating)
	recs = slices.DeleteFunc(recs, func(rec store.Record) bool { return rec.Engine != c.id })
	start := time.Now()
	conts, err := ask(l.ctx, limit, func(ctx context.Context) ([]backend.Container, error) {
		return r.syncConts(ctx, be, identity, recs)
	})
	if isSilent(err) || l.ctx.Err() != nil {
		return err
	}
	slow := time.Since(start) >= callWait
	if err == nil {
		// Not with the context of the look: the deletes of temporary dens can go on after its end.
		err = r.syncDens(r.ctx, engineView{be: be, identity: identity, conts: conts}, recs, creating, newDenSync())
	}
	if err != nil {
		r.log.Warn("sync the dens with an engine", "engine", c.id, "err", err)
		slow = false // it answers: the next list tells its error
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if c.look == l {
		c.slowList, c.listAt = slow, time.Now()
	}
	return nil
}

// runLook asks engine c until it answers or is away. There is never more than one try at a time.
func (r *Runner) runLook(l *engineLook, c *engineConn) {
	defer l.cancel()
	var e liveEngine
	var err error
	for pass := 1; ; pass++ {
		if e, err = r.readEngine(l, c, pass); !isSilent(err) {
			break
		}
		if pass == 1 {
			r.engineMu.Lock()
			cause := c.err // nil: a time limit
			r.engineMu.Unlock()
			r.log.Warn("an engine does not answer; its dens stay, and Knoll asks it again", "engine", c.id, "err", cause)
		}
		select {
		case <-l.ctx.Done():
		case <-time.After(tryPause):
		}
		if l.ctx.Err() != nil {
			err = l.ctx.Err()
			break
		}
	}
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	l.engine, l.err, l.replaced = e, err, c.look != l
	if !l.replaced {
		c.look = nil
	}
	close(l.done)
}

// errReplaced ends a look whose engine is not in use any more.
var errReplaced = errors.New("another look replaced this one")

// readEngine is one pass of a look: it connects, reads the info, and compares the dens with an engine that is new.
// When the engine in use is away, it connects one more time: only when no engine answers then, the engine is down.
func (r *Runner) readEngine(l *engineLook, c *engineConn, pass int) (liveEngine, error) {
	if c.id == model.EngineDocker {
		r.engineMu.Lock()
		r.retryWantedLocked(c)
		r.engineMu.Unlock()
	}
	for try := 1; ; try++ {
		be, known, limit, err := r.connect(l, c, pass)
		if err != nil {
			return liveEngine{}, err
		}
		start := time.Now()
		info, err := ask(l.ctx, limit, func(ctx context.Context) (backend.EngineInfo, error) { return stableInfo(ctx, be, known) })
		if err == nil {
			return r.answered(l, c, be, info, limit)
		}
		if l.ctx.Err() != nil {
			return liveEngine{}, l.ctx.Err() // this says nothing about the engine
		}
		r.engineMu.Lock()
		if c.look != l {
			r.engineMu.Unlock()
			return liveEngine{}, errReplaced
		}
		away := c.awayLocked(c.host, err, start)
		stays := !away && r.staysLocked(c, err)
		if !stays {
			r.log.Warn("engine stopped answering", "engine", c.id, "endpoint", c.host, "err", err)
			r.disconnectLocked(c)
			c.err = err
		}
		if away {
			err = &awayError{err}
		} else {
			c.notAnsweredLocked(err)
			err = errNoAnswer
		}
		r.engineMu.Unlock()
		if stays || try > 1 {
			return liveEngine{}, err
		}
	}
}

// staysLocked reports whether Knoll stays in engine c, which is not proven to be away (err). Only a Docker engine
// without dens counts as one that stopped: at once for an error, and after silentAfter when it is silent. Callers hold
// engineMu.
func (r *Runner) staysLocked(c *engineConn, err error) bool {
	if c.id != model.EngineDocker || r.dockerPin != "" || isSilent(err) && time.Since(c.answeredAt) < silentAfter {
		return true
	}
	_, busy := r.runtimeJob(model.EngineDocker)
	return busy || r.hasDensLocked(c)
}

// connect returns the connection of engine c, and makes one when it has none. known is the identity of the last
// answer, limit the time for the next read.
func (r *Runner) connect(l *engineLook, c *engineConn, pass int) (be backend.Backend, known string, limit time.Duration, err error) {
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	known, limit = c.identity, laterTry(pass)
	if c.be != nil {
		limit = max(limit, silentAfter-time.Since(c.answeredAt)) // a late answer counts
	}
	start := time.Now()
	// failed ends a try without a connection. away: this is proven.
	failed := func(err error, away bool) error {
		switch {
		case l.ctx.Err() != nil:
			return l.ctx.Err()
		case c.look != l:
			return errReplaced
		case away:
			c.info, c.err = nil, err
			return &awayError{err}
		}
		c.notAnsweredLocked(err)
		return errNoAnswer
	}
	switch c.id {
	case model.EngineDocker:
		if c.be != nil {
			return c.be, known, limit, nil
		}
		wait := probeTimeout
		if pass > 1 {
			wait = limit
		}
		r.engineMu.Unlock()
		be, p, err := r.probeDocker(l.ctx, wait, nil)
		r.engineMu.Lock()
		if l.ctx.Err() == nil && c.look == l { // a look that ended early says nothing
			r.docker = p
		}
		if err != nil {
			return nil, "", 0, failed(err, p.silent == "")
		}
		if c.look != l {
			be.Close()
			return nil, "", 0, errReplaced
		}
		r.wantLocked(c.host) // it had a connection before: that endpoint stopped answering
		r.connectedLocked(c, p.host, be)
		if p.silent != "" && r.wanted.host == p.silent {
			r.wantedAt = time.Time{} // answered tries it at once
		}
		return be, known, limit, nil
	case model.EngineBuiltin:
		if r.deps.builtin == nil {
			return nil, "", 0, failed(errors.New("this build has no built-in engine"), true)
		}
		r.engineMu.Unlock()
		host, err := ask(l.ctx, tryLimit, r.deps.builtin.DockerHost)
		r.engineMu.Lock()
		if errors.Is(err, engine.ErrNoAnswer) {
			err = errNoAnswer
		}
		switch {
		case err != nil:
			return nil, "", 0, failed(fmt.Errorf("built-in engine: %w", err), l.ctx.Err() == nil && c.awayLocked("", err, start))
		case c.look != l:
			return nil, "", 0, errReplaced
		case c.host == host && c.be != nil:
			return c.be, known, limit, nil
		}
		be, err := r.dialBuiltin(host)
		if err != nil {
			return nil, "", 0, failed(fmt.Errorf("built-in engine: %w", err), false)
		}
		r.connectedLocked(c, host, be)
		return be, known, limit, nil
	}
	return nil, "", 0, failed(fmt.Errorf("unknown engine %q", c.id), true)
}

// answered ends a pass whose engine gave its info. The first answer of each engine compares the store with it.
func (r *Runner) answered(l *engineLook, c *engineConn, be backend.Backend, info backend.EngineInfo, limit time.Duration) (liveEngine, error) {
	r.engineMu.Lock()
	if c.look != l {
		r.engineMu.Unlock()
		return liveEngine{}, errReplaced
	}
	key, listLate, forgot := engineKey(info.Identity, c.host), c.listLate, c.forgot
	wasDown, switched := c.err != nil || c.late || time.Since(l.start) >= callWait, c.identity != info.Identity && len(c.reconciled) > 0
	first, host := !c.reconciled[key], c.host
	if !first && listLate && c.slowList && !wasDown {
		c.goodLocked(info) // the list needs long as always: the other calls do not wait for it
		close(l.early)
	}
	r.engineMu.Unlock()
	if switched {
		r.log.Warn("another engine answers for this runtime: the dens of the engine before wait for it", "engine", c.id, "endpoint", host)
	}
	var err error
	if first {
		err = r.reconcile(l.ctx, limit, c.id, be, info.Identity)
	} else if listLate {
		err = r.lookSync(l, c, be, info.Identity, limit)
	}
	if l.ctx.Err() != nil {
		return liveEngine{}, l.ctx.Err()
	}
	r.engineMu.Lock()
	if c.look != l {
		r.engineMu.Unlock()
		return liveEngine{}, errReplaced
	}
	if isSilent(err) {
		c.listLate, c.quiet[c.quietKey(host)] = listLate || c.listLate, true
		c.notAnsweredLocked(err)
		r.engineMu.Unlock()
		return liveEngine{}, err
	}
	c.goodLocked(info)
	if c.id == model.EngineDocker {
		r.docker.isolations = usableIsolations(info)
		r.retryWantedLocked(c)
	}
	r.saveEndpointLocked(l.ctx, c)
	e := c.liveLocked()
	if errors.Is(err, errEngineChanged) {
		c.info = nil
	}
	if first && err == nil && c.forgot == forgot { // else a den was removed from Knoll meanwhile: it can come back
		c.reconciled[key] = true
	}
	connected := c.isNew && err == nil
	c.isNew = c.isNew && !connected
	r.engineMu.Unlock()
	if err != nil {
		r.log.Warn("compare the dens with an engine", "engine", c.id, "endpoint", host, "err", err)
		return e, &reconcileError{err}
	}
	if !first && (wasDown || switched) {
		r.engineBack(l.ctx, c.id, info.Identity, be)
	}
	if switched || wasDown { // what waited for this engine
		r.kickEntrances("")
		r.recoverClonesSoon()
	}
	if connected {
		r.engineConnected(e)
	}
	if first || connected || switched || wasDown {
		r.lateSoon()
		if r.cfg.EngineBack != nil {
			r.cfg.EngineBack()
		}
	}
	return e, nil
}

// probeDocker looks for a Docker engine among the candidates that only accepts (nil: all). It returns a connection
// when one answers (the caller owns it). dockerProbe.silent has the first endpoint that is not proven to be away, and
// then the error is of that one.
func (r *Runner) probeDocker(ctx context.Context, limit time.Duration, only func(docker.Candidate) bool) (backend.Backend, dockerProbe, error) {
	conn := r.conns[model.EngineDocker]
	r.engineMu.Lock()
	cands, pin := r.deps.candidates(r.dockerEndpoint), r.dockerPin
	r.engineMu.Unlock()
	if pin != "" {
		cands = pinCandidates(cands, pin)
	}
	p := dockerProbe{at: time.Now()}
	var silentErr error // of p.silent
	var tried []string
	for _, c := range cands {
		if only != nil && !only(c) {
			continue
		}
		start := time.Now()
		be, err := r.deps.dial(c.Host)
		unusable := ""
		if err == nil {
			var info backend.EngineInfo
			if info, err = ask(ctx, limit, be.Info); err == nil {
				p.found, p.host, p.source, p.named, p.isolations = true, c.Host, c.Source, c.Named, usableIsolations(info)
				r.engineMu.Lock()
				delete(conn.quiet, c.Host)
				r.engineMu.Unlock()
				return be, p, nil
			}
			be.Close()
		} else {
			unusable = fmt.Sprintf("Knoll cannot use the endpoint %s (%s): %v", c.Host, c.Source, err)
			p.detail = cmp.Or(p.detail, unusable)
		}
		if ctx.Err() != nil {
			return nil, p, ctx.Err()
		}
		if c.Selected && p.missed.Host == "" {
			p.missed = c
		}
		r.engineMu.Lock()
		away := conn.awayLocked(c.Host, err, start)
		r.engineMu.Unlock()
		if !away && p.silent == "" {
			p.silent, p.unusable, silentErr = c.Host, unusable, err
		}
		why := err.Error()
		if isSilent(err) {
			why = fmt.Sprintf("no answer in %s", limit)
		}
		p.denied = p.denied || strings.Contains(why, "permission denied")
		tried = append(tried, fmt.Sprintf("%s (%s): %s", c.Host, c.Source, why))
	}
	if len(tried) == 0 {
		p.detail = "No Docker engine found (" + r.deps.searched() + ")."
	} else {
		p.detail = "Docker did not answer: " + strings.Join(tried, "; ")
	}
	if p.silent != "" {
		return nil, p, silentErr
	}
	return nil, p, errors.New(p.detail)
}

// whileAnswers is ctx until be gives no answer for silentAfter, or for callWait when Knoll stops or changes its settings. It is for work that
// changes a den and holds its lock, never for a pull, a build, a load, a copy or a create. See silentCause.
func (r *Runner) whileAnswers(ctx context.Context, be backend.Backend) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	ended := make(chan struct{})
	closing, limit, every, last := r.closeCtx.Done(), silentAfter, answerCheck, callWait
	go func() {
		defer close(ended)
		for {
			t := time.NewTimer(every)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-closing:
				closing, limit = nil, last
			case <-t.C:
			}
			t.Stop()
			actx, end := context.WithCancel(ctx)
			stop := func() bool { return true }
			if closing != nil {
				stop = context.AfterFunc(r.closeCtx, end) // the longer limit does not hold up the stop
			}
			_, err := ask(actx, limit, be.Info)
			stop()
			end()
			if isSilent(err) {
				cancel(errNoAnswer)
				return
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled); <-ended }
}

// untilSilent is ctx, and goes on after its end as long as be answers (whileAnswers). It is for a load that the engine
// finishes also after a cancel. When Knoll closes, it ends cleanupTimeout after CloseSoon at the latest: see loadCanceled.
func (r *Runner) untilSilent(ctx context.Context, be backend.Backend) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	ended := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(ended)
		w, end := r.whileAnswers(out, be)
		defer end()
		select {
		case <-w.Done():
			cancel(context.Cause(w))
		case <-r.loadsCtx.Done():
			cancel(errLoadLeft)
		}
	})
	return out, func() {
		started := !stop()
		if cancel(context.Canceled); started {
			<-ended
		}
	}
}

// undoContext is for the removal of what a job made. It ends after cleanupTimeout. When Knoll closes, it ends with the
// waits for the image loads: a load and its undo have one limit together.
func (r *Runner) undoContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), cleanupTimeout)
	stop := context.AfterFunc(r.loadsCtx, cancel)
	return ctx, func() { stop(); cancel() }
}

// errLoadLeft is the end of a load that the engine still works on when Knoll closes. Nobody undoes this load.
var errLoadLeft = fmt.Errorf("Knoll closes and leaves the image load to the engine: %w", context.Canceled)

// loadCanceled is the error of a load of ref whose ctx ended. lctx is the context of its call, from untilSilent.
func (r *Runner) loadCanceled(ctx, lctx context.Context, ref string) error {
	if errors.Is(context.Cause(lctx), errLoadLeft) {
		r.log.Warn("Knoll closes and leaves an image load to the engine: this image can stay there", "image", ref)
		return errLoadLeft
	}
	return ctx.Err()
}

// silentCause is err, or errNoAnswer when whileAnswers ended ctx.
func silentCause(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); err != nil && isSilent(cause) {
		return cause
	}
	return err
}
