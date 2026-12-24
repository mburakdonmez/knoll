package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// activityDisk reads the free and total bytes of the log folder; tests replace it.
var activityDisk func() (free, total uint64)

func openActivity(home string, prune bool) (*activity.Log, error) {
	o := activity.Options{Path: filepath.Join(home, "activity.db"), DiskBytes: activityDisk}
	if !prune {
		o.PruneEvery = -1
	}
	return activity.Open(o)
}

// Activity is the activity log of this node.
func (r *Runner) Activity() *activity.Log { return r.act }

// registerLogs gives every stored den a log (dens from before the log) with the link of the den.
func (r *Runner) registerLogs(ctx context.Context) {
	recs, err := r.store.List(ctx)
	if err != nil {
		r.log.Warn("cannot list dens for the activity log", "err", err)
		return
	}
	for _, rec := range recs {
		r.registerLog(rec)
	}
}

// registerLog gives a den a log. A log with another link follows the den: Knoll stopped during a move, or the den
// came back with the old link of its container (adopt). A den that was deleted and came back keeps its log only with
// the same link. With another link it starts a new one.
func (r *Runner) registerLog(rec store.Record) {
	link, _, ok := r.act.Scope(rec.ID)
	switch {
	case ok && link == rec.LinkID:
		r.act.Restore(rec.ID)
	case ok && !r.act.Deleted(rec.ID):
		r.setLogLink(rec.ID, rec.LinkID)
	default:
		r.ensureLog(rec)
	}
}

func (r *Runner) ensureLog(rec store.Record) {
	if err := r.act.Register(rec.ID, rec.Name, rec.LinkID, nil); err != nil {
		r.log.Warn("cannot make the activity log of a den", "den", rec.ID, "err", err)
	}
}

// setLogLink moves the log of a den to the link of the den. Until then, no link reads it.
func (r *Runner) setLogLink(id, link string) {
	if err := r.act.SetLink(id, link); err != nil {
		r.log.Warn("move the activity log of a den to its link", "den", id, "err", err)
	}
}

// ActivityScope checks that the caller of ctx may see the log of den id,
// also after the den is deleted. It returns the den name.
func (r *Runner) ActivityScope(ctx context.Context, id string) (string, error) {
	if !ValidID(id) {
		return "", notFound("no den %q on this node", id)
	}
	if !r.act.Known(id) {
		rec, err := r.store.Get(ctx, id)
		if err != nil {
			return "", notFound("no den %q on this node", id)
		}
		r.ensureLog(rec)
	}
	link, name, ok := r.act.Scope(id)
	if want, linked := LinkFromContext(ctx); !ok || linked && link != want {
		return "", notFound("no den %q on this node", id)
	}
	return name, nil
}

// ActivityAfter is the seq of the last entry that the caller of ctx may not read (0: it reads all). After a
// move of the den to another link, the callers of that link read only what came after the move.
func (r *Runner) ActivityAfter(ctx context.Context, id string) int64 {
	if _, linked := LinkFromContext(ctx); !linked {
		return 0
	}
	return r.act.LinkSeq(id)
}

// LogEvent writes e for the den e.Den when the log knows it. err sets the result.
func (r *Runner) LogEvent(e model.ActivityEvent, err error) {
	if !r.act.Known(e.Den) {
		return
	}
	if err != nil {
		e.Result, e.Error = model.ActivityFailed, err.Error()
		if Code(err) == model.ErrForbidden {
			e.Result = model.ActivityDenied
		}
	}
	r.act.Add(e)
}

// SkipEvent reports whether an error means that no den was acted on.
func SkipEvent(err error) bool {
	return err != nil && (Code(err) == model.ErrNotFound || errors.Is(err, context.Canceled))
}

// fillActivity sets Den.Activity of each record.
func (r *Runner) fillActivity(recs []store.Record) {
	for i := range recs {
		recs[i].Activity = r.act.Mode(recs[i].ID)
	}
}

// logStateChange records a state change that no call made (the engine, a reboot).
func (r *Runner) logStateChange(old, now store.Record) {
	if old.State == now.State {
		return
	}
	e := activity.NodeCaller().Event(now.ID, model.ActivityGroupLifecycle, "den.state")
	e.Text = fmt.Sprintf("State changed from %s to %s outside Knoll", old.State, now.State)
	e.Details = map[string]any{"from": old.State, "to": now.State}
	if now.Error != "" {
		e.Details["error"] = now.Error
	}
	r.LogEvent(e, nil)
}

// logProvision records the end of the creation of a den.
func (r *Runner) logProvision(rec store.Record, err error, took string) {
	e := activity.NodeCaller().Event(rec.ID, model.ActivityGroupLifecycle, "den.state")
	e.Details = map[string]any{"to": model.StateRunning, "image": rec.Image}
	e.Text = "Creation finished: the den runs (" + took + ")"
	if err != nil {
		e.Details["to"] = model.StateError
		e.Text = "Creation failed"
	}
	r.LogEvent(e, err)
}

// logRecordingEnd records the end of a recording that no stop call made: a limit, the den stop, a failure.
func (r *Runner) logRecordingEnd(rc model.Recording) {
	if rc.State == model.RecordingRunning || rc.StopReason == model.StopUser {
		return
	}
	e := activity.NodeCaller().Event(rc.DenID, model.ActivityGroupDisplay, "recording.stop")
	e.Target = rc.ID
	e.Details = map[string]any{"recording": rc.ID, "bytes": rc.Bytes, "duration_sec": rc.DurationSec, "reason": rc.StopReason}
	var err error
	switch rc.StopReason {
	case model.StopMaxDuration:
		e.Text = "The recording stopped at its time limit"
	case model.StopMaxSize:
		e.Text = "The recording stopped at its size limit"
	case model.StopDenStopped:
		e.Text = "The recording stopped with the den"
	default:
		e.Text = "The recording stopped"
	}
	if rc.State == model.RecordingFailed {
		e.Text, err = "The recording failed", errors.New(rc.Error)
	}
	r.LogEvent(e, err)
}

// logSecretsInject records the injection of the secrets of a start.
func (r *Runner) logSecretsInject(rec store.Record, err error) {
	if len(rec.Secrets) == 0 {
		return
	}
	names := make([]string, 0, len(rec.Secrets))
	for _, s := range rec.Secrets {
		names = append(names, s.Secret)
	}
	e := activity.NodeCaller().Event(rec.ID, model.ActivityGroupSecrets, "secrets.inject")
	e.Target = strings.Join(names, ", ")
	e.Text = "Put the attached secrets into the den: " + e.Target
	e.Details = map[string]any{"secrets": names, "by": rec.SecretsBy}
	r.LogEvent(e, err)
}

// logUpgrade records a node upgrade in the log of every den.
func (r *Runner) logUpgrade(ctx context.Context, req model.UpgradeRequest, err error) {
	recs, lerr := r.store.List(ctx)
	if lerr != nil {
		return
	}
	for _, rec := range recs {
		e := activity.CallerFrom(ctx).Event(rec.ID, model.ActivityGroupLifecycle, "node.upgrade")
		e.Text = "Started an upgrade of the node"
		if req.Version != "" {
			e.Text += " to " + req.Version
			e.Target = req.Version
		}
		e.Details = map[string]any{"from": r.cfg.Version}
		r.LogEvent(e, err)
	}
}
