package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// MoveLinkDens moves all dens of link from to link to, or makes them local dens (to ""). It moves all of them
// or none, and returns the count. docs/ARCHITECTURE.md, "Removed links and lost links", tells what goes
// with a den. The server calls it for a lost link only, never for a caller of a relay.
func (r *Runner) MoveLinkDens(ctx context.Context, from, to string) (int, error) {
	if from == "" || from == to {
		return 0, badRequest("a move of dens needs two different links")
	}
	all, err := r.list(ctx) // syncs the states with the engines
	if err != nil {
		return 0, err
	}
	names := map[string]string{}
	var ids []string
	for _, rec := range all {
		if rec.LinkID == from {
			ids, names[rec.ID] = append(ids, rec.ID), rec.Name
		}
	}
	for _, id := range ids {
		unlock, ok := r.tryLock(id)
		if !ok {
			return 0, conflict("den %s is busy. Wait until its start, stop or copy ends, then try again", names[id])
		}
		defer unlock()
	}
	if err := r.checkMove(ctx, from, ids); err != nil {
		return 0, err
	}
	if to != "" {
		if err := r.checkStopped(ctx, ids); err != nil {
			return 0, err
		}
	}
	if err := r.store.MoveLink(ctx, from, to, ids); err != nil {
		return 0, err
	}
	r.dropLinkEntrances(from)
	caller := activity.Caller{Actor: model.ActivityActor{Kind: model.ActorLocal}, Via: "local"}
	for _, id := range ids {
		// After the entrances: their last entries can name dens of the old team.
		r.setLogLink(id, to)
		e := caller.Event(id, model.ActivityGroupLifecycle, "den.move")
		e.Text = "Moved the den to another link"
		if to == "" {
			e.Text = "Made the den a local den"
		} else {
			e.Details = map[string]any{"link": to}
		}
		r.LogEvent(e, nil)
	}
	r.log.Info("moved the dens of a link", "from", from, "to", to, "dens", len(ids))
	return len(ids), nil
}

// checkMove refuses a move that cannot be complete. Callers hold the locks of the dens.
func (r *Runner) checkMove(ctx context.Context, from string, ids []string) error {
	clones, err := r.store.Clones(ctx)
	if err != nil {
		return err
	}
	moves := map[string]bool{}
	for _, id := range ids {
		moves[id] = true
	}
	for _, c := range clones {
		var d cloneData
		if moves[c.ID] || moves[c.SourceID] || json.Unmarshal(c.Data, &d) == nil && d.LinkID == from {
			return conflict("a clone of a den of link %s is not complete. Wait until it ends, then try again", from)
		}
	}
	for _, id := range ids {
		rec, err := r.store.Get(ctx, id)
		if err != nil {
			return err
		}
		if rec.State == model.StateCreating {
			return conflict("den %s is still being created. Wait until it runs, then try again", rec.Name)
		}
	}
	return nil
}

// checkStopped refuses a move to a team while a den can run: secrets of its old team can be in its memory. Not
// with containerRuns: a container that this engine does not know can run in another one. Callers hold the locks.
func (r *Runner) checkStopped(ctx context.Context, ids []string) error {
	var run, temporary, unknown []string
	for _, id := range ids {
		rec, err := r.store.Get(ctx, id)
		if err != nil {
			return err
		}
		be, err := r.denBackend(ctx, rec)
		if isEngineOther(err) {
			unknown = append(unknown, rec.Name)
			continue
		}
		if err != nil {
			return err
		}
		if rec.ContainerID == "" {
			unknown = append(unknown, rec.Name)
			continue
		}
		c, err := inspect(ctx, be, rec.ContainerID)
		if errors.Is(err, backend.ErrNotFound) {
			if r.provenGone(ctx, be, rec) != nil {
				unknown = append(unknown, rec.Name)
			}
			continue // a container that is gone does not run
		}
		if err != nil {
			return fmt.Errorf("inspect container: %w", err)
		}
		if !c.Running {
			continue
		}
		run = append(run, rec.Name)
		if rec.DeleteOnStop {
			temporary = append(temporary, rec.Name)
		}
	}
	if len(run)+len(unknown) == 0 {
		return nil
	}
	text := []string{"a move to a team needs all dens of the lost link to be stopped, because a den that runs can have secrets of its old team in memory"}
	if len(run) > 0 {
		text = append(text, "These dens run: "+strings.Join(run, ", "))
		if len(temporary) > 0 {
			text = append(text, "Turn off Delete when stopped for these dens first, because a stop deletes them: "+strings.Join(temporary, ", "))
		}
		text = append(text, "Stop them, then try again")
	}
	if len(unknown) > 0 {
		text = append(text, "The runtime does not know the containers of these dens, so they can run in another Docker engine: "+strings.Join(unknown, ", "),
			"Set the Docker endpoint again, or delete these dens (knoll den rm --forget when their engine is gone), then try again. Or move the dens with --local")
	}
	return conflict("%s", strings.Join(text, ". "))
}

// dropLinkEntrances removes the entrances that users made through a link, also the ones that live only in memory.
func (r *Runner) dropLinkEntrances(link string) {
	r.ents.mu.Lock()
	var list []*entrance
	for _, e := range r.ents.byID {
		if e.LinkID == link {
			list = append(list, e)
		}
	}
	r.ents.mu.Unlock()
	for _, e := range list {
		e.op.Lock()
		// A change that waited for the store can have written the row again.
		if err := r.store.DeleteEntrance(r.ctx, e.ID); err != nil && !errors.Is(err, store.ErrEntranceNotFound) {
			r.log.Warn("delete an entrance of a moved den", "entrance", e.ID, "err", err)
		}
		r.removeEntrance(activity.NodeCaller(), e, "The den moved to another link: removed an entrance: ")
		e.op.Unlock()
	}
}
