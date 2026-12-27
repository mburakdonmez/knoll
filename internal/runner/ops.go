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
	settingLimit      = time.Minute      // the change of the restart policy of a container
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
	runs, err := r.containerRuns(answers, be, rec)
	if err != nil {
		return rec.Den, silentCause(answers, err)
	}
	if rec.DeleteOnStop && !runs {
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
	if err = r.launch(ctx, be, &rec, vals, runs); err == nil {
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

// containerRuns asks the engine whether the container of a den runs. False when it is proven to be gone, or when the den
// never had one. It first waits for the end of a start call that Knoll gave up. Callers hold the lock of the den.
func (r *Runner) containerRuns(ctx context.Context, be backend.Backend, rec store.Record) (bool, error) {
	if rec.ContainerID == "" {
		return false, nil
	}
	if l := r.denLock(rec.ID); l.startOpen() {
		wait, end := r.whileAnswers(ctx, be)
		err := silentCause(wait, l.startEnds(wait))
		end()
		if err != nil {
			return false, err
		}
	}
	c, err := inspect(ctx, be, rec.ContainerID)
	if errors.Is(err, backend.ErrNotFound) {
		return false, r.provenGone(ctx, be, rec)
	}
	if err != nil {
		return false, fmt.Errorf("inspect container: %w", err)
	}
	return c.Running, nil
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
// the start, or ends the injection. Callers hold the lock of the den.
func (r *Runner) launch(ctx context.Context, be backend.Backend, rec *store.Record, vals []model.ResolvedSecret, ran bool) error {
	err := r.startAndInject(ctx, be, *rec, vals, func() error { return r.startContainer(ctx, be, *rec) })
	var ie *injectError
	switch {
	case errors.As(err, &ie):
		if !ran {
			r.stopWithoutSecrets(ctx, be, *rec)
		} else {
			r.reinjectSoon(be, *rec) // the injection removed the secrets that were there
		}
		if isEnded(err) {
			return ie.err
		}
		return errorf(model.ErrUnavailable, "den %s: %v", rec.Name, err)
	case errors.Is(err, backend.ErrNotFound):
		if err := r.setGone(ctx, be, rec); err != nil {
			return err
		}
		return conflict("den %s: %s; delete it and create it again", rec.Name, msgContainerGone)
	}
	return err
}

// startContainer starts the container of rec. When ctx ends, the engine can still finish the call. So the call goes on in
// the background, and the next start or stop of the den waits for its end (startEnds). At its end, the den gets its secrets.
func (r *Runner) startContainer(ctx context.Context, be backend.Backend, rec store.Record) error {
	l := r.denLock(rec.ID)
	if err := l.startEnds(ctx); err != nil {
		return err
	}
	call, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ended := make(chan struct{})
	l.mu.Lock()
	l.open = ended
	l.mu.Unlock()
	var err error
	go func() {
		defer close(ended)
		defer cancel()
		err = be.Start(call, rec.ContainerID)
	}()
	select {
	case <-ended:
		return err
	case <-ctx.Done():
	}
	select {
	case <-ended:
		return err
	default:
	}
	if done, ok := r.track(); ok {
		stop := context.AfterFunc(r.ctx, cancel)
		go func() {
			defer done()
			<-ended
			stop()
			if err == nil {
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
func (r *Runner) stopWithoutSecrets(ctx context.Context, be backend.Backend, rec store.Record) {
	l := r.denLock(rec.ID)
	l.setStep("stops its container")
	defer l.setStep("")
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*stopGrace)
	defer cancel()
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	if err := be.Stop(ctx, rec.ContainerID, stopGrace); err != nil {
		r.log.Warn("stop a container that did not get its secrets", "den", rec.ID, "err", err)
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
		return r.closing(errorf(model.ErrUnavailable, "den %s did not become ready: %v", rec.Name, err))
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
	if err := r.noOpenStart(ctx, rec); err != nil {
		return rec.Den, err
	}
	runs := true
	if rec.State == model.StateStopped { // a canceled start or restart can leave the container running
		if runs, err = r.containerRuns(ctx, be, rec); err != nil {
			return rec.Den, err
		}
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

// noOpenStart waits until the engine ended a start call that Knoll gave up. Without this wait, the container could run
// after the stop.
func (r *Runner) noOpenStart(ctx context.Context, rec store.Record) error {
	wait, cancel := context.WithTimeout(ctx, stopWait)
	defer cancel()
	err := r.denLock(rec.ID).startEnds(wait)
	if err != nil && ctx.Err() == nil {
		return conflict("The runtime still starts the container of den %s, and did not end this in %s. Knoll did not stop the den. Try again.", rec.Name, stopWait)
	}
	return err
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
// not stay stopped. A stop or a delete ends it between two steps, see denLock.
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
	runs, err := r.containerRuns(early, be, rec)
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
		if runs {
			return rec.Den, err
		}
		return r.notRestarted(ctx, be, rec, err)
	}

	done, ok := r.track()
	if !ok {
		return rec.Den, errClosing
	}
	state, msg := rec.State, rec.Error
	if runs {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), restartStopLimit)
		stopCtx, end := r.whileAnswers(stopCtx, be)
		err := silentCause(stopCtx, r.stop(stopCtx, be, &rec, l.step))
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
	keep := state == model.StateError && !isEnded(err) // until the den is ready, also when the wait ends early
	if err != nil && !isEngineOther(err) && !isSilent(err) && !isEnded(err) {
		// A temporary den keeps the reason: when the start call ended and the container does not run, a sweep deletes it.
		keep, state, msg = rec.DeleteOnStop, model.StateError, msgNotRestarted+err.Error()
	}
	if keep {
		rec.State, rec.Error = state, msg
		_ = r.store.SetState(context.WithoutCancel(ctx), id, state, msg)
	}
	done()
	if err != nil {
		return r.notRestarted(startCtx, be, rec, err)
	}

	if err := r.becomeReady(ctx, be, &rec); err != nil {
		if rec.State == model.StateRunning {
			return rec.Den, err // the den is ready: never delete it
		}
		return r.notRestarted(ctx, be, rec, err)
	}
	return rec.Den, nil
}

const msgNotRestarted = "it did not start again: "

// notRestarted ends a restart whose den does not run again because of err: a den with DeleteOnStop is
// deleted. It stays when the step only ended early, with its context or with the runner: then the next
// sweep looks at the container. It also stays when another engine answers now, or none, and when a stop or a delete
// ended the restart: that one deletes it.
func (r *Runner) notRestarted(step context.Context, be backend.Backend, rec store.Record, err error) (model.Den, error) {
	if !rec.DeleteOnStop || step.Err() != nil || r.ctx.Err() != nil || isEngineOther(err) || isSilent(err) || isEnded(err) {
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
// den would be deleted at once. changed tells whether a setting changed.
func (r *Runner) Update(ctx context.Context, id string, req model.UpdateDenRequest) (b model.Den, changed bool, err error) {
	on := req.DeleteOnStop != nil && *req.DeleteOnStop
	rec, err := r.saved(ctx, id)
	if err != nil {
		return rec.Den, false, err
	}
	// A clone job that copies the den holds its lock; it must not see it become temporary.
	if on {
		if err := r.notSnapshotting(id, true); err != nil {
			return model.Den{}, false, err
		}
	}
	if err := r.refuseSilent(ctx, id); err != nil {
		return model.Den{}, false, err
	}
	if req.DeleteOnStop != nil && !on && rec.DeleteOnStop {
		b, err := r.keep(ctx, rec)
		return b, err == nil, err
	}
	if on { // off is off already: nothing to wait for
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
	if !on || rec.DeleteOnStop {
		return rec.Den, false, nil
	}
	if rec.State != model.StateRunning {
		return rec.Den, false, conflict("den %s is %s: turn on Delete when stopped only while it runs, else it is deleted at once. Start it first, or delete it", rec.Name, rec.State)
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec.Den, false, err
	}
	if err := r.setDeleteOnStop(ctx, be, rec, true); err != nil {
		return rec.Den, false, err
	}
	rec.DeleteOnStop = true
	return rec.Den, true, nil
}

// keep turns DeleteOnStop of rec off. It works in each state of the den but creating, as long as the engine has the
// container. It does not wait for the lock: a start or a restart holds it for some minutes, and a restart that does not work
// deletes the den. It also does not sync the den first, because this can delete it.
func (r *Runner) keep(ctx context.Context, rec store.Record) (model.Den, error) {
	switch {
	case rec.State == model.StateCreating:
		return rec.Den, conflict("den %s is still being created. Wait until it runs", rec.Name)
	case rec.ContainerID == "":
		return rec.Den, conflict("den %s has no container", rec.Name)
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return rec.Den, err
	}
	if err := r.setDeleteOnStop(ctx, be, rec, false); err != nil {
		return rec.Den, err
	}
	rec.DeleteOnStop = false
	if now, err := r.get(ctx, rec.ID); err == nil {
		rec = now
	}
	return rec.Den, nil
}

// setDeleteOnStop changes the setting in the engine and then in knoll.db, also when the caller goes away between them. When
// it turned the setting off without an error, nothing deletes the den because of it any more, see claimDelete.
func (r *Runner) setDeleteOnStop(ctx context.Context, be backend.Backend, rec store.Record, on bool) error {
	l := r.denLock(rec.ID)
	select { // two changes at the same time: the engine and knoll.db get the same one last
	case l.setting <- struct{}{}:
		defer func() { <-l.setting }()
	case <-ctx.Done():
		return ctx.Err()
	}
	done, ok := r.track()
	if !ok {
		return errClosing
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settingLimit)
	defer cancel()
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	// The engine must not start a den again that is deleted when it stops.
	if err := silentCause(ctx, be.SetRestart(ctx, rec.ContainerID, !on)); err != nil {
		if errors.Is(err, backend.ErrNotFound) {
			if err := r.provenGone(ctx, be, rec); err != nil {
				return err
			}
			return conflict("den %s: %s", rec.Name, msgContainerGone)
		}
		return fmt.Errorf("set the restart policy of the container: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deleting {
		return conflict("den %s stopped, and Knoll deletes it now (Delete when stopped)", rec.Name)
	}
	err := r.store.SetDeleteOnStop(context.WithoutCancel(ctx), rec.ID, on)
	if errors.Is(err, store.ErrNotFound) {
		return r.notFoundGone(ctx, rec.ID)
	}
	if err == nil {
		r.log.Info("den setting", "den", rec.ID, "name", rec.Name, "delete_on_stop", on)
	}
	return err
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
	if err != nil {
		return err
	}
	err = r.deleteDen(ctx, rec)
	if stopped && err != nil {
		r.saveCanceled(ctx, id)
	}
	return err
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
	stopScript := stopInputScript
	keyboard := req.Action == model.InputType || req.Action == model.InputKey
	if keyboard {
		stopScript += "; " + releaseKeysScript
		if run, err = planTyping(req, typing, cmd, keyCost, secret); err != nil {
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
	timeout := inputTimeout(run.took)
	marker := randomHex(8)
	opts := backend.ExecOptions{
		Cmd: run.cmd, User: r.displayUser(rec), Timeout: timeout,
		Env: map[string]string{"DISPLAY": ":1", "KNOLL_INPUT": marker},
	}
	var errb bytes.Buffer
	var sent lineCounter
	opts.Stderr = &errb
	if run.stdin != "" {
		opts.Stdin = strings.NewReader(run.stdin)
	}
	typed := func() string { return "unknown" }
	if run.counts {
		opts.Stdout = &sent
		typed = func() string { return strconv.FormatInt(sent.n.Load(), 10) }
	}
	start := time.Now()
	// The exec outlives a cancel until the stop exec kills it, so sent counts every key.
	execCtx, cancelExec := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelExec()
	type execEnd struct {
		res backend.ExecResult
		err error
	}
	done := make(chan execEnd, 1)
	go func() {
		res, err := be.Exec(execCtx, rec.ContainerID, opts)
		done <- execEnd{res, err}
	}()
	var end execEnd
	canceled := false
	select {
	case end = <-done:
	case <-ctx.Done():
		canceled = true
	}
	out.DurationMS = time.Since(start).Milliseconds()
	res, err := end.res, end.err
	// The clock of the den can be a little ahead: then the exec ends with this code before TimedOut is set.
	timedOut := res.TimedOut || res.ExitCode == exitTimeout
	refused := run.keyCodes && res.ExitCode >= exitNoPython && res.ExitCode <= exitFewKeyCodes
	if canceled || timedOut || keyboard && !refused && (err != nil || res.ExitCode != 0) {
		stopCtx, cancel := context.WithTimeout(execCtx, 10*time.Second)
		_, kerr := be.Exec(stopCtx, rec.ContainerID, backend.ExecOptions{
			Cmd: []string{"/bin/sh", "-c", stopScript, marker}, User: opts.User, Env: map[string]string{"DISPLAY": ":1"},
		})
		cancel()
		if canceled {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				cancelExec()
				<-done
			}
		}
		r.log.Info("input stopped", "den", rec.Name, "action", req.Action, "mode", out.Mode, "keys", out.Keys,
			"keys_sent", typed(), "after", time.Since(start).Round(time.Millisecond), "stop_err", kerr)
	}
	if canceled {
		return out, fmt.Errorf("input stopped after %s of %d keys: %w", typed(), out.Keys, ctx.Err())
	}
	if timedOut {
		return out, errorf(model.ErrUnavailable, "xdotool timed out after %s; keys sent: %s of %d", timeout, typed(), out.Keys)
	}
	if err != nil {
		return out, err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(errb.String())
		if run.keyCodes {
			if err := typeKeysError(res.ExitCode, msg, out.Keys, secret); err != nil {
				return out, err
			}
		}
		if strings.Contains(msg, "Invalid") || strings.Contains(msg, "(symbol) No such key") {
			return out, badRequest("xdotool: %s", msg)
		}
		return out, errorf(model.ErrInternal, "xdotool exit %d: %s", res.ExitCode, msg)
	}
	return out, nil
}

// Terminal opens a login shell on a pseudo terminal in a running den.
func (r *Runner) Terminal(ctx context.Context, id string, cols, rows int) (backend.PTY, error) {
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return nil, err
	}
	opts := backend.PTYOptions{Cols: cols, Rows: rows, Env: map[string]string{"TERM": "xterm-256color"}}
	opts.Cmd = terminalCmd(rec.Managed, rec.Isolation == model.RuntimeRunsc)
	if rec.Managed {
		opts.User, opts.Workdir = knollUser, knollHome
		opts.Env["USER"], opts.Env["LOGNAME"] = knollUser, knollUser
	}
	pty, err := be.PTY(ctx, rec.ContainerID, opts)
	if err != nil {
		return nil, err
	}
	r.touch(rec.ID)
	return activePTY{PTY: pty, touch: func() { r.touch(rec.ID) }, end: r.addSession(rec.ID, pty)}, nil
}

// terminalCmd is the login shell of a terminal. Under gVisor the engine's
// terminal is a host tty without a /dev/pts name (tty, sudo and ssh need one),
// so util-linux script opens a pty inside the sandbox and forwards resizes.
func terminalCmd(managed, gvisor bool) []string {
	shell := "if [ -x /bin/bash ]; then exec /bin/bash -l; fi; exec /bin/sh -l"
	if managed {
		shell = "exec /bin/bash -l"
	}
	if gvisor {
		shell = "if command -v script >/dev/null 2>&1; then exec script -qfc '" + shell + "' /dev/null; fi; " + shell
	}
	return []string{"/bin/sh", "-c", shell}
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
