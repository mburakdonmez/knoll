package runner

import (
	"context"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
)

// engineConnected runs after the first good look at each new connection. It starts in the background: the auto image
// update check, on the built-in engine the auto gVisor update, and one time the clean-up of old encoders.
func (r *Runner) engineConnected(e liveEngine) {
	id := e.id
	r.engineMu.Lock()
	clean := !r.conns[id].cleaned
	r.conns[id].cleaned = true
	r.engineMu.Unlock()
	if clean {
		r.background(func() { r.removeEncoders(e.be) })
	}
	r.background(func() {
		if _, err := r.checkImageUpdates(r.closeCtx, id); err != nil {
			r.log.Warn("auto image update", "engine", id, "err", err)
		}
	})
	if id == model.EngineBuiltin {
		r.background(func() {
			if _, err := r.autoUpdateGVisor(r.ctx); err != nil {
				r.log.Warn("auto gVisor update", "err", err)
			}
		})
	}
}

// background runs fn in a goroutine that Close waits for.
func (r *Runner) background(fn func()) {
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		fn()
	}()
}

// checkImageUpdates queues the update of each outdated image of engine id once per
// app version (mode auto). Without release images it queues and records nothing.
// The record comes when the jobs ended (recordWhenEnded), so an interrupted update starts again at the next start.
func (r *Runner) checkImageUpdates(ctx context.Context, id string) ([]model.Job, error) {
	if r.imageUpdateMode() != imageUpdateAuto {
		return nil, nil
	}
	m := r.img
	m.autoMu.Lock()
	defer m.autoMu.Unlock()
	if m.autoQueued[id] || m.imageUpdates()[id] == r.cfg.Version {
		return nil, nil
	}
	_, be, info, err := r.engineBackend(ctx, id)
	if err != nil {
		return nil, nil // not ready: the next connect checks again
	}
	var outdated []model.DenKind
	others := false // jobs of someone else prepare an outdated image: their end is not known here
	if info.OS == "" || info.OS == "linux" {
		for _, k := range images.Kinds() {
			kind := model.DenKind(k)
			st, _, err := engineState(ctx, be, kind)
			if err != nil {
				return nil, err
			}
			switch {
			case st != model.ImageOutdated:
			case len(m.activeJobs(id, kind)) > 0:
				others = true
			default:
				outdated = append(outdated, kind)
			}
		}
	}
	source := r.imageSource()
	var rel *releaseInfo
	ims := map[model.DenKind]releaseImage{}
	if source == model.ImageSourceRelease && len(outdated) > 0 {
		rel = m.releaseInfo(ctx)
		for _, k := range outdated {
			im, err := rel.find(k, info.Arch)
			if err != nil {
				r.log.Info("auto image update waits: release images are not available", "engine", id, "reason", err)
				return nil, nil
			}
			ims[k] = im
		}
	}
	m.autoJobsMu.Lock()
	defer m.autoJobsMu.Unlock()
	if r.Closed() {
		return nil, nil // the next runner checks again
	}
	var out []model.Job
	for _, k := range outdated {
		js, err := m.enqueue(id, k, source, rel, ims[k], nil)
		if err != nil {
			return out, err // an update restarts Knoll: the next connect queues the images
		}
		out = append(out, js...)
	}
	if len(outdated) > 0 {
		m.autoQueued[id] = true
		r.log.Info("auto image update queued", "engine", id, "images", outdated, "source", source, "version", r.cfg.Version)
	}
	switch {
	case others:
		return out, nil // the next start looks again
	case len(out) == 0:
		return nil, m.recordImageUpdate(id, r.cfg.Version)
	}
	r.background(func() { m.recordWhenEnded(id, out) })
	return out, nil
}

// recordWhenEnded records the auto image update of engine id when all its jobs js ended by themselves. A failed job and a
// job that the user canceled count: Knoll does not try them again at each start. When Knoll or the runner stops, it
// records nothing.
func (m *imageManager) recordWhenEnded(id string, js []model.Job) {
	for _, j := range js {
		if m.r.jobs.Wait(m.r.ctx, j.ID) != nil {
			return
		}
	}
	if m.r.shuttingDown() { // the stop can be the end of the jobs
		return
	}
	if err := m.recordImageUpdate(id, m.r.cfg.Version); err != nil {
		m.r.log.Warn("record the auto image update", "engine", id, "err", err)
	}
}
