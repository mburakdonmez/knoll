package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// recoverClonesSoon runs the recovery of the clone journal in the
// background; a call during a pass runs one more pass after it.
func (r *Runner) recoverClonesSoon() {
	r.mu.Lock()
	if r.cloneRecovering {
		r.cloneRecoverAgain = true
		r.mu.Unlock()
		return
	}
	r.cloneRecovering = true
	r.mu.Unlock()
	done, ok := r.track()
	if !ok {
		r.mu.Lock()
		r.cloneRecovering = false
		r.mu.Unlock()
		return
	}
	go func() {
		defer done()
		for {
			r.recoverClones(r.ctx)
			r.mu.Lock()
			if !r.cloneRecoverAgain || r.closed {
				r.cloneRecovering, r.cloneRecoverAgain = false, false
				r.mu.Unlock()
				return
			}
			r.cloneRecoverAgain = false
			r.mu.Unlock()
		}
	}()
}

// recoverClones ends the journal rows that no job of this process owns: a
// job that a stop of Knoll interrupted. A row whose engine does not
// answer stays for the next pass (after that engine reconciles).
func (r *Runner) recoverClones(ctx context.Context) {
	rows, err := r.store.Clones(ctx)
	if err != nil {
		r.log.Warn("read the clone journal", "err", err)
		return
	}
	for _, row := range rows {
		cloneScanned(row.ID)
		if err := r.recoverUnowned(ctx, row.ID); err != nil {
			r.log.Warn("recover a clone", "clone", row.ID, "direction", row.Direction, "phase", row.Phase, "err", err)
		}
	}
}

// recoverUnowned ends the row of clone id when no one owns it at the decision: a clone can finish or start after the scan.
func (r *Runner) recoverUnowned(ctx context.Context, id string) error {
	if err := r.lockClones(ctx); err != nil {
		return err
	}
	defer r.unlockClones()
	if r.cloneActive(id) {
		return nil
	}
	row, err := r.store.Clone(ctx, id)
	if errors.Is(err, store.ErrCloneNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return r.recoverCloneLocked(ctx, row)
}

// lockClones takes cloneMu. The wait ends with ctx.
func (r *Runner) lockClones(ctx context.Context) error {
	select {
	case r.cloneMu <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runner) unlockClones() { <-r.cloneMu }

// cloneActive reports whether a job or an incoming transfer of this process owns clone id.
func (r *Runner) cloneActive(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.cloneRuns[id]
	_, in := r.clonesIn[id]
	return ok || in
}

// recoverCloneID ends the journal row of clone id (none: nothing to do).
func (r *Runner) recoverCloneID(ctx context.Context, id string) error {
	row, err := r.store.Clone(ctx, id)
	if errors.Is(err, store.ErrCloneNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	return r.recoverClone(ctx, row)
}

// recoverClone ends one journal row: the source runs again when the job
// stopped it, a partial clone and the leftovers are removed, the row goes.
func (r *Runner) recoverClone(ctx context.Context, row store.Clone) error {
	if err := r.lockClones(ctx); err != nil {
		return err
	}
	defer r.unlockClones()
	return r.recoverCloneLocked(ctx, row)
}

func (r *Runner) recoverCloneLocked(ctx context.Context, row store.Clone) error {
	var d cloneData
	if err := json.Unmarshal(row.Data, &d); err != nil {
		r.log.Warn("unreadable clone journal row; it is dropped", "clone", row.ID, "err", err)
		return r.store.DeleteClone(ctx, row.ID)
	}
	if row.Direction == store.CloneIn {
		return r.recoverIn(ctx, row, &d)
	}
	srcBE, err := r.recoverBackend(ctx, &d, d.SourceEngine, d.SourceHome, row.SourceID)
	if err != nil {
		return err
	}
	if srcBE != nil {
		var end context.CancelFunc
		ctx, end = r.whileAnswers(ctx, srcBE)
		defer end()
	}
	if srcBE != nil && d.SourceStopped && (row.Phase == phaseSourceStopped || row.Phase == phaseSnapshotted) {
		if err := r.restartSource(ctx, srcBE, row.SourceID); errors.Is(err, errSourceWaits) || isSilent(err) {
			return err
		} else if err != nil {
			r.log.Warn("start the source of an interrupted clone", "den", row.SourceID, "err", err)
		}
	}
	done := row.Phase == phaseVerified || row.Phase == phaseFinished
	sameEngine := d.TargetEngine == d.SourceEngine
	if !done {
		switch row.Direction {
		case store.CloneLocal:
			dstBE := srcBE
			if !sameEngine || srcBE == nil {
				if dstBE, err = r.recoverBackend(ctx, &d, d.TargetEngine, d.TargetHome, row.ID); err != nil {
					return err
				}
				if dstBE != nil {
					var end context.CancelFunc
					ctx, end = r.whileAnswers(ctx, dstBE)
					defer end()
				}
			}
			if dstBE != nil {
				if err := r.removePartialClone(ctx, dstBE, row.ID); err != nil {
					return err
				}
			}
			if dstBE != nil && d.CommitRef != "" && !sameEngine {
				removeImage(ctx, r, dstBE, d.CommitRef)
			}
		case store.CloneOut:
			if slices.Contains([]string{phasePrepared, phaseSent}, row.Phase) && r.cfg.Clones != nil {
				actx, cancel := context.WithTimeout(ctx, cloneAbortLimit)
				err := r.cfg.Clones.Abort(actx, d.LinkID, row.ID)
				cancel()
				if err != nil { // the target node removes the clone by itself
					r.log.Warn("abort a clone on the target node", "clone", row.ID, "node", d.TargetNode, "err", err)
				}
			}
		}
	}
	if srcBE != nil {
		r.removeStage(ctx, srcBE, row.ID, &d)
		if d.CommitRef != "" && !(row.Direction == store.CloneLocal && sameEngine && done) {
			removeImage(ctx, r, srcBE, d.CommitRef)
		}
	}
	if cause := context.Cause(ctx); isSilent(cause) {
		return cause // the clean-up did not end: the row stays
	}
	r.log.Info("clone journal ended", "clone", row.ID, "direction", row.Direction, "phase", row.Phase)
	return r.store.DeleteClone(ctx, row.ID)
}

// cloneBackend returns the backend of engine when it is the engine of den, one side of the clone of d. The record of
// den tells its engine. home, the identity in d, counts only for a side that has no record or no container yet. A
// row of Knoll 0.3.1 has no identity.
func (r *Runner) cloneBackend(ctx context.Context, d *cloneData, engine, home, den string) (backend.Backend, error) {
	id, be, info, err := r.engineBackend(ctx, engine)
	if err != nil {
		return nil, err
	}
	rec, err := r.store.Get(ctx, den)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	hasHome := err == nil && rec.HomeEngine != homeNone
	if hasHome || d.HomesKnown && home != "" { // not from the cache: what follows deletes
		if info, err = ask(ctx, readLimit, be.Info); err != nil {
			return nil, err
		}
	}
	if hasHome {
		if err := r.checkHome(ctx, be, info.Identity, rec); err != nil {
			return nil, err
		}
	} else if d.HomesKnown && info.Identity != home {
		return nil, &Error{Code: model.ErrConflict, Detail: model.DetailEngineOther, Engine: id,
			Message: fmt.Sprintf("the clone uses another engine than the one that the %s runtime uses now. It waits for its engine", engineName(id))}
	}
	return be, nil
}

// recoverBackend is cloneBackend for the recovery. While another engine is in use, the row waits (engine_other). It
// does not wait when the user removed den from Knoll: then the backend is nil, and that side has nothing to do.
func (r *Runner) recoverBackend(ctx context.Context, d *cloneData, engine, home, den string) (backend.Backend, error) {
	if e, err := r.readyEngine(ctx, engine); err == nil && e.slow {
		return nil, engineSilent(e.id) // the rows of the other engine do not wait for it
	}
	be, err := r.cloneBackend(ctx, d, engine, home, den)
	if isEngineOther(err) {
		if _, gerr := r.store.Get(ctx, den); errors.Is(gerr, store.ErrNotFound) {
			return nil, nil
		}
	}
	return be, err
}

// restartSource starts a source that an interrupted clone stopped. A stop or a delete ends it, and then nothing starts the
// source again: the word of the user counts.
func (r *Runner) restartSource(ctx context.Context, be backend.Backend, id string) error {
	early, end := r.denLock(id).untilStop(ctx)
	unlock, err := r.lockFor(early, id)
	end()
	if isEnded(err) {
		return err
	} else if err != nil {
		return errors.Join(errSourceWaits, err)
	}
	defer unlock()
	rec, err := r.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if rec.ContainerID == "" {
		return nil
	}
	c, err := inspect(ctx, be, rec.ContainerID)
	if errors.Is(err, backend.ErrNotFound) {
		if gerr := r.provenGone(ctx, be, rec); gerr != nil {
			return errors.Join(errSourceWaits, gerr)
		}
	}
	if err != nil {
		return err
	}
	if c.Running {
		return r.store.SetState(ctx, id, model.StateRunning, "")
	}
	r.log.Info("starting the source of an interrupted clone", "den", id, "name", rec.Name)
	return r.startAfterClone(ctx, be, rec)
}

// removePartialClone removes a clone that did not finish: its containers,
// volumes, image and record.
func (r *Runner) removePartialClone(ctx context.Context, be backend.Backend, id string) error {
	conts, err := listDens(ctx, be, r.denLabels(id))
	if err != nil {
		return err
	}
	if rec, err := r.store.Get(ctx, id); err == nil && len(conts) == 0 && rec.HomeEngine != "" {
		if err := r.provenGone(ctx, be, rec); err != nil {
			return err
		}
	}
	for _, c := range conts {
		if err := be.Remove(ctx, c.ID); err != nil && !errors.Is(err, backend.ErrNotFound) {
			return fmt.Errorf("remove the clone container: %w", err)
		}
	}
	if err := be.RemoveVolumes(ctx, r.volumeLabels(id)); err != nil {
		return err
	}
	rec, err := r.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if rec.ContainerImage != "" {
		removeImage(ctx, r, be, rec.ContainerImage)
	}
	if err := r.deleteRecord(ctx, rec, len(conts) > 0); err != nil {
		return err
	}
	r.entrancesDenDeleted(id)
	r.mu.Lock()
	delete(r.locks, id)
	r.mu.Unlock()
	r.forget(id)
	r.act.MarkDeleted(id)
	r.log.Info("removed a partial clone", "clone", id, "name", rec.Name)
	return nil
}
