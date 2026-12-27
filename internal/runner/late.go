package runner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/store"
)

// An engine can finish the create call of a container after Knoll ended the call: after a cancel, a lost connection or a
// stop of Knoll. When the user deleted the den in the meantime, its container comes late, and an empty container list
// proved nothing (docs/ARCHITECTURE.md, "Home engine of a den"). Knoll keeps the id of such a den until it removed the
// container.

// Times of the look for late containers. Tests make them shorter.
var (
	lateFirst = time.Second     // from the delete to the second look
	lateLast  = 5 * time.Minute // the longest time between two looks
	// How long after the delete each look also asks for volumes without a container: one engine call for each den.
	lateVolumes = 10 * time.Minute
)

// deleteRecord deletes the record of a den whose containers and volumes are deleted. found tells that the engine showed
// a container. Without one, a den that has a home engine and no container id can still get its container.
func (r *Runner) deleteRecord(ctx context.Context, rec store.Record, found bool) error {
	late := !found && rec.ContainerID == "" && rec.HomeEngine != homeNone
	del := r.store.Delete
	if late {
		del = r.store.DeleteLate
	}
	if err := del(ctx, rec.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if late {
		r.lateSoon()
	}
	return nil
}

// lateSoon makes watchLate look now, and often again after it.
func (r *Runner) lateSoon() {
	select {
	case r.late <- struct{}{}:
	default:
	}
}

// watchLate removes the late containers until Close. It looks after each delete that left one, and when an engine
// answers for the first time or again. The time between two looks then doubles. Without a late container it asks no engine.
func (r *Runner) watchLate() {
	done, ok := r.track()
	if !ok {
		return
	}
	first, last, young := lateFirst, lateLast, lateVolumes
	go func() {
		defer done()
		looked := map[string]bool{} // the dens whose volumes this process looked for
		wait := first
		for {
			var next <-chan time.Time
			if r.removeLate(r.ctx, young, looked) {
				next = time.After(wait)
			}
			select {
			case <-r.ctx.Done():
				return
			case <-r.late:
				wait = first
			case <-next:
				wait = min(2*wait, last)
			}
		}
	}()
}

// removeLate removes the late containers that came. It reports whether one can still come. It also removes volumes without
// a container, but only for a den that was deleted less than young ago or is not in looked.
func (r *Runner) removeLate(ctx context.Context, young time.Duration, looked map[string]bool) bool {
	late, err := r.store.LateContainers(ctx)
	if err != nil {
		r.log.Warn("read the late containers", "err", err)
		return ctx.Err() == nil
	}
	byEngine := map[string][]store.LateContainer{}
	for _, c := range late {
		byEngine[c.Engine] = append(byEngine[c.Engine], c)
	}
	for engine, mine := range byEngine {
		if err := r.removeLateIn(ctx, engine, mine, young, looked); err != nil {
			r.log.Debug("look for late containers", "engine", engine, "err", err)
		}
	}
	return len(late) > 0
}

func (r *Runner) removeLateIn(ctx context.Context, engine string, late []store.LateContainer, young time.Duration, looked map[string]bool) error {
	e, err := r.readyEngine(ctx, engine)
	if err != nil {
		return err
	}
	ctx, end := r.whileAnswers(ctx, e.be)
	defer end()
	conts, err := listDens(ctx, e.be, r.nodeLabels())
	has := containerDens(conts)
	if err == nil && slices.ContainsFunc(late, func(c store.LateContainer) bool { return has[c.ID] }) {
		conts, err = provenList(ctx, e.be, e.info.Identity, r.nodeLabels())
	}
	if err != nil {
		return err
	}
	var errs error
	for _, l := range late {
		mine := slices.DeleteFunc(slices.Clone(conts), func(c backend.Container) bool { return c.Labels[backend.LabelDen] != l.ID })
		if len(mine) > 0 {
			if err := r.removeLateDen(ctx, e, l.ID, mine); err != nil {
				r.log.Warn("remove the container of a deleted den; Knoll tries again", "den", l.ID, "err", err)
			}
		} else if !looked[l.ID] || time.Since(l.DeletedAt) < young {
			if err := e.be.RemoveVolumes(ctx, r.volumeLabels(l.ID)); err != nil {
				errs = errors.Join(errs, err) // for example the create call still uses the volume
				continue
			}
			looked[l.ID] = true
		}
	}
	return errs
}

// removeLateDen removes what the late create call of den id made. conts are its containers in e.
func (r *Runner) removeLateDen(ctx context.Context, e liveEngine, id string, conts []backend.Container) error {
	if _, err := r.store.Get(ctx, id); err == nil {
		return nil // never remove the container of a den that has a record
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	for _, c := range conts {
		err := e.be.Remove(ctx, c.ID)
		if errors.Is(err, backend.ErrNotFound) && e.info.Identity != "" { // somebody else removed it
			var left []backend.Container
			if left, err = provenList(ctx, e.be, e.info.Identity, r.denLabels(id)); len(left) > 0 {
				err = errors.New("the runtime shows the container again")
			}
		}
		if err != nil {
			return err
		}
	}
	if err := e.be.RemoveVolumes(ctx, r.volumeLabels(id)); err != nil {
		return err
	}
	for _, c := range conts { // a clone has its own image
		if strings.HasPrefix(c.Image, cloneRepository+id+":") {
			removeImage(ctx, r, e.be, c.Image)
		}
	}
	if err := stillEngine(ctx, e.be, e.info.Identity); err != nil {
		return err
	}
	if err := r.store.DropLate(ctx, id); err != nil {
		return err
	}
	r.log.Info("removed the container of a deleted den; the runtime made it after the delete", "den", id)
	return nil
}

func (r *Runner) volumeLabels(id string) map[string]string {
	return map[string]string{backend.LabelNode: r.nodeID, backend.LabelDen: id}
}
