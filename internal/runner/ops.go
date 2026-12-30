package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	defaultExecTimeout = 5 * time.Minute
	maxExecTimeout     = time.Hour
	maxExecOutput      = 8 << 20
	stopGrace          = 10 * time.Second
	defaultLogTail     = 200
	maxLogTail         = 10000
)

// Limits of the engine calls of a stop and a restart. Tests make them shorter.
// LIFECYCLE_TIMEOUT_MS of the UI is longer than a full restart.
var (
	secretSweepLimit  = 10 * time.Second // the deletes of all secret files before a stop
	restartStopLimit  = 90 * time.Second // the stop of a restart: also recordStopTimeout, secretSweepLimit and stopGrace
	restartStartLimit = time.Minute      // the start of the container and the injection of a restart
	removeLimit       = 5 * time.Minute  // from the first delete of remove in the engine to its end
)

// List returns the dens of this node the caller's link scope sees, oldest first.
func (r *Runner) List(ctx context.Context) ([]model.Den, error) {
	recs, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Den, 0, len(recs))
	for _, rec := range recs {
		if visible(ctx, rec) {
			out = append(out, rec.Den)
		}
	}
	return out, nil
}

// Get returns one den with its state synced with the engine.
func (r *Runner) Get(ctx context.Context, id string) (model.Den, error) {
	rec, err := r.get(ctx, id)
	return rec.Den, err
}

func (r *Runner) get(ctx context.Context, id string) (store.Record, error) {
	if !model.ValidDenID(id) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	if rec, err := r.store.Get(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return store.Record{}, r.notFoundGone(ctx, id)
		}
		return store.Record{}, err
	} else if !visible(ctx, rec) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	recs, err := r.list(ctx)
	if err != nil {
		return store.Record{}, err
	}
	for _, rec := range recs {
		if rec.ID == id {
			return rec, nil
		}
	}
	return store.Record{}, r.notFoundGone(ctx, id) // the list deleted it (DeleteOnStop)
}

// running returns a den that must be running, and the backend of its
// engine, for exec and friends.
func (r *Runner) running(ctx context.Context, id string) (store.Record, backend.Backend, error) {
	if err := r.notSnapshotting(id, false); err != nil {
		return store.Record{}, nil, err
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return rec, nil, err
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec, nil, err
	}
	if rec.State != model.StateRunning {
		return rec, nil, conflict("den %s is %s, not running", rec.Name, rec.State)
	}
	return rec, be, nil
}

func (r *Runner) desktop(ctx context.Context, id string) (store.Record, backend.Backend, error) {
	rec, err := r.get(ctx, id)
	if err != nil {
		return rec, nil, err
	}
	if rec.Kind != model.KindDesktop {
		return rec, nil, conflict("den %s is a %s den without a display", rec.Name, rec.Kind)
	}
	return r.running(ctx, id)
}

// Start starts a den and waits until it is ready. In the state error the container can still run: then
// Start only waits again. A den with DeleteOnStop whose container does not run is deleted (404). A stop or a delete ends
// it, see denLock.
func (r *Runner) Start(ctx context.Context, id string) (_ model.Den, err error) {
	rec, err := r.changeable(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	early, end := r.denLock(id).untilStop(ctx)
	defer end()
	name := rec.Name
	defer func() { err = r.endedCall(ctx, "start", id, name, early, err) }()
	unlock, err := r.lockFor(early, id)
	if err != nil {
		return model.Den{}, err
	}
	defer unlock()
	rec, err = r.get(early, id)
	if err != nil {
		return rec.Den, err
	}
	be, err := r.denBackend(early, rec)
	if err != nil {
		return rec.Den, err
	}
	answers, endAnswers := r.whileAnswers(early, be)
	defer endAnswers()
	switch rec.State {
	case model.StateCreating:
		return rec.Den, conflict("den %s is still being created", rec.Name)
	case model.StateRunning:
		return rec.Den, nil
	}
	c, err := r.containerNow(answers, be, rec)
	if err != nil {
		return rec.Den, silentCause(answers, err)
	}
	if rec.DeleteOnStop && !c.Running { // a den whose restart did not end starts (claimDelete)
		if err := endedBy(early); err != nil {
			return rec.Den, err // the stop or the delete deletes it
		}
		kept, err := r.deleteStopped(ctx, be, rec, stoppedReason(rec, nil, nil), true)
		if err != nil {
			return rec.Den, err
		}
		if !kept {
			return rec.Den, r.notFoundGone(ctx, id)
		}
	}
	vals, err := r.startSecrets(answers, rec)
	defer wipeSecrets(vals)
	if err != nil {
		return rec.Den, silentCause(answers, err)
	}
	if err := endedBy(early); err != nil {
		return rec.Den, err
	}
	end()
	endAnswers()

	ctx, endWork := r.whileAnswers(ctx, be)
	defer endWork()
	if err = r.launch(ctx, be, &rec, vals, c.Running); err == nil {
		err = r.becomeReady(ctx, be, &rec)
	}
	return rec.Den, silentCause(ctx, err)
}

// endedCall is err of a start or restart (what), or the 409 that says that a stop or a delete ended it. early is the
// context of its part before the first call that changes the container. A 404 stays: the den is gone.
func (r *Runner) endedCall(ctx context.Context, what, id, name string, early context.Context, err error) error {
	if by := endedBy(early); err != nil && by != nil && Code(err) != model.ErrNotFound {
		err = by
	}
	var e *endedError
	if !errors.As(err, &e) {
		return err
	}
	if rec, err := r.store.Get(context.WithoutCancel(ctx), id); err == nil && !visible(ctx, rec) { // a move came first
		return notFound("no den %q on this node", id)
	}
	return conflict("The %s of den %s ended, because a %s came", what, name, e.by)
}

// changeable returns den id for a call of the caller of ctx that starts or stops it. It refuses the call while a clone
// copies the den, or while its engine is silent.
func (r *Runner) changeable(ctx context.Context, id string) (store.Record, error) {
	rec, err := r.deletable(ctx, id)
	if err == nil {
		err = r.refuseSilent(ctx, id)
	}
	return rec, err
}

// startPoll is how often containerNow looks at a container while a start call is open.
const startPoll = 250 * time.Millisecond

// containerNow asks the engine for the container of a den. It is empty when it is proven to be gone, or when the den never
// had one. A start call that Knoll gave up can still start it: containerNow waits for the end of this call, or until the
// container runs, because then the call did its work. After stopWait it answers 409. Callers hold the lock of the den.
func (r *Runner) containerNow(ctx context.Context, be backend.Backend, rec store.Record) (backend.Container, error) {
	if rec.ContainerID == "" {
		return backend.Container{}, nil
	}
	l, look := r.denLock(rec.ID), ctx
	if l.startOpen() != nil {
		limited, cancel := context.WithTimeout(ctx, stopWait)
		defer cancel()
		answers, end := r.whileAnswers(limited, be)
		defer end()
		look = answers
	}
	for {
		open := l.startOpen() // before the look: a call that ends after it can change the container
		c, err := inspect(look, be, rec.ContainerID)
		switch {
		case errors.Is(err, backend.ErrNotFound):
			return backend.Container{}, r.provenGone(ctx, be, rec)
		case err == nil && c.Running:
			l.setOpen(nil)
			return c, nil
		case err == nil && open == nil:
			return c, nil
		case err != nil && look.Err() == nil:
			return backend.Container{}, fmt.Errorf("inspect container: %w", err)
		}
		select {
		case <-open:
		case <-look.Done():
			if cause := context.Cause(look); ctx.Err() != nil || isSilent(cause) {
				return backend.Container{}, cause
			}
			return backend.Container{}, conflict("The runtime still starts the container of den %s, and did not end this in %s. Knoll changed nothing. "+
				"Try again later. If the runtime does not end it, restart Knoll on the node, then try again.", rec.Name, stopWait)
		case <-time.After(startPoll):
		}
	}
}

// notStartedError is an answer of the engine that proves that a den did not start: the engine refused the start, the
// container ended, or the den was not ready in its time.
type notStartedError struct{ error }

func (e *notStartedError) Unwrap() error { return e.error }

// didNotStart reports whether err is such a proof. A time limit of Knoll, a lost connection and a silent engine are none.
func didNotStart(err error) bool {
	var refused *notStartedError
	var script *exitError // of the injection
	var e *Error
	return errors.As(err, &refused) || errors.As(err, &script) || errors.As(err, &e) && e.proof
}

// errClosing answers a call that waits when the runner closes: a stop of Knoll or a change of its settings.
var errClosing = errorf(model.ErrUnavailable, "The node changes its settings or stops. The den continues as it is.")

// closing returns errClosing for an error that comes while the runner closes: err then names only a
// canceled call or a closed store.
func (r *Runner) closing(err error) error {
	if err != nil && r.ctx.Err() != nil {
		return errClosing
	}
	return err
}

// untilClose returns a ctx that also ends when the runner closes.
func (r *Runner) untilClose(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	return ctx, func() { stop(); cancel() }
}

// startSecrets gets the secrets that launch injects. It refuses a den that has no container to start.
// The wait for the relay ends when the runner closes.
func (r *Runner) startSecrets(ctx context.Context, rec store.Record) ([]model.ResolvedSecret, error) {
	if rec.ContainerID == "" {
		return nil, conflict("den %s has no container; delete it and create it again", rec.Name)
	}
	ctx, cancel := r.untilClose(ctx)
	defer cancel()
	vals, err := r.resolveSecrets(ctx, rec)
	return vals, r.closing(err)
}

// launch starts the container of a den, injects vals and wipes them. ran tells that the container ran
// before the call: then a failed injection does not stop it. A stop or a delete that waits for the lock ends it before
// the start, or ends the injection. When it worked, a restart of the den ended (markRestart). Callers hold the lock of the den.
func (r *Runner) launch(ctx context.Context, be backend.Backend, rec *store.Record, vals []model.ResolvedSecret, ran bool) error {
	err := r.startAndInject(ctx, be, *rec, vals, func() error { return r.startContainer(ctx, be, *rec) })
	var ie *injectError
	switch {
	case errors.As(err, &ie):
		proof := didNotStart(err)
		if !proof && !isEnded(err) { // the container can have ended before the injection
			c, ierr := inspect(ctx, be, rec.ContainerID)
			proof = ierr == nil && !c.Running
		}
		if !ran {
			r.stopWithoutSecrets(ctx, be, rec)
		} else {
			r.reinjectSoon(be, *rec) // the injection removed the secrets that were there
		}
		if isEnded(err) {
			return ie.err
		}
		return &Error{Code: model.ErrUnavailable, Message: fmt.Sprintf("den %s: %v", rec.Name, err), proof: proof}
	case errors.Is(err, backend.ErrNotFound):
		if err := r.setGone(ctx, be, rec); err != nil {
			return err
		}
		return &Error{Code: model.ErrConflict, Message: fmt.Sprintf("den %s: %s; delete it and create it again", rec.Name, msgContainerGone), proof: true}
	case err == nil && !ran:
		_ = r.markRestart(ctx, rec, "") // else the sweep does it
	}
	return err
}

// startContainer starts the container of rec. When ctx ends, the engine can still finish the call. So the call goes on in
// the background, and the next start or stop of the den looks at it (containerNow). When the call ends without an answer to
// the caller of the start, and the container runs, the den gets its secrets in the background.
func (r *Runner) startContainer(ctx context.Context, be backend.Backend, rec store.Record) error {
	call, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ended := make(chan struct{})
	r.denLock(rec.ID).setOpen(ended)
	var err error
	result := func() error {
		switch {
		case errors.Is(err, backend.ErrUnavailable): // no answer: the engine can have started it
			r.reinjectSoon(be, rec)
			r.sweepSecretsSoon(be, rec)
		case err != nil && !errors.Is(err, backend.ErrNotFound):
			return &notStartedError{err}
		}
		return err
	}
	go func() {
		defer close(ended)
		defer cancel()
		err = be.Start(call, rec.ContainerID)
	}()
	select {
	case <-ended:
		return result()
	case <-ctx.Done():
	}
	select {
	case <-ended:
		return result()
	default:
	}
	if done, ok := r.track(); ok {
		stop := context.AfterFunc(r.ctx, cancel)
		go func() {
			defer done()
			<-ended
			stop()
			if result() == nil {
				r.reinjectSoon(be, rec)
				r.sweepSecretsSoon(be, rec)
			}
		}()
	} else {
		cancel()
	}
	return ctx.Err()
}

// stopWithoutSecrets stops a container that Knoll started and that did not get its secrets: it must not run without them.
// When this fails, the background injection puts them in.
func (r *Runner) stopWithoutSecrets(ctx context.Context, be backend.Backend, rec *store.Record) {
	_ = r.markRestart(ctx, rec, restartAny) // this stop is no end of the den
	l := r.denLock(rec.ID)
	l.setStep("stops its container")
	defer l.setStep("")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*stopGrace)
	defer cancel()
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	if err := be.Stop(ctx, rec.ContainerID, stopGrace); err != nil {
		r.log.Warn("stop a container that did not get its secrets", "den", rec.ID, "err", err)
		r.reinjectSoon(be, *rec)
	}
}

// setGone stores that the container of rec was removed, after the proof (see provenGone). Without the proof the
// record stays as it is.
func (r *Runner) setGone(ctx context.Context, be backend.Backend, rec *store.Record) error {
	if err := r.provenGone(ctx, be, *rec); err != nil {
		return err
	}
	rec.State, rec.Error = model.StateError, msgContainerGone
	_ = r.store.SetState(ctx, rec.ID, rec.State, rec.Error)
	return nil
}

// becomeReady waits until a den is ready and stores the result. A wait that ends with ctx, with the runner, or because of
// a stop or a delete stores nothing. After an error, the state running tells that the den is ready but the store refused
// it. Callers hold the lock of the den.
func (r *Runner) becomeReady(ctx context.Context, be backend.Backend, rec *store.Record) error {
	ctx, cancel := r.untilClose(ctx)
	defer cancel()
	ctx, end := r.denLock(rec.ID).untilStop(ctx)
	defer end()
	if err := endedBy(ctx); err != nil {
		return err
	}
	if err := r.waitReady(ctx, be, *rec); err != nil {
		if by := endedBy(ctx); by != nil {
			return by
		}
		if isSilent(err) {
			return err // nothing is stored: the engine gives the state later
		}
		if errors.Is(err, backend.ErrNotFound) {
			if gerr := r.provenGone(ctx, be, *rec); gerr != nil {
				return r.closing(gerr)
			}
		}
		if ctx.Err() == nil {
			rec.State, rec.Error = model.StateError, err.Error()
			_ = r.store.SetState(r.ctx, rec.ID, rec.State, rec.Error)
		}
		return r.closing(&Error{Code: model.ErrUnavailable, Message: fmt.Sprintf("den %s did not become ready: %v", rec.Name, err), proof: didNotStart(err)})
	}
	rec.State, rec.Error = model.StateRunning, ""
	if err := r.store.SetState(ctx, rec.ID, rec.State, ""); err != nil {
		if by := endedBy(ctx); by != nil {
			return by
		}
		return r.closing(err)
	}
	if now, err := r.store.Get(ctx, rec.ID); err == nil {
		rec.DeleteOnStop = now.DeleteOnStop // the user can turn it off during the wait
	}
	r.touch(rec.ID)
	r.kickEntrances(rec.ID)
	return nil
}

// stoppable refuses a stop that Stop refuses later, before it ends a start or a restart.
func (r *Runner) stoppable(ctx context.Context, id string) error {
	rec, err := r.saved(ctx, id)
	if err != nil {
		return err
	}
	if rec.State == model.StateCreating {
		return conflict("den %s is still being created", rec.Name)
	}
	_, err = r.denBackend(ctx, rec)
	return err
}

// Stop stops a den. Its files stay until Delete. A den with
// DeleteOnStop is deleted: the answer has Deleted set. It ends a start or a restart of the den.
func (r *Runner) Stop(ctx context.Context, id string) (_ model.Den, err error) {
	rec, err := r.changeable(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	name := rec.Name
	unlock, ended, err := r.lockToStop(ctx, rec, "stop", stopWait, func() error { return r.stoppable(ctx, id) })
	defer func() { err = callerLeft("stop", name, ended, err) }()
	if err != nil {
		return model.Den{}, err
	}
	defer unlock()
	rec, err = r.get(ctx, id)
	if err != nil {
		return rec.Den, err
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec.Den, err
	}
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	defer func() { err = silentCause(ctx, err) }()
	if rec.State == model.StateCreating {
		return rec.Den, conflict("den %s is still being created", rec.Name)
	}
	runs := true
	// A canceled start or restart can leave the container running, or still start it.
	if rec.State == model.StateStopped || r.denLock(id).startOpen() != nil {
		c, err := r.containerNow(ctx, be, rec)
		if err != nil {
			return rec.Den, err
		}
		runs = c.Running || rec.State != model.StateStopped // the stop also saves the state
	}
	if err := r.markRestart(ctx, &rec, ""); err != nil { // the user stops the den now
		return rec.Den, err
	}
	var gone error // the container is gone
	if runs {
		step := func(_ string, call func() error) error { return call() }
		if gone = r.stop(ctx, be, &rec, step); gone != nil && (!rec.DeleteOnStop || rec.State != model.StateError) {
			return rec.Den, gone
		}
	}
	if rec.DeleteOnStop {
		// The stop event of the call tells that it deleted the den (Deleted).
		kept, err := r.deleteStopped(ctx, be, rec, "", false)
		if err != nil {
			return rec.Den, err
		}
		if kept {
			rec.DeleteOnStop = false
			return rec.Den, gone
		}
		rec.State, rec.Deleted = model.StateStopped, true
	}
	return rec.Den, nil
}

// stop stops the container of a den and sets rec.State. A container that is gone sets the error state. step runs the
// engine call that stops it (denLock.step for a restart). Callers hold the lock of the den.
func (r *Runner) stop(ctx context.Context, be backend.Backend, rec *store.Record, step func(what string, call func() error) error) error {
	if rec.ContainerID == "" {
		return conflict("den %s has no container", rec.Name)
	}
	id := rec.ID
	r.closePortConns(id, 0, "", "", ReasonStopped)
	r.entrancesDenStopped(id)
	r.stopRecordings(id, model.StopDenStopped)
	sweep, cancel := context.WithTimeout(ctx, secretSweepLimit)
	r.sweepSecretFiles(sweep, be, *rec, true)
	cancel()
	if err := step("stops its container", func() error { return be.Stop(ctx, rec.ContainerID, stopGrace) }); err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			if err := r.setGone(ctx, be, rec); err != nil {
				return err
			}
			return conflict("den %s: %s", rec.Name, msgContainerGone)
		}
		return err
	}
	rec.State, rec.Error, rec.RestartNeeded = model.StateStopped, "", ""
	return r.store.SetState(ctx, id, rec.State, "")
}

// Restart stops a den whose container runs (also in the state error) and starts it again, as one
// action: a den with DeleteOnStop stays. It gets the secrets first: without them it changes nothing.
// From the stop to the injection, a cancel of ctx has no effect and Close waits, so that the den does
// not stay stopped. A stop or a delete ends it between two steps, see denLock. Only an answer of the engine that the den did
// not start again deletes a den with DeleteOnStop, see markRestart.
func (r *Runner) Restart(ctx context.Context, id string) (_ model.Den, err error) {
	rec, err := r.changeable(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	l := r.denLock(id)
	early, endEarly := l.untilStop(ctx)
	defer endEarly()
	name := rec.Name
	defer func() { err = r.endedCall(ctx, "restart", id, name, early, err) }()
	unlock, err := r.lockFor(early, id)
	if err != nil {
		return model.Den{}, err
	}
	defer unlock()
	rec, err = r.get(early, id)
	if err != nil {
		return rec.Den, r.closing(err)
	}
	be, err := r.denBackend(early, rec)
	if err != nil {
		return rec.Den, r.closing(err)
	}
	if rec.State == model.StateCreating {
		return rec.Den, conflict("den %s is still being created", rec.Name)
	}
	c, err := r.containerNow(early, be, rec)
	if err != nil {
		return rec.Den, r.closing(err)
	}

	vals, err := r.startSecrets(early, rec)
	defer wipeSecrets(vals)
	if by := endedBy(early); by != nil {
		return rec.Den, by
	}
	endEarly()
	if err != nil {
		return r.notRestarted(ctx, be, rec, err, !c.Running)
	}

	done, ok := r.track()
	if !ok {
		return rec.Den, errClosing
	}
	mark := func() error { return r.markRestart(ctx, &rec, startOf(c)) }
	state, msg := rec.State, rec.Error
	if !c.Running {
		if err := mark(); err != nil {
			done()
			return rec.Den, err
		}
	} else {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartStopLimit)
		stopCtx, end := r.whileAnswers(stopCtx, be)
		// The mark comes directly before the call: a restart that a stop ends before that leaves none.
		err := silentCause(stopCtx, r.stop(stopCtx, be, &rec, func(what string, call func() error) error {
			return l.step(what, func() error {
				if err := mark(); err != nil {
					return err
				}
				return call()
			})
		}))
		end()
		cancel()
		if err != nil {
			done()
			return rec.Den, err
		}
	}
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartStartLimit)
	defer cancel()
	startCtx, end := r.whileAnswers(startCtx, be)
	defer end()
	err = silentCause(startCtx, r.launch(startCtx, be, &rec, vals, false))
	proven := didNotStart(err) && startCtx.Err() == nil
	if proven && r.markRestart(ctx, &rec, "") != nil {
		proven = false // the mark is still there
	}
	keep := state == model.StateError && !isEnded(err) // until the den is ready, also when the wait ends early
	if err != nil && !isEngineOther(err) && !isSilent(err) && !isEnded(err) {
		keep, state, msg = rec.DeleteOnStop, model.StateError, msgNotRestarted+err.Error()
		if keep && !proven {
			msg += msgStays
			if c.ID == "" {
				msg += " Its container is gone. Delete the den and create it again."
			} else {
				msg += " Start it, keep it, or delete it."
			}
			err = errorf(model.ErrUnavailable, "den %s: %s", rec.Name, msg)
		}
	}
	if keep {
		rec.State, rec.Error = state, msg
		_ = r.store.SetState(context.WithoutCancel(ctx), id, state, msg)
	}
	done()
	if err != nil {
		return r.notRestarted(startCtx, be, rec, err, proven)
	}

	if err := r.becomeReady(ctx, be, &rec); err != nil {
		return r.notRestarted(ctx, be, rec, err, didNotStart(err))
	}
	return rec.Den, nil
}

const (
	msgNotRestarted = "it did not start again: "
	msgStays        = ". Knoll does not know if the den starts, so the den and its files stay."
)

// notRestarted ends a restart whose den does not run again because of err: a den with DeleteOnStop is
// deleted when the engine proved it (proven). It stays when the step only ended early, with its context or with the runner.
func (r *Runner) notRestarted(step context.Context, be backend.Backend, rec store.Record, err error, proven bool) (model.Den, error) {
	if !rec.DeleteOnStop || !proven || step.Err() != nil || r.ctx.Err() != nil {
		return rec.Den, err
	}
	kept, derr := r.deleteStopped(step, be, rec, msgNotRestarted+err.Error(), true)
	if derr != nil {
		return rec.Den, errors.Join(err, derr)
	}
	if kept {
		return rec.Den, err
	}
	return rec.Den, r.notFoundGone(step, rec.ID)
}

// Update changes the settings of a den (PATCH /api/v1/dens/{id}).
// DeleteOnStop can be turned on only while the den runs: a stopped
// den would be deleted at once. changed tells whether a setting changed. A call that changes nothing still sets the restart
// policy of the container: an earlier change can have ended between the engine and knoll.db.
func (r *Runner) Update(ctx context.Context, id string, req model.UpdateDenRequest) (b model.Den, changed bool, err error) {
	on := req.DeleteOnStop != nil && *req.DeleteOnStop
	rec, err := r.saved(ctx, id)
	if err != nil {
		return rec.Den, false, err
	}
	offs := r.denLock(id).offCount()
	// A clone job that copies the den holds its lock; it must not see it become temporary.
	if on {
		if err := r.notSnapshotting(id, true); err != nil {
			return model.Den{}, false, err
		}
	}
	if err := r.refuseSilent(ctx, id); err != nil {
		return model.Den{}, false, err
	}
	if req.DeleteOnStop != nil && !on {
		return r.keep(ctx, rec)
	}
	if on {
		unlock, err := r.lockFor(ctx, id)
		if err != nil {
			return model.Den{}, false, err
		}
		defer unlock()
	}
	if rec, err = r.get(ctx, id); err != nil {
		return rec.Den, false, err
	}
	if rec.EngineOther {
		return rec.Den, false, engineOther(rec)
	}
	if !on || rec.DeleteOnStop && rec.State != model.StateRunning {
		return rec.Den, false, nil
	}
	if rec.State != model.StateRunning {
		return rec.Den, false, conflict("den %s is %s: turn on Delete when stopped only while it runs, else it is deleted at once. Start it first, or delete it", rec.Name, rec.State)
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec.Den, false, err
	}
	if changed, err = r.setDeleteOnStop(ctx, be, rec, true, offs); err != nil {
		return rec.Den, false, err
	}
	rec.DeleteOnStop = true
	return rec.Den, changed, nil
}

// keep turns DeleteOnStop of rec off. It works in each state of the den but creating, as long as the engine has the
// container. It does not wait for the lock: a start or a restart holds it for some minutes, and a restart that does not work
// deletes the den. It also does not sync the den first, because this can delete it.
func (r *Runner) keep(ctx context.Context, rec store.Record) (_ model.Den, changed bool, err error) {
	switch none := rec.ContainerID == ""; {
	case !rec.DeleteOnStop && (none || rec.State == model.StateCreating): // it is off, and no change of it can run
		now, err := r.get(ctx, rec.ID)
		return now.Den, false, err
	case rec.State == model.StateCreating:
		return rec.Den, false, conflict("den %s is still being created. Wait until it runs", rec.Name)
	case none:
		return rec.Den, false, conflict("den %s has no container", rec.Name)
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec.Den, false, err
	}
	if changed, err = r.setDeleteOnStop(ctx, be, rec, false, 0); err != nil {
		return rec.Den, false, err
	}
	rec.DeleteOnStop = false
	if now, err := r.get(ctx, rec.ID); err == nil {
		rec = now
	}
	return rec.Den, changed, nil
}

// setDeleteOnStop changes the setting in the engine and then in knoll.db, also when the caller goes away between them. When
// it turned the setting off without an error, nothing deletes the den because of it any more, see claimDelete.
//
// One change of a den runs at a time, until the engine ends its call: an engine that finishes an old call later would
// undo a newer change. The caller waits at most stopWait for the change before it, and stopWait for its own. offs is
// offCount from the start of a call that turns the setting on: a later off wins.
func (r *Runner) setDeleteOnStop(ctx context.Context, be backend.Backend, rec store.Record, on bool, offs int) (changed bool, err error) {
	l := r.denLock(rec.ID)
	t := time.NewTimer(stopWait)
	defer t.Stop()
	select {
	case l.setting <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	case <-r.ctx.Done():
		return false, errClosing
	case <-t.C:
		return false, conflict("The runtime still runs another change of Delete when stopped of den %s, and did not end it in %s. This call changed nothing. "+
			"Try again later. If the runtime does not end it, restart Knoll on the node, then try again.", rec.Name, stopWait)
	}
	done, ok := r.track()
	if !ok {
		<-l.setting
		return false, errClosing
	}
	var res struct {
		changed bool
		err     error
	}
	var decided atomic.Bool // the change is saved, or its caller got an error: the first one counts
	ended := make(chan struct{})
	go func() {
		defer done()
		defer func() { <-l.setting }()
		defer close(ended)
		call, cancel := r.untilClose(context.WithoutCancel(ctx))
		defer cancel()
		res.changed, res.err = r.changeDeleteOnStop(call, be, rec, on, offs, &decided)
	}()
	wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopWait)
	defer cancel()
	wait, end := r.whileAnswers(wait, be)
	defer end()
	select {
	case <-ended:
		return res.changed, r.closing(res.err)
	case <-wait.Done():
	}
	if !decided.CompareAndSwap(false, true) {
		<-ended
		return res.changed, r.closing(res.err)
	}
	return false, silentCause(wait, errorf(model.ErrUnavailable,
		"The runtime did not change the restart policy of den %s in %s. Delete when stopped stays as it is. Try again.", rec.Name, stopWait))
}

// changeDeleteOnStop is the work of setDeleteOnStop. ctx ends only when the runner closes.
func (r *Runner) changeDeleteOnStop(ctx context.Context, be backend.Backend, rec store.Record, on bool, offs int, decided *atomic.Bool) (changed bool, err error) {
	l := r.denLock(rec.ID)
	if on && l.offCount() != offs {
		return false, conflict("Delete when stopped of den %s was turned off meanwhile. It stays off", rec.Name)
	}
	// The engine must not start a den again that is deleted when it stops.
	if err := be.SetRestart(ctx, rec.ContainerID, !on); err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			if err := r.provenGone(ctx, be, rec); err != nil {
				return false, err
			}
			return false, conflict("den %s: %s", rec.Name, msgContainerGone)
		}
		return false, fmt.Errorf("set the restart policy of the container: %w", err)
	}
	now, err := r.store.Get(context.WithoutCancel(ctx), rec.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, r.notFoundGone(ctx, rec.ID)
	} else if err != nil {
		return false, err
	}
	if !decided.CompareAndSwap(false, true) {
		return false, be.SetRestart(ctx, rec.ContainerID, !now.DeleteOnStop) // nobody knows that the change worked: undo it
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deleting {
		return false, conflict("den %s stopped, and Knoll deletes it now (Delete when stopped)", rec.Name)
	}
	err = r.store.SetDeleteOnStop(context.WithoutCancel(ctx), rec.ID, on)
	if errors.Is(err, store.ErrNotFound) {
		return false, r.notFoundGone(ctx, rec.ID)
	} else if err != nil {
		return false, err
	}
	if !on {
		l.offs++
	}
	r.log.Info("den setting", "den", rec.ID, "name", rec.Name, "delete_on_stop", on)
	return now.DeleteOnStop != on, nil
}

type reachableOnlyKey struct{}

// WithReachableOnly makes Delete fail for a den whose engine does not answer. Without it, Delete then
// forgets the den, and its container comes back as a local den when the engine is back.
func WithReachableOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, reachableOnlyKey{}, true)
}

type deleteCheckKey struct{}

// WithDeleteCheck makes Delete run check directly before it deletes a den. An error keeps the den. Delete holds the
// lock of the den then, so a move cannot take the den after the check. For a den that Knoll still creates, starts or
// restarts, check also runs before Delete ends this work.
func WithDeleteCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, deleteCheckKey{}, check)
}

// DeleteCheck runs the check of WithDeleteCheck, if ctx has one.
func DeleteCheck(ctx context.Context) error {
	if check, ok := ctx.Value(deleteCheckKey{}).(func() error); ok {
		return check()
	}
	return nil
}

// saved returns what knoll.db has of den id, when the caller of ctx can see the den. It asks no engine.
func (r *Runner) saved(ctx context.Context, id string) (store.Record, error) {
	if !model.ValidDenID(id) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	rec, err := r.store.Get(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return rec, r.notFoundGone(ctx, id)
		}
		return rec, err
	}
	if !visible(ctx, rec) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	return rec, nil
}

// deletable returns den id for a delete by the caller of ctx.
func (r *Runner) deletable(ctx context.Context, id string) (store.Record, error) {
	rec, err := r.saved(ctx, id)
	if err != nil {
		return rec, err
	}
	return rec, r.notSnapshotting(id, true)
}

const msgCreationCanceled = "the creation was canceled; delete this den and create it again"

// Delete removes the container of a den and forgets the den. It first cancels a creation in progress, in any
// engine, and it ends a start or a restart. A den elsewhere stays: 409 engine_other.
func (r *Runner) Delete(ctx context.Context, id string) error {
	rec, err := r.deletable(ctx, id)
	if err != nil {
		return err
	}
	if r.refuseSilent(ctx, id) != nil {
		return deleteRefused(rec)
	}
	if r.isCreating(id) {
		if _, err := r.engine(ctx, rec.Engine); isSilent(err) {
			return deleteRefused(rec) // before the creation loses its work
		}
	}
	stopped, err := r.stopCreation(ctx, id)
	if err == nil {
		if err = r.deleteDen(ctx, rec); stopped && err != nil {
			r.saveCanceled(ctx, id)
		}
	}
	return callerLeft("delete", rec.Name, stopped, err)
}

// deleteRefused is the 409 of a delete while the engine of rec is silent.
func deleteRefused(rec store.Record) error { return deleteSilent(rec, "The den stays.") }

func deleteSilent(rec store.Record, what string) error {
	return &Error{Code: model.ErrConflict, Detail: model.DetailEngineNotReady, Engine: rec.Engine, silent: true,
		Message: fmt.Sprintf("den %s runs on the %s runtime, which does not answer. %s Wait until the runtime answers, or start or restart it, then delete the den again. "+
			"To remove the den from Knoll only, without its files, run knoll den rm --forget.", rec.Name, engineName(rec.Engine), what)}
}

// stopCreation cancels a creation of den id and waits for its end. It reports whether there was one.
func (r *Runner) stopCreation(ctx context.Context, id string) (bool, error) {
	r.mu.Lock()
	op := r.creating[id]
	r.mu.Unlock()
	if op == nil {
		return false, nil
	}
	// Also here: a den that stays must not lose its creation.
	if err := DeleteCheck(ctx); err != nil {
		return false, err
	}
	op.cancel()
	select {
	case <-op.done:
	case <-ctx.Done():
		if done, ok := r.track(); ok {
			go func() {
				defer done()
				<-op.done
				r.saveCanceled(ctx, id)
			}()
		}
		return true, ctx.Err()
	}
	return true, nil
}

// saveCanceled stores that nothing creates den id any more. A creation that ended before the cancel saved its state.
func (r *Runner) saveCanceled(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)
	if rec, err := r.store.Get(ctx, id); err == nil && rec.State == model.StateCreating {
		if err := r.store.SetState(ctx, id, model.StateError, msgCreationCanceled); err != nil {
			r.log.Warn("store the end of a creation", "den", id, "err", err)
		}
	}
}

// refuseDelete refuses a delete that deleteDen refuses later, before it ends a start or a restart.
func (r *Runner) refuseDelete(ctx context.Context, rec store.Record) error {
	if err := DeleteCheck(ctx); err != nil {
		return err
	}
	acts := r.actsOn(rec.Engine)
	if _, err := r.engineBackendNow(ctx, rec.Engine); err != nil {
		if ctx.Value(reachableOnlyKey{}) != nil {
			return err
		}
		return r.mayForget(ctx, rec, err, false, acts || r.actsOn(rec.Engine))
	}
	_, err := r.denBackend(ctx, rec)
	return err
}

func (r *Runner) deleteDen(ctx context.Context, rec store.Record) (err error) {
	limit := stopWait
	if ctx.Value(reachableOnlyKey{}) != nil {
		limit = 0 // the delete of a removed link waits as long as it must
	}
	name := rec.Name
	unlock, ended, err := r.lockToStop(ctx, rec, "delete", limit, func() error { return r.refuseDelete(ctx, rec) })
	defer func() { err = callerLeft("delete", name, ended, err) }()
	if err != nil {
		return err
	}
	defer unlock()
	acts := r.actsOn(rec.Engine) // also before the look: the job can end after it
	be, eerr := r.engineBackendNow(ctx, rec.Engine)
	// The end of a creation and the first look at an engine change the record.
	rec, err = r.store.Get(ctx, rec.ID)
	switch {
	case errors.Is(err, store.ErrNotFound): // the end of the creation removed the den and its container
		return nil
	case err != nil:
		return err
	case !visible(ctx, rec): // a move came first
		return notFound("no den %q on this node", rec.ID)
	case eerr != nil && ctx.Value(reachableOnlyKey{}) != nil:
		return eerr
	}
	if err := DeleteCheck(ctx); err != nil {
		return err
	}
	if eerr != nil {
		return r.forgetUnreachable(ctx, rec, eerr, false, acts || r.actsOn(rec.Engine))
	}
	if err := r.remove(ctx, be, rec); isSilent(err) {
		return deleteSilent(rec, "Knoll does not know if the runtime deleted the den, so the entry of the den stays.")
	} else if err != nil {
		return err
	}
	return nil
}

// remove deletes the containers, volumes, ports and entrances of a den
// and forgets it. Every delete ends here, so it makes the last check: a den
// elsewhere stays as it is (engine_other). Callers hold the lock of the den.
func (r *Runner) remove(ctx context.Context, be backend.Backend, rec store.Record) (err error) {
	id := rec.ID
	conts, err := listDens(ctx, be, r.denLabels(id))
	if err != nil {
		return err
	}
	if len(conts) == 0 {
		if err := r.provenGone(ctx, be, rec); err != nil {
			return err
		}
	}
	_ = r.markRestart(ctx, &rec, "") // this engine has the den, and the delete starts: the sweep ends one that fails
	// From here a canceled call does not leave half a den, and the call can log what it did.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeLimit)
	defer cancel()
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	defer func() { err = silentCause(ctx, err) }()
	r.stopRecordings(id, model.StopDenStopped)
	missed := false
	for _, c := range conts {
		err := be.Remove(ctx, c.ID)
		if errors.Is(err, backend.ErrNotFound) {
			missed = true
		} else if err != nil {
			return fmt.Errorf("remove container: %w", err)
		}
	}
	if missed {
		if err := r.provenGone(ctx, be, rec); err != nil {
			return err
		}
	}
	if err := be.RemoveVolumes(ctx, r.volumeLabels(id)); err != nil {
		return err
	}
	// Another engine at the same endpoint has no such volume and says nothing. Then the record stays for the next delete.
	if identity := homeIdentity(rec); identity != "" {
		if info, err := ask(ctx, readLimit, be.Info); err != nil {
			return err
		} else if info.Identity != identity {
			return engineOther(rec)
		}
	}
	if rec.ContainerImage != "" {
		removeImage(ctx, r, be, rec.ContainerImage)
	}
	r.closePortConns(id, 0, "", "", ReasonStopped)
	if err := r.deleteRecord(ctx, rec, len(conts) > 0); err != nil {
		return err
	}
	r.entrancesDenDeleted(id)
	r.mu.Lock()
	delete(r.locks, id)
	r.mu.Unlock()
	r.forget(id)
	r.act.MarkDeleted(id)
	r.log.Info("deleted den", "den", id, "name", rec.Name)
	return nil
}

// execDefaults fills the user and working directory of knoll images.
func execDefaults(rec store.Record, user, workdir string) (string, string) {
	if rec.Managed {
		if user == "" {
			user = knollUser
		}
		if workdir == "" && (user == knollUser || user == "1000") {
			workdir = knollHome
		}
	}
	return user, workdir
}

// Exec runs a command in a running den and collects its output.
func (r *Runner) Exec(ctx context.Context, id string, req model.ExecRequest) (model.ExecResult, error) {
	var res model.ExecResult
	if (len(req.Cmd) == 0) == (req.Shell == "") {
		return res, badRequest("set exactly one of cmd or shell")
	}
	if req.TimeoutSec < 0 || time.Duration(req.TimeoutSec)*time.Second > maxExecTimeout {
		return res, badRequest("timeout_sec must be between 0 and %d", int(maxExecTimeout/time.Second))
	}
	if err := validateEnv(req.Env); err != nil {
		return res, err
	}
	if req.Workdir != "" && !path.IsAbs(req.Workdir) {
		return res, badRequest("workdir must be an absolute path")
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return res, err
	}
	cmd := req.Cmd
	if req.Shell != "" {
		cmd = []string{"/bin/bash", "-lc", req.Shell}
	}
	timeout := defaultExecTimeout
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	user, workdir := execDefaults(rec, req.User, req.Workdir)
	stdout, stderr := &capped{max: maxExecOutput}, &capped{max: maxExecOutput}
	opts := backend.ExecOptions{
		Cmd: cmd, User: user, Workdir: workdir, Env: req.Env, Stdout: stdout, Stderr: stderr, Timeout: timeout,
	}
	if req.Stdin != "" {
		opts.Stdin = strings.NewReader(req.Stdin)
	}
	r.touch(rec.ID)
	start := time.Now()
	br, err := be.Exec(ctx, rec.ContainerID, opts)
	if err != nil {
		return res, err
	}
	res.ExitCode, res.TimedOut = br.ExitCode, br.TimedOut
	res.Stdout, res.Stderr = stdout.String(), stderr.String()
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// capped keeps the first max bytes written to it.
type capped struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room < len(p) {
		c.truncated = true
		c.buf.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *capped) String() string {
	s := strings.ToValidUTF8(c.buf.String(), "\uFFFD")
	if c.truncated {
		s += fmt.Sprintf("\n[knoll: output truncated at %d MiB]", c.max>>20)
	}
	return s
}

const screenshotScript = `f=$(mktemp --suffix=.png) || exit 1
scrot -o -z "$f" >/dev/null 2>&1 || scrot -o "$f" || { rm -f "$f"; exit 1; }
cat "$f"; rc=$?; rm -f "$f"; exit $rc`

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// Screenshot returns a PNG of the den display.
func (r *Runner) Screenshot(ctx context.Context, id string) ([]byte, error) {
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return nil, err
	}
	var out, errb bytes.Buffer
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
		Cmd: []string{"/bin/sh", "-c", screenshotScript}, User: r.displayUser(rec),
		Env: map[string]string{"DISPLAY": ":1"}, Stdout: &out, Stderr: &errb, Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 || !bytes.HasPrefix(out.Bytes(), pngMagic) {
		return nil, errorf(model.ErrInternal, "screenshot failed (exit %d): %s", res.ExitCode, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

func (r *Runner) displayUser(rec store.Record) string {
	if rec.Managed {
		return knollUser
	}
	return ""
}

// Input drives the den display with xdotool. Cancel ctx to stop typing at once.
func (r *Runner) Input(ctx context.Context, id string, req model.InputRequest) (model.InputResult, error) {
	return r.input(ctx, id, req, false)
}

// input is Input. secret: the text is a secret, so its characters leave the keymap before input returns. The caller has the
// lock of lockInput then.
func (r *Runner) input(ctx context.Context, id string, req model.InputRequest, secret bool) (model.InputResult, error) {
	var out model.InputResult
	rec, err := r.get(ctx, id)
	if err != nil {
		return out, err
	}
	if rec.Kind != model.KindDesktop {
		return out, conflict("den %s is a %s den without a display", rec.Name, rec.Kind)
	}
	typing, err := req.ResolveTyping()
	if err != nil {
		return out, badRequest("%s", err)
	}
	cmd, err := inputCmd(req, rec.Display)
	if err != nil {
		return out, err
	}
	motion, err := req.ResolveMotion()
	if err != nil {
		return out, badRequest("%s", err)
	}
	if motion.Mode != model.MotionInstant {
		return r.motionInput(ctx, id, req, motion)
	}
	keyCost := keyCostRunc
	if rec.Isolation == model.RuntimeRunsc {
		keyCost = keyCostRunsc
	}
	run := typingRun{cmd: cmd}
	if req.Action == model.InputType || req.Action == model.InputKey {
		if run, err = planTyping(req, typing, cmd, keyCost, secret, nil); err != nil {
			return out, err
		}
		out.Keys, out.Mode = run.keys, typing.Mode
		if !secret {
			unlock, err := r.lockInput(ctx, id)
			if err != nil {
				return out, err
			}
			defer unlock()
		}
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return out, err
	}
	r.touch(rec.ID)
	start := time.Now()
	missing, err := r.runInput(ctx, rec, be, req, run, secret, start, &out)
	if err != nil || len(missing) == 0 {
		return out, err
	}
	if ctx.Err() != nil {
		return out, fmt.Errorf("input stopped before the first key: %w", ctx.Err())
	}
	// Nothing was typed. The second exec puts the missing characters in the keymap.
	if run, err = planTyping(req, typing, cmd, keyCost, secret, missing); err != nil {
		return out, err
	}
	_, err = r.runInput(ctx, rec, be, req, run, secret, start, &out)
	return out, err
}

// runInput runs the exec of an input action. missing are the ASCII characters that the keymap does not have. Then
// nothing was typed.
func (r *Runner) runInput(ctx context.Context, rec store.Record, be backend.Backend, req model.InputRequest, run typingRun, secret bool,
	start time.Time, out *model.InputResult) (missing []string, err error) {
	stopScript := stopInputScript
	keyboard := req.Action == model.InputType || req.Action == model.InputKey
	if keyboard {
		stopScript += "; " + releaseKeysScript
	}
	timeout := inputTimeout(run.took)
	marker := randomHex(8)
	opts := backend.ExecOptions{
		Cmd: run.cmd, User: r.displayUser(rec), Timeout: timeout,
		Env: map[string]string{"DISPLAY": ":1", "KNOLL_INPUT": marker},
	}
	errb := newInputErrors(len(run.ascii) > 0)
	sent := lineCounter{lines: make(chan struct{}, 4)}
	opts.Stderr = errb
	typed := func() string { return "unknown" }
	if run.counts {
		opts.Stdout = &sent
		typed = func() string { return strconv.FormatInt(sent.n.Load(), 10) }
	}
	// The exec outlives a cancel until the stop exec kills it, so sent counts every key.
	execCtx, cancelExec := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelExec()
	type execEnd struct {
		res backend.ExecResult
		err error
	}
	done := make(chan execEnd, 1)
	fed := make(chan struct{})
	feedCtx, endFeed := context.WithCancel(ctx)
	defer endFeed()
	stdin, keys := io.Pipe()
	if run.stdin != "" {
		opts.Stdin = stdin
		go func() {
			defer close(fed)
			missing = feedKeys(feedCtx, keys, run, errb.keymap, sent.lines)
		}()
	} else {
		close(fed)
	}
	go func() {
		res, err := be.Exec(execCtx, rec.ContainerID, opts)
		endFeed()
		_ = stdin.CloseWithError(io.ErrClosedPipe) // unblocks a pending write
		<-fed
		done <- execEnd{res, err}
	}()
	var end execEnd
	ended, canceled := false, false
	select {
	case end = <-done:
		ended = true
	case <-ctx.Done():
		canceled = true
	case <-errb.full:
	}
	noKeymap := !canceled && errb.isFull()
	out.DurationMS = time.Since(start).Milliseconds()
	res := end.res
	err = end.err
	// The clock of the den can be a little ahead: then the exec ends with this code before TimedOut is set.
	timedOut := res.TimedOut || res.ExitCode == exitTimeout
	refused := ended && len(missing) > 0 || run.keyCodes && res.ExitCode >= exitNoPython && res.ExitCode <= exitFewKeyCodes
	if canceled || noKeymap || timedOut || keyboard && !refused && (err != nil || res.ExitCode != 0) {
		_ = keys.Close() // a command that starts after the stop script gets no keys
		stopCtx, cancel := context.WithTimeout(execCtx, 10*time.Second)
		_, kerr := be.Exec(stopCtx, rec.ContainerID, backend.ExecOptions{
			Cmd: []string{"/bin/sh", "-c", stopScript, marker}, User: opts.User, Env: map[string]string{"DISPLAY": ":1"},
		})
		cancel()
		if !ended {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				cancelExec()
				<-done
			}
		}
		log := r.log.With("den", rec.Name, "action", req.Action, "mode", out.Mode)
		if !secret {
			log = log.With("keys", out.Keys, "keys_sent", typed())
		}
		log.Info("input stopped", "after", time.Since(start).Round(time.Millisecond), "stop_err", kerr)
	}
	if canceled {
		return nil, fmt.Errorf("input stopped after %s of %d keys: %w", typed(), out.Keys, ctx.Err())
	}
	if noKeymap {
		return nil, errorf(model.ErrInternal, "the node cannot read the keymap of the den: it is longer than %d MiB. Nothing was typed.", maxInputErrors>>20)
	}
	if timedOut {
		return nil, errorf(model.ErrUnavailable, "xdotool timed out after %s; keys sent: %s of %d", timeout, typed(), out.Keys)
	}
	if err != nil || len(missing) > 0 {
		return missing, err
	}
	if res.ExitCode != 0 {
		msg := errb.message()
		if run.keyCodes {
			if err := typeKeysError(res.ExitCode, msg, out.Keys, secret); err != nil {
				return nil, err
			}
		}
		if strings.Contains(msg, "Invalid") || strings.Contains(msg, "(symbol) No such key") {
			return nil, badRequest("xdotool: %s", msg)
		}
		return nil, errorf(model.ErrInternal, "xdotool exit %d: %s", res.ExitCode, msg)
	}
	return nil, nil
}

// Terminal opens a login shell on a pseudo terminal in a running den.
func (r *Runner) Terminal(ctx context.Context, id string, cols, rows int) (backend.PTY, error) {
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return nil, err
	}
	opts := backend.PTYOptions{Cols: cols, Rows: rows, Env: map[string]string{"TERM": "xterm-256color"}, GVisor: rec.Isolation == model.RuntimeRunsc}
	if rec.Managed {
		opts.User, opts.Workdir = knollUser, knollHome
		opts.Env["USER"], opts.Env["LOGNAME"] = knollUser, knollUser
	}
	pty, err := be.PTY(ctx, rec.ContainerID, opts)
	if err != nil {
		return nil, err
	}
	r.touch(rec.ID)
	end, ok := r.sessions.Add(rec.ID, pty)
	if !ok {
		_ = pty.Close()
		return nil, ErrClosed
	}
	return activePTY{PTY: pty, touch: func() { r.touch(rec.ID) }, end: end}, nil
}

// DialVNC connects to the VNC server of a running desktop den. The
// connection counts in the VNC clients of the den until it closes.
func (r *Runner) DialVNC(ctx context.Context, id string) (net.Conn, error) {
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return nil, err
	}
	conn, err := be.Dial(ctx, rec.ContainerID, vncPort)
	if err != nil {
		return nil, errorf(model.ErrUnavailable, "VNC of den %s is not reachable: %v", rec.Name, err)
	}
	r.touch(rec.ID)
	return r.openVNC(rec.ID, conn), nil
}

// Logs returns the last tail lines of the den container output.
func (r *Runner) Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) {
	if tail < 0 || tail > maxLogTail {
		return nil, badRequest("tail must be between 0 and %d", maxLogTail)
	}
	if tail == 0 {
		tail = defaultLogTail
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec.ContainerID == "" {
		return io.NopCloser(strings.NewReader("")), nil
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return nil, err
	}
	rc, err := be.Logs(ctx, rec.ContainerID, tail)
	if errors.Is(err, backend.ErrNotFound) {
		return io.NopCloser(strings.NewReader("")), nil
	}
	return rc, err
}
