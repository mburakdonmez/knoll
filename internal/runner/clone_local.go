package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// cloneSteps runs the steps of a clone job and keeps their times for the log.
type cloneSteps struct {
	t     *engine.Tracker
	times []any
}

func (s *cloneSteps) run(id string, fn func() error) error {
	s.t.Begin(id)
	start := time.Now()
	if err := fn(); err != nil {
		s.t.FailActive()
		return err
	}
	s.t.Done(id)
	s.times = append(s.times, id, time.Since(start).Round(time.Millisecond).String())
	return nil
}

// snapshot is what the snapshot of a source left for the copy.
type snapshot struct {
	src      store.Record
	srcBE    backend.Backend
	image    string // the image of the clone container: the commit, or the base for RootFSDrop
	downtime time.Duration
	homeTook time.Duration
	homeSize int64
}

// runCloneLocal copies a den to an engine of this node (cases a and b).
func (r *Runner) runCloneLocal(ctx context.Context, report func(*model.Progress), clone store.Record, p clonePlanned, src model.CloneSource,
	run *cloneRun, d *cloneData) error {
	stop := reportLoop(ctx, report, run.tracker.Snapshot)
	defer stop()
	steps := &cloneSteps{t: run.tracker}
	start := time.Now()
	err := r.cloneLocalSteps(ctx, clone, p, run, d, steps)
	if err != nil {
		r.log.Warn("clone failed", "clone", clone.ID, "source", run.source, "err", err, "steps", steps.times)
		if r.ctx.Err() != nil || errors.Is(err, errLoadLeft) {
			return err // Knoll stops: the recovery at the next start ends the clone
		}
		cctx, cancel := r.undoContext()
		defer cancel()
		if rerr := r.recoverCloneID(cctx, clone.ID); rerr != nil {
			r.log.Warn("clean up a failed clone", "clone", clone.ID, "err", rerr)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	r.log.Info("clone done", "clone", clone.ID, "name", clone.Name, "source", run.source, "took", time.Since(start).Round(time.Millisecond),
		"steps", steps.times)
	return nil
}

func (r *Runner) cloneLocalSteps(ctx context.Context, clone store.Record, p clonePlanned, run *cloneRun, d *cloneData, steps *cloneSteps) error {
	dir := store.CloneLocal
	dstBE, err := r.cloneBackend(ctx, d, p.engine, d.TargetHome, clone.ID)
	if err != nil {
		return err
	}
	sameEngine := p.engine == d.SourceEngine
	if d.RootFS == model.RootFSDrop {
		if err := r.cloneBaseImage(ctx, dstBE, clone); err != nil {
			return err
		}
	}
	snap, err := r.snapshotSource(ctx, clone, run, d, steps, func(snap *snapshot) error {
		if !sameEngine {
			return r.stageHome(ctx, snap, clone.ID, d, dir, steps)
		}
		// Case a: the clone container starts from the commit on this engine; the home goes straight into its volume.
		clone.ContainerImage = ""
		if d.CommitRef != "" {
			clone.ContainerImage = d.CommitRef
		}
		if err := r.createCloneContainer(ctx, dstBE, &clone, d.HomeVolume); err != nil {
			return err
		}
		if !d.HomeVolume {
			return nil
		}
		return steps.run("home", func() error {
			t0 := time.Now()
			n, err := copyTree(ctx, snap.srcBE, snap.src.ContainerID, knollHome, dstBE, clone.ContainerID, "/home", func(n int64) { run.tracker.Received("home", n) })
			snap.homeTook, snap.homeSize = time.Since(t0), n
			return err
		})
	})
	if err != nil {
		return err
	}
	r.logSnapshot(clone.ID, snap)
	if !sameEngine {
		if d.CommitRef != "" {
			clone.ContainerImage = d.CommitRef
			if err := r.store.SetCreated(ctx, clone); err != nil {
				return err
			}
			if err := steps.run("image", func() error {
				return r.copyImage(ctx, snap.srcBE, dstBE, d.CommitRef, func(n int64) { run.tracker.Received("image", n) })
			}); err != nil {
				return err
			}
		}
		if err := r.createCloneContainer(ctx, dstBE, &clone, d.HomeVolume); err != nil {
			return err
		}
		if d.HomeVolume {
			if _, err := copyTree(ctx, snap.srcBE, d.StageID, cloneStageDir+"/knoll", dstBE, clone.ContainerID, "/home", nil); err != nil {
				return fmt.Errorf("copy /home/knoll to the clone: %w", err)
			}
		}
	}
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phaseCopied, d); err != nil {
		return err
	}
	if err := steps.run("create", func() error { return r.startClone(ctx, dstBE, &clone) }); err != nil {
		return err
	}
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phaseCreated, d); err != nil {
		return err
	}
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phaseVerified, d); err != nil {
		return err
	}
	// The clone exists: a cancel from here on is ignored.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	cctx, end := r.whileAnswers(cctx, snap.srcBE)
	defer end()
	_ = steps.run("cleanup", func() error {
		r.removeStage(cctx, snap.srcBE, clone.ID, d)
		if !sameEngine && d.CommitRef != "" {
			removeImage(cctx, r, snap.srcBE, d.CommitRef)
		}
		return r.store.DeleteClone(cctx, clone.ID)
	})
	return nil
}

// cloneBaseImage makes sure the base image of a RootFSDrop clone is on its engine.
func (r *Runner) cloneBaseImage(ctx context.Context, be backend.Backend, clone store.Record) error {
	ok, err := be.ImageExists(ctx, clone.Image)
	if err != nil || ok {
		return err
	}
	if knollKind(clone.Image, clone.Kind) {
		return imageMissing(clone.Engine, clone.Kind, "The %s image is not ready on the %s runtime. Prepare it first: knoll image prepare %s",
			clone.Kind, engineName(clone.Engine), clone.Kind)
	}
	if err := r.pullImage(ctx, be, clone.ID, clone.Image); err != nil {
		return fmt.Errorf("pull %s: %w", clone.Image, err)
	}
	return nil
}

// snapshotSource commits the source under its lock and runs copy; a stop copy
// stops the source first and always starts it again.
func (r *Runner) snapshotSource(ctx context.Context, clone store.Record, run *cloneRun, d *cloneData, steps *cloneSteps,
	copy func(*snapshot) error) (*snapshot, error) {
	dir := store.CloneLocal
	if run.node != "" {
		dir = store.CloneOut
	}
	unlock, err := r.lockFor(ctx, run.source)
	if err != nil {
		return nil, err
	}
	defer unlock()
	src, err := r.store.Get(ctx, run.source)
	if err != nil {
		return nil, conflict("the source of the clone is gone: %v", err)
	}
	if src.ContainerID == "" {
		return nil, conflict("den %s has no container", src.Name)
	}
	srcBE, err := r.denBackend(ctx, src)
	if err != nil {
		return nil, err
	}
	full, err := inspect(ctx, srcBE, src.ContainerID)
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", src.Name, err)
	}
	snap := &snapshot{src: src, srcBE: srcBE, image: full.Image}
	stopCopy := full.Running && d.Mode != "live"
	if stopCopy && src.DeleteOnStop {
		// Delete when stopped was turned on after the plan: a stop would delete the source.
		return nil, &Error{Code: model.ErrConflict, Detail: model.CloneProblemTemporary, Message: fmt.Sprintf(
			"den %s has Delete when stopped now: a stop copy would delete it. Clone it again: Knoll then copies it while it runs", src.Name)}
	}
	d.SourceRunning = full.Running
	r.mu.Lock()
	r.snapshotting[src.ID] = cloneSnap{job: run.job, clone: clone.ID, live: !stopCopy, export: run.export}
	r.mu.Unlock()
	r.denLock(src.ID).refuseStops(r.notSnapshotting(src.ID, true))
	defer func() {
		r.mu.Lock()
		delete(r.snapshotting, src.ID)
		r.mu.Unlock()
	}()
	var down time.Time
	if stopCopy {
		d.SourceStopped = true
		if err := r.putPhase(ctx, clone.ID, src.ID, dir, phaseSourceStopped, d); err != nil {
			return nil, err
		}
		down = time.Now()
		if err := steps.run("stop", func() error { return r.stopForClone(ctx, srcBE, src) }); err != nil {
			return nil, err
		}
	}
	err = func() error {
		if d.RootFS == model.RootFSKeep {
			d.CommitRef = cloneRepository + clone.ID + ":" + randomHex(6)
			if err := r.putPhase(ctx, clone.ID, src.ID, dir, d.phase, d); err != nil {
				return err
			}
			// The clone gets the labels of the commit image: it never inherits Delete when stopped.
			changes := []string{"ENV " + envVNCPassword + "=", "LABEL " + backend.LabelLink + "=", "LABEL " + backend.LabelDeleteOnStop + "=",
				"LABEL " + labelClone + "=" + clone.ID}
			if err := steps.run("commit", func() error {
				_, err := srcBE.Commit(ctx, src.ContainerID, d.CommitRef, changes, full.Running && !stopCopy)
				return err
			}); err != nil {
				return fmt.Errorf("commit %s: %w", src.Name, err)
			}
			snap.image = d.CommitRef
		}
		if err := copy(snap); err != nil {
			return err
		}
		return r.putPhase(ctx, clone.ID, src.ID, dir, phaseSnapshotted, d)
	}()
	if !stopCopy {
		return snap, err
	}
	// The one promise: the source runs again, also when the copy failed or was canceled.
	serr := steps.run("start-source", func() error { return r.startAfterClone(context.WithoutCancel(ctx), srcBE, src) })
	snap.downtime = time.Since(down)
	if err != nil {
		return snap, err
	}
	if errors.Is(serr, errSourceWaits) {
		return snap, serr // SourceStopped stays in the journal
	}
	if serr != nil {
		r.log.Warn("the source of a clone did not start again", "den", src.ID, "err", serr)
	}
	d.SourceStopped = false
	return snap, r.putPhase(ctx, clone.ID, src.ID, dir, phaseSourceStarted, d)
}

// stopForClone stops a source as Stop does; only its state changes in the store.
func (r *Runner) stopForClone(ctx context.Context, be backend.Backend, rec store.Record) error {
	r.closePortConns(rec.ID, 0, "", "", ReasonStopped)
	r.entrancesDenStopped(rec.ID)
	r.stopRecordings(rec.ID, model.StopDenStopped)
	r.sweepSecretFiles(ctx, be, rec, true)
	if err := be.Stop(ctx, rec.ContainerID, stopGrace); err != nil {
		return fmt.Errorf("stop %s: %w", rec.Name, err)
	}
	return r.store.SetState(ctx, rec.ID, model.StateStopped, "")
}

// errSourceWaits: the source of a clone did not start, because its container is not proven to be gone where Knoll
// looked. The recovery starts it in its own engine.
var errSourceWaits = errors.New("the source of the clone waits for its engine")

// startAfterClone starts a source that a clone stopped and waits until it
// is ready. The caller holds the lock of the source. A stop or a delete that waits for this lock ends it, as a start.
func (r *Runner) startAfterClone(ctx context.Context, be backend.Backend, rec store.Record) error {
	ctx, cancel := context.WithTimeout(ctx, readyDesktop+time.Minute)
	defer cancel()
	ctx, end := r.whileAnswers(ctx, be)
	defer end()
	err := r.startWithSecrets(ctx, be, rec, func() error { return r.startContainer(ctx, be, rec) })
	var ie *injectError
	if errors.As(err, &ie) {
		r.stopWithoutSecrets(ctx, be, &rec)
	}
	if err == nil {
		ready, end := r.denLock(rec.ID).untilStop(ctx)
		if err = r.waitReady(ready, be, rec); err != nil && endedBy(ready) != nil {
			err = endedBy(ready)
		}
		end()
	}
	if isEnded(err) {
		return err // the user decides about the source now
	}
	if errors.Is(err, backend.ErrNotFound) {
		if gerr := r.provenGone(ctx, be, rec); gerr != nil {
			return errors.Join(errSourceWaits, gerr)
		}
	}
	if err = silentCause(ctx, err); isSilent(err) {
		return errors.Join(errSourceWaits, err)
	}
	if err != nil {
		_ = r.store.SetState(ctx, rec.ID, model.StateError, "the start after a clone failed: "+err.Error())
		return err
	}
	if err := r.store.SetState(ctx, rec.ID, model.StateRunning, ""); err != nil {
		return err
	}
	r.touch(rec.ID)
	r.kickEntrances(rec.ID)
	return nil
}

// stageHome copies /home/knoll of the source into a staging volume on the
// source engine, so the source can start again before the transfer.
func (r *Runner) stageHome(ctx context.Context, snap *snapshot, cloneID string, d *cloneData, dir string, steps *cloneSteps) error {
	if !d.HomeVolume {
		return nil
	}
	d.StageVolume = "knoll-clone-" + cloneID + "-stage"
	if err := r.putPhase(ctx, cloneID, snap.src.ID, dir, d.phase, d); err != nil {
		return err
	}
	labels := helperLabels(map[string]string{backend.LabelNode: r.nodeID, labelClone: cloneID})
	id, err := snap.srcBE.Create(ctx, backend.Spec{
		Name: "knoll-clone-" + cloneID + "-stage", Image: snap.image, Labels: labels, Helper: true,
		Entrypoint: []string{"/bin/true"}, Cmd: []string{},
		Volumes: []backend.Volume{{Name: d.StageVolume, Target: cloneStageDir, NoCopy: true}},
	})
	if err != nil {
		return fmt.Errorf("create the staging container: %w", err)
	}
	d.StageID = id
	if err := r.putPhase(ctx, cloneID, snap.src.ID, dir, d.phase, d); err != nil {
		return err
	}
	return steps.run("home", func() error {
		t0 := time.Now()
		n, err := copyTree(ctx, snap.srcBE, snap.src.ContainerID, knollHome, snap.srcBE, id, cloneStageDir,
			func(n int64) { steps.t.Received("home", n) })
		snap.homeTook, snap.homeSize = time.Since(t0), n
		return err
	})
}

// removeStage removes the staging container and volume of a clone.
func (r *Runner) removeStage(ctx context.Context, be backend.Backend, cloneID string, d *cloneData) {
	if d.StageID != "" {
		if err := be.Remove(ctx, d.StageID); err != nil && !errors.Is(err, backend.ErrNotFound) {
			r.log.Warn("remove the staging container of a clone", "container", d.StageID, "err", err)
		}
	}
	if d.StageVolume != "" {
		if err := be.RemoveVolumes(ctx, map[string]string{backend.LabelNode: r.nodeID, labelClone: cloneID}); err != nil {
			r.log.Warn("remove the staging volume of a clone", "volume", d.StageVolume, "err", err)
		}
	}
}

// removeImage removes ref when no container uses it.
func removeImage(ctx context.Context, r *Runner, be backend.Backend, ref string) {
	err := be.RemoveImage(ctx, ref)
	if err != nil && !errors.Is(err, backend.ErrNotFound) && !errors.Is(err, backend.ErrConflict) {
		r.log.Warn("remove a clone image", "image", ref, "err", err)
	}
}

// createCloneContainer creates the container of a clone. Its home volume is
// empty (NoCopy) for the copy of the source home.
func (r *Runner) createCloneContainer(ctx context.Context, be backend.Backend, clone *store.Record, home bool) error {
	spec := r.containerSpec(*clone)
	spec.Volumes = nil
	if home {
		spec.Volumes = []backend.Volume{{Name: homeVolume(clone.ID), Target: knollHome, NoCopy: true}}
	}
	return r.createContainer(ctx, be, clone, spec)
}

// startClone starts the clone container and waits until it is ready: the
// copy boots. A clone has no secrets.
func (r *Runner) startClone(ctx context.Context, be backend.Backend, clone *store.Record) error {
	if err := be.Start(ctx, clone.ContainerID); err != nil {
		return fmt.Errorf("start the clone: %w", err)
	}
	if err := r.waitReady(ctx, be, *clone); err != nil {
		return fmt.Errorf("the clone did not become ready: %w", err)
	}
	if !clone.Managed && hasKnollUser(ctx, be, clone.ContainerID) {
		clone.Managed = true
	}
	clone.State, clone.Error = model.StateRunning, ""
	if err := r.store.SetCreated(ctx, *clone); err != nil {
		return err
	}
	if err := r.store.SetState(ctx, clone.ID, clone.State, ""); err != nil {
		return err
	}
	r.touch(clone.ID)
	return nil
}

// copyTree copies path of one container into dir of another as a tar
// stream. It returns the tar bytes; moved counts them.
func copyTree(ctx context.Context, from backend.Backend, fromID, path string, to backend.Backend, toID, dir string, moved func(int64)) (int64, error) {
	rc, err := from.CopyFrom(ctx, fromID, path)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", path, err)
	}
	defer rc.Close()
	var n int64
	cr := &countingReader{ctx: ctx, r: rc, moved: func(k int64) {
		n += k
		if moved != nil {
			moved(k)
		}
	}}
	if err := to.CopyTo(ctx, toID, dir, cr); err != nil {
		return n, fmt.Errorf("write %s: %w", dir, err)
	}
	return n, nil
}

// copyImage streams ref from one engine into another. A failed or canceled
// load leaves nothing on the target.
func (r *Runner) copyImage(ctx context.Context, from, to backend.Backend, ref string, moved func(int64)) error {
	before, err := takeSnapshot(ctx, to)
	if err != nil {
		return err
	}
	var out jobOutput
	err = func() error {
		rc, err := from.SaveImage(ctx, ref)
		if err != nil {
			return fmt.Errorf("save %s: %w", ref, err)
		}
		defer rc.Close()
		return loadStream(ctx, r, to, rc, ref, &out, moved)
	}()
	if err != nil && !errors.Is(err, errLoadLeft) {
		r.img.undo(to, before, ref, &out)
	}
	return err
}

// loadStream loads a docker save archive and checks that ref is there. As
// loadFile, a cancel stops the upload and the caller undoes the load.
func loadStream(ctx context.Context, r *Runner, be backend.Backend, archive io.Reader, ref string, out *jobOutput, moved func(int64)) error {
	lctx, end := r.untilSilent(ctx, be)
	defer end()
	if err := be.LoadImage(lctx, &countingReader{ctx: ctx, r: archive, moved: moved}, out.add); err != nil {
		if ctx.Err() != nil {
			return r.loadCanceled(ctx, lctx, ref)
		}
		return fmt.Errorf("load %s: %w", ref, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ok, err := be.ImageExists(ctx, ref)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the archive did not load %s", ref)
	}
	return nil
}

// logSnapshot logs the source downtime and the local home copy speed.
func (r *Runner) logSnapshot(cloneID string, s *snapshot) {
	mbps := 0.0
	if s.homeTook > 0 {
		mbps = float64(s.homeSize) / (1 << 20) / s.homeTook.Seconds()
	}
	r.log.Info("clone snapshot", "clone", cloneID, "source", s.src.ID, "downtime", s.downtime.Round(time.Millisecond),
		"home_bytes", s.homeSize, "home_took", s.homeTook.Round(time.Millisecond), "home_mb_per_sec", fmt.Sprintf("%.1f", mbps))
}
