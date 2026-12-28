package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Dens with DeleteOnStop exist only while they run. Their container has
// no restart policy, so it stays stopped when its main process ends or the
// engine starts again. Stop, a failed creation or restart, and the sweep
// (every deleteOnStopPoll, and each list) delete them. A restart also stops such a den: see markRestart.

// deleteOnStopPoll is how often the node looks for stopped dens with DeleteOnStop.
var deleteOnStopPoll = 2 * time.Second

// goneKeep is how long Get tells why a den was deleted when it stopped.
const goneKeep = 15 * time.Minute

// goneDen is a den deleted when it stopped.
type goneDen struct {
	name, link, reason string
	at                 time.Time
}

// notFoundGone is the 404 for id: for a den deleted when it stopped
// (goneKeep), with the reason.
func (r *Runner) notFoundGone(ctx context.Context, id string) error {
	r.mu.Lock()
	g, ok := r.gone[id]
	r.mu.Unlock()
	if link, scoped := LinkFromContext(ctx); !ok || scoped && g.link != link {
		return notFound("no den %q on this node", id)
	}
	if g.reason == "" {
		return notFound("den %s was deleted when it stopped (Delete when stopped)", g.name)
	}
	return notFound("den %s was deleted when it stopped (Delete when stopped): %s", g.name, g.reason)
}

// restartAny is a Record.RestartFrom that names no start of the container: Knoll does not know which one was the last.
const restartAny = "any"

// startOf names the last start of container c in Record.RestartFrom.
func startOf(c backend.Container) string { return c.StartedAt.UTC().Format(time.RFC3339Nano) }

// markRestart saves in knoll.db that a restart ends the start from of the container of a den with DeleteOnStop. From then
// on nothing deletes the den because of its setting (claimDelete), also after a restart of Knoll: a time limit, a lost
// connection, a silent engine or an end of Knoll does not prove that the den did not start again. from "" ends this:
//   - the den started again (launch, restartEnded),
//   - the engine proved that it did not (didNotStart): then the restart deletes it,
//   - the user stops or deletes the den, or changes its setting (store.SetDeleteOnStop).
//
// Callers hold the lock of the den.
func (r *Runner) markRestart(ctx context.Context, rec *store.Record, from string) error {
	if !rec.DeleteOnStop || rec.RestartFrom == from {
		return nil
	}
	err := r.store.SetRestartFrom(context.WithoutCancel(ctx), rec.ID, from)
	if err == nil {
		rec.RestartFrom = from
	}
	return err
}

// restartEnded reports whether container c of a den with a mark of markRestart started again since the mark. Then the mark
// goes, and the rules for each den with DeleteOnStop count again. The start had no answer, so the background injection
// makes sure that the secrets are there. Callers hold the lock of the den.
func (r *Runner) restartEnded(ctx context.Context, be backend.Backend, rec *store.Record, c backend.Container) bool {
	switch rec.RestartFrom {
	case startOf(c):
		return false
	case restartAny:
		if c.Running { // the next start counts: the stop before it can still come
			_ = r.markRestart(ctx, rec, startOf(c))
		}
		return false
	}
	if r.markRestart(ctx, rec, "") != nil {
		return false
	}
	if rec.State == model.StateError && strings.HasPrefix(rec.Error, msgNotRestarted) { // it did
		rec.State, rec.Error = model.StateRunning, ""
		_ = r.store.SetState(ctx, rec.ID, rec.State, "")
	}
	if c.Running {
		r.reinjectSoon(be, *rec)
	}
	return true
}

// claimDelete starts the delete of a den because of its DeleteOnStop, until release. It reports false when the user turned
// the setting off, also after the caller read the den, and when a restart of the den did not end (markRestart). While the
// delete runs, nobody can turn the setting off (setDeleteOnStop).
func (r *Runner) claimDelete(ctx context.Context, id string) (release func(), ok bool, err error) {
	l := r.denLock(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, err := r.store.Get(ctx, id)
	if err != nil || !rec.DeleteOnStop || rec.RestartFrom != "" {
		return nil, false, err
	}
	l.deleting = true
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.deleting = false
	}, true, nil
}

// deleteStopped deletes a den with DeleteOnStop that stopped or did not
// start, and keeps reason for notFoundGone. kept: the den stays, see claimDelete. logEvent writes a den.delete
// event (a stop call writes its own). Callers hold the lock of the den.
func (r *Runner) deleteStopped(ctx context.Context, be backend.Backend, rec store.Record, reason string, logEvent bool) (kept bool, err error) {
	// A canceled call must not leave half a den.
	ctx = context.WithoutCancel(ctx)
	release, ok, err := r.claimDelete(ctx, rec.ID)
	if err != nil || !ok {
		return err == nil, err
	}
	defer release()
	// Keep the reason before remove deletes the row: a Get after the row is
	// gone must find it.
	now := r.now()
	r.mu.Lock()
	for id, g := range r.gone {
		if now.Sub(g.at) > goneKeep {
			delete(r.gone, id)
		}
	}
	r.gone[rec.ID] = goneDen{name: rec.Name, link: rec.LinkID, reason: reason, at: now}
	r.mu.Unlock()
	if err := r.remove(ctx, be, rec); err != nil {
		// The row is still there: deleting it is the last step of remove.
		r.mu.Lock()
		delete(r.gone, rec.ID)
		r.mu.Unlock()
		r.log.Warn("delete a stopped den with delete_on_stop", "den", rec.ID, "name", rec.Name, "err", err)
		return false, err
	}
	if logEvent {
		e := activity.NodeCaller().Event(rec.ID, model.ActivityGroupLifecycle, "den.delete")
		e.Text = "Deleted the den: it has Delete when stopped, and " + reason
		e.Details = map[string]any{"delete_on_stop": true, "reason": reason}
		r.LogEvent(e, nil)
	}
	r.log.Info("deleted a stopped den with delete_on_stop", "den", rec.ID, "name", rec.Name, "reason", reason)
	return false, nil
}

// stoppedReason tells why a den with DeleteOnStop is deleted. c is its
// container (nil: gone, or not inspected), inspectErr the error of the inspect.
func stoppedReason(rec store.Record, c *backend.Container, inspectErr error) string {
	switch {
	case rec.State == model.StateError && rec.Error == msgInterrupted:
		return "its creation was interrupted (Knoll stopped)"
	case rec.State == model.StateError && rec.Error != "" && (c == nil || !savedGone(rec)):
		return rec.Error
	case rec.ContainerID == "" || inspectErr != nil:
		return msgContainerGone
	case c != nil && c.OOMKilled:
		return "its main process ran out of memory"
	case c != nil && rec.State == model.StateRunning:
		return fmt.Sprintf("its main process ended (exit code %d), or the runtime stopped it", c.ExitCode)
	}
	return "it stopped"
}

// stoppedEphemeral returns the dens with DeleteOnStop whose container
// does not run or is gone, and those with a mark of markRestart: deleteIfStopped decides. recs has no den elsewhere. Busy
// and creating dens are skipped.
func stoppedEphemeral(recs []store.Record, conts []backend.Container, busy map[string]bool) []store.Record {
	var out []store.Record
	running := map[string]bool{}
	for _, c := range conts {
		if c.Running {
			running[c.Labels[backend.LabelDen]] = true
		}
	}
	for _, rec := range recs {
		if rec.DeleteOnStop && !busy[rec.ID] && rec.State != model.StateCreating && (!running[rec.ID] || rec.RestartFrom != "") {
			out = append(out, rec)
		}
	}
	return out
}

// deleteStoppedAll deletes the dens of be in cands that still have
// DeleteOnStop and a container that does not run. It returns the deleted ids.
func (r *Runner) deleteStoppedAll(ctx context.Context, be backend.Backend, cands []store.Record) map[string]bool {
	deleted := map[string]bool{}
	for _, cand := range cands {
		unlock, ok := r.tryLock(cand.ID)
		if !ok {
			continue // other work on the den runs: the next sweep looks again
		}
		if r.deleteIfStopped(ctx, be, cand.ID) {
			deleted[cand.ID] = true
		}
		unlock()
	}
	return deleted
}

// sweepStopped is deleteStoppedAll for a path that serves all engines: it waits at most callWait. The deletes go on.
func (r *Runner) sweepStopped(ctx context.Context, be backend.Backend, cands []store.Record) map[string]bool {
	if len(cands) == 0 {
		return nil
	}
	done, ok := r.track()
	if !ok {
		return nil
	}
	deleted := make(chan map[string]bool, 1)
	go func() {
		defer done()
		deleted <- r.deleteStoppedAll(ctx, be, cands)
	}()
	t := time.NewTimer(callWait)
	defer t.Stop()
	select {
	case ids := <-deleted:
		return ids
	case <-t.C:
	}
	return nil
}

// deleteIfStopped reads the den again under its lock and deletes it
// when it has DeleteOnStop, its container does not run and no restart of it is open (markRestart).
func (r *Runner) deleteIfStopped(ctx context.Context, be backend.Backend, id string) bool {
	rec, err := r.store.Get(ctx, id)
	if err != nil || !rec.DeleteOnStop || rec.State == model.StateCreating {
		return false
	}
	if ids, err := r.cloneJournalIDs(ctx); err != nil || ids[id] {
		return false // an unfinished clone: its recovery decides
	}
	var c *backend.Container
	var ierr error
	if rec.ContainerID != "" {
		got, err := inspect(ctx, be, rec.ContainerID)
		switch {
		case err == nil && rec.RestartFrom != "" && !r.restartEnded(ctx, be, &rec, got):
			return false
		case err == nil && got.Running:
			return false
		case err == nil:
			c = &got
		case errors.Is(err, backend.ErrNotFound):
			ierr = err
		default:
			return false // the engine does not answer: nothing is known
		}
	}
	if c == nil {
		if err := r.provenGone(ctx, be, rec); err != nil {
			return false // the container can be in another engine
		}
	}
	kept, err := r.deleteStopped(ctx, be, rec, stoppedReason(rec, c, ierr), true)
	return !kept && err == nil
}

// cloneJournalIDs returns each unfinished clone and its source: its recovery decides about them, not the sweep.
func (r *Runner) cloneJournalIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := r.store.Clones(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, 2*len(rows))
	for _, row := range rows {
		ids[row.ID], ids[row.SourceID] = true, true
	}
	return ids, nil
}

// sweepBusy is busy plus the dens of unfinished clones (deleteIfStopped checks the journal again).
func (r *Runner) sweepBusy(ctx context.Context) map[string]bool {
	busy := r.busy()
	ids, err := r.cloneJournalIDs(ctx)
	if err != nil {
		r.log.Warn("read the clone journal for the delete_on_stop sweep", "err", err)
	}
	for id := range ids {
		busy[id] = true
	}
	return busy
}

// sweepDeleteOnStop deletes the stopped dens with DeleteOnStop of every
// engine that answers.
func (r *Runner) sweepDeleteOnStop(ctx context.Context) {
	recs, err := r.store.List(ctx)
	if err != nil {
		return
	}
	byEngine := map[string][]store.Record{}
	for _, rec := range recs {
		if rec.DeleteOnStop {
			byEngine[rec.Engine] = append(byEngine[rec.Engine], rec)
		}
	}
	for engine, mine := range byEngine {
		v, _, err := r.view(ctx, engine, mine)
		if err != nil {
			continue
		}
		here, _ := splitElsewhere(mine, v.conts, v.identity, nil)
		r.sweepStopped(ctx, v.be, stoppedEphemeral(here, v.conts, r.sweepBusy(ctx)))
	}
}

// watchDeleteOnStop runs sweepDeleteOnStop every deleteOnStopPoll until Close.
func (r *Runner) watchDeleteOnStop() {
	every := deleteOnStopPoll
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-t.C:
			}
			r.sweepDeleteOnStop(r.ctx)
		}
	}()
}
