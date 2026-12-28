package runner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	msgContainerGone = "the container was removed outside knoll"
	msgInterrupted   = "creation was interrupted (knoll stopped); delete this den and create it again"
)

// syncPlan compares the store with the engine. recs has no den elsewhere. startup is
// true once per engine: then a den left in "creating" was interrupted, and containers
// unknown to the store are returned for adoption. Busy dens are skipped. Of several containers with the labels of a
// den, the one with the saved id is its container, else one that runs.
func syncPlan(recs []store.Record, conts []backend.Container, busy map[string]bool, startup bool) (updates []store.Record, adopt []backend.Container) {
	saved := map[string]string{}
	for _, rec := range recs {
		saved[rec.ID] = rec.ContainerID
	}
	byDen := map[string]backend.Container{}
	for _, c := range conts {
		id := c.Labels[backend.LabelDen]
		if prev, ok := byDen[id]; ok && c.ID != saved[id] && (prev.ID == saved[id] || prev.Running && !c.Running) {
			continue
		}
		byDen[id] = c
	}
	known := map[string]bool{}
	for _, rec := range recs {
		known[rec.ID] = true
		if busy[rec.ID] {
			continue
		}
		c, ok := byDen[rec.ID]
		next := rec
		switch {
		case rec.State == model.StateCreating && !startup:
			continue
		case rec.State == model.StateCreating:
			if ok && c.Running {
				next.State, next.Error = model.StateRunning, ""
			} else {
				next.State, next.Error = model.StateError, msgInterrupted
			}
		// After a restart without an answer (markRestart), the saved text offers a start, and this cannot work any more.
		case !ok && (rec.State != model.StateError || rec.RestartFrom != "" && !savedGone(rec)):
			next.State, next.Error = model.StateError, msgContainerGone
		case !ok:
		// msgContainerGone was wrong when the container is there, for example after a look in another engine (0.3.1).
		case c.Running && (rec.State == model.StateStopped || savedGone(rec)):
			next.State, next.Error = model.StateRunning, ""
		case !c.Running && (rec.State == model.StateRunning || savedGone(rec)):
			next.State, next.Error = model.StateStopped, ""
		}
		if ok && next.ContainerID != c.ID {
			next.ContainerID = c.ID
		}
		if next.State != rec.State || next.Error != rec.Error || next.ContainerID != rec.ContainerID {
			updates = append(updates, next)
		}
	}
	if startup {
		seen := map[string]bool{}
		for _, c := range conts {
			id := c.Labels[backend.LabelDen]
			if known[id] || seen[id] {
				continue
			}
			seen[id] = true
			adopt = append(adopt, byDen[id])
		}
	}
	return updates, adopt
}

// savedGone reports whether the store says that the container of rec was removed.
func savedGone(rec store.Record) bool {
	return rec.State == model.StateError && rec.Error == msgContainerGone
}

// applyUpdates returns recs with updates in place.
func applyUpdates(recs, updates []store.Record) []store.Record {
	byID := make(map[string]store.Record, len(updates))
	for _, u := range updates {
		byID[u.ID] = u
	}
	out := make([]store.Record, len(recs))
	for i, rec := range recs {
		if u, ok := byID[rec.ID]; ok {
			rec = u
		}
		out[i] = rec
	}
	return out
}

// stillCreating reports the dens of recs that a creation of this process still makes. creating is creatingDens. A
// creation saves the state of its den with its last write to the store, and stays in creating for a moment after it.
// So only a record that says creating counts.
func stillCreating(recs []store.Record, creating map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, rec := range recs {
		if rec.State == model.StateCreating && creating[rec.ID] {
			out[rec.ID] = true
		}
	}
	return out
}

// busyOf is busy plus the creations among recs. creating is creatingDens from before the read of recs: a creation
// that ended since then has an old record there.
func (r *Runner) busyOf(recs []store.Record, creating map[string]bool) map[string]bool {
	busy := r.busy()
	maps.Copy(busy, stillCreating(recs, creating))
	maps.Copy(busy, stillCreating(recs, r.creatingDens()))
	return busy
}

// nodeLabels selects the containers of this node.
func (r *Runner) nodeLabels() map[string]string {
	return map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.nodeID}
}

// reconcile runs once per engine (engineKey), when it first answers. Only
// dens of that engine take part, and dens elsewhere wait for their own. Only the look of the engine calls it. limit is
// for the container list. A container that Knoll does not know and that does not answer holds up no other den: Knoll skips
// it until the next reconcile of this engine, usually at the next start of Knoll.
func (r *Runner) reconcile(ctx context.Context, limit time.Duration, engine string, be backend.Backend, identity string) error {
	creating := r.creatingDens() // as in list
	all, err := r.store.List(ctx)
	if err != nil {
		return err
	}
	creating = stillCreating(all, creating)
	var recs []store.Record
	known := map[string]bool{}
	for _, rec := range all {
		known[rec.ID] = true
		if rec.Engine == engine {
			recs = append(recs, rec)
		}
	}
	late, err := r.store.LateContainers(ctx)
	if err != nil {
		return err
	}
	for _, c := range late {
		known[c.ID] = true // watchLate removes its container
	}
	conts, err := ask(ctx, limit, func(ctx context.Context) ([]backend.Container, error) {
		return provenList(ctx, be, identity, r.nodeLabels())
	})
	if err != nil {
		return err
	}
	if _, err := r.saveHomes(ctx, recs, engineView{identity: identity, conts: conts}); err != nil {
		return err
	}
	recs, _ = splitElsewhere(recs, conts, identity, creating)
	// Stopped dens with DeleteOnStop keep their record until the sweep
	// (the next list, or deleteOnStopPoll) deletes them.
	if doomed := stoppedEphemeral(recs, conts, r.sweepBusy(ctx)); len(doomed) > 0 {
		skip := map[string]bool{}
		for _, rec := range doomed {
			skip[rec.ID] = rec.RestartFrom == "" // the others stay, in their true state
		}
		recs = slices.DeleteFunc(recs, func(rec store.Record) bool { return skip[rec.ID] })
	}
	updates, adopt := syncPlan(recs, conts, r.busyOf(recs, creating), true)
	old := map[string]store.Record{}
	for _, rec := range recs {
		old[rec.ID] = rec
	}
	for _, u := range updates {
		r.log.Info("reconcile", "den", u.ID, "name", u.Name, "state", u.State, "error", u.Error)
		if err := r.store.SetContainer(ctx, u.ID, u.ContainerID, u.State, u.Error); err != nil {
			return err
		}
		r.logStateChange(old[u.ID], u)
	}
	// A restart of the node or the engine may have emptied the tmpfs.
	running := applyUpdates(recs, updates)
	r.scheduleReinject(be, running)
	r.scheduleSecretSweep(be, running)
	for _, c := range adopt {
		if known[c.Labels[backend.LabelDen]] {
			continue // a den of another engine with the same id, or a deleted den
		}
		if err := r.adopt(ctx, be, c, engine, identity); isSilent(err) {
			if _, err := ask(ctx, limit, be.Info); err != nil {
				return err // the next try of the look adopts the others
			}
			r.log.Warn("a container does not answer, so its den does not show; Knoll asks it again at its next start", "container", c.ID[:min(12, len(c.ID))], "name", c.Name)
		} else if err != nil {
			r.log.Warn("ignoring labeled container", "container", c.ID[:min(12, len(c.ID))], "name", c.Name, "reason", err)
		}
	}
	r.kickEntrances("")
	r.recoverClonesSoon()
	return nil
}

// adopt adds a container of this node that the store does not know, for
// example after knoll.db was deleted. A den that a user removed from Knoll only
// comes back as a local den: its container still has the label of its link.
func (r *Runner) adopt(ctx context.Context, be backend.Backend, c backend.Container, engine, identity string) error {
	id := c.Labels[backend.LabelDen]
	if !model.ValidDenID(id) {
		return badRequest("invalid %s label %q", backend.LabelDen, id)
	}
	kind := model.DenKind(c.Labels[backend.LabelKind])
	if kind != model.KindDesktop && kind != model.KindShell {
		return badRequest("invalid %s label %q", backend.LabelKind, kind)
	}
	full, err := ask(ctx, probeTimeout, func(ctx context.Context) (backend.Container, error) { return be.Inspect(ctx, c.ID) })
	if err != nil {
		return err
	}
	name := c.Labels[backend.LabelName]
	if !model.ValidDenName(name) {
		name = ""
	}
	if name != "" {
		if taken, err := r.store.NameExists(ctx, name); err != nil {
			return err
		} else if taken {
			name = ""
		}
	}
	if name == "" {
		if name, err = r.uniqueName(ctx); err != nil {
			return err
		}
	}
	rec := store.Record{
		Den: model.Den{
			ID: id, Name: name, NodeID: r.nodeID, Kind: kind, Engine: engine, Isolation: full.Runtime, Image: full.Image,
			State: model.StateStopped, CreatedAt: full.CreatedAt, Labels: userLabels(full.Labels),
		},
		ContainerID: full.ID,
		HomeEngine:  homeMark(identity),
		LinkID:      full.Labels[backend.LabelLink],
		Managed:     knollKind(full.Image, kind) || full.Labels[labelImage] == string(kind),
	}
	// The restart policy follows every change of delete_on_stop; the label
	// only tells the value at create.
	switch full.RestartPolicy {
	case "":
		rec.DeleteOnStop = full.Labels[backend.LabelDeleteOnStop] == "true"
	case "no":
		rec.DeleteOnStop = true
	}
	forgotten, err := r.store.Forgotten(ctx, id)
	if err != nil {
		return err
	}
	keep := false // "Remove from Knoll only" deletes no files, also not later
	if forgotten {
		rec.LinkID = ""
		if rec.DeleteOnStop {
			if keep, err = r.store.KeepsFiles(ctx, id); err != nil {
				return err
			}
			rec.DeleteOnStop = !keep
		}
	}
	if rec.LinkID != "" {
		if rec.Labels == nil {
			rec.Labels = map[string]string{}
		}
		rec.Labels[backend.LabelLink] = rec.LinkID
	}
	if rec.Isolation == "" || rec.Isolation == "io.containerd.runc.v2" {
		rec.Isolation = model.RuntimeRunc
	}
	if full.Running {
		rec.State = model.StateRunning
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if kind == model.KindDesktop {
		rec.VNCPassword = full.Env[envVNCPassword]
		rec.Display = parseDisplay(full.Env[envDisplay])
	}
	if err := r.store.Adopt(ctx, rec); err != nil {
		return err
	}
	if keep {
		if _, err := ask(ctx, probeTimeout, func(ctx context.Context) (struct{}, error) { return struct{}{}, be.SetRestart(ctx, full.ID, true) }); err != nil {
			r.log.Warn("set the restart policy of a den that came back", "den", id, "err", err)
		}
	}
	r.registerLog(rec)
	e := activity.NodeCaller().Event(id, model.ActivityGroupLifecycle, "den.adopt")
	e.Text = "Knoll found the container of this den: the den came back"
	if rec.LinkID == "" && full.Labels[backend.LabelLink] != "" {
		e.Text += " as a den of this computer only"
	}
	e.Details = map[string]any{"state": rec.State}
	r.LogEvent(e, nil)
	r.log.Info("adopted container", "den", id, "name", name, "state", rec.State)
	return nil
}

func userLabels(all map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range all {
		if !strings.HasPrefix(k, "knoll.") {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseDisplay(s string) *model.Display {
	w, h, ok := strings.Cut(s, "x")
	if !ok {
		return &model.Display{Width: defaultWidth, Height: defaultHeight}
	}
	wi, err1 := strconv.Atoi(w)
	hi, err2 := strconv.Atoi(h)
	if err1 != nil || err2 != nil {
		return &model.Display{Width: defaultWidth, Height: defaultHeight}
	}
	return &model.Display{Width: wi, Height: hi}
}

// denSync is what a sync of dens found and did, by den id.
type denSync struct {
	homes   map[string]string       // new home engines
	changed map[string]store.Record // new states
	deleted map[string]bool         // stopped dens with DeleteOnStop
	other   map[string]bool         // dens elsewhere
}

func newDenSync() *denSync {
	return &denSync{homes: map[string]string{}, changed: map[string]store.Record{}, deleted: map[string]bool{}, other: map[string]bool{}}
}

// syncDens saves what v tells about the dens in mine (dens of that engine), and deletes the stopped temporary ones.
// creating is stillCreating from before the read of mine.
func (r *Runner) syncDens(ctx context.Context, v engineView, mine []store.Record, creating map[string]bool, s *denSync) error {
	saved, err := r.saveHomes(ctx, mine, v)
	if err != nil {
		return err
	}
	maps.Copy(s.homes, saved)
	mine, away := splitElsewhere(mine, v.conts, v.identity, creating)
	maps.Copy(s.other, away)
	if doomed := stoppedEphemeral(mine, v.conts, r.sweepBusy(ctx)); len(doomed) > 0 {
		for id := range r.sweepStopped(ctx, v.be, doomed) {
			s.deleted[id] = true
		}
		mine = slices.DeleteFunc(mine, func(rec store.Record) bool { return s.deleted[rec.ID] })
	}
	updates, _ := syncPlan(mine, v.conts, r.busyOf(mine, creating), false)
	var restarted []store.Record
	for _, u := range updates {
		s.changed[u.ID] = u
		old := mine[slices.IndexFunc(mine, func(rec store.Record) bool { return rec.ID == u.ID })]
		if u.DeleteOnStop && u.RestartFrom == "" && u.State != model.StateRunning && u.ContainerID == old.ContainerID {
			continue // the next sweep deletes it, and tells why from the saved state (stoppedReason)
		}
		if err := r.store.SetContainer(ctx, u.ID, u.ContainerID, u.State, u.Error); err != nil {
			return err
		}
		r.logStateChange(old, u)
		if u.State == model.StateRunning {
			restarted = append(restarted, u) // started outside knoll, for example by the engine
		}
	}
	r.scheduleReinject(v.be, restarted)
	return nil
}

// list returns every den, synced with its engine. Never stored: dens of an engine that is away or silent show stopped
// with an error, and so do dens elsewhere. Creating dens carry the progress of their pull.
func (r *Runner) list(ctx context.Context) ([]store.Record, error) {
	// Before the read: a creation that ends after it has an old record here.
	creating := r.creatingDens()
	recs, err := r.store.List(ctx)
	if err != nil {
		return nil, err
	}
	creating = stillCreating(recs, creating)
	byEngine := map[string][]store.Record{}
	for i := range recs {
		recs[i].NodeID = r.nodeID
		byEngine[recs[i].Engine] = append(byEngine[recs[i].Engine], recs[i])
	}
	s := newDenSync()
	down := map[string]string{} // engine that is away or silent -> the error of its dens
	silent := map[string]bool{} // engines
	r.askAll(slices.DeleteFunc(slices.Collect(maps.Keys(byEngine)), func(id string) bool { return r.conns[id] == nil })...)
	var builtinBE backend.Backend
	for engine, mine := range byEngine {
		v, isDown, err := r.view(ctx, engine, mine)
		if isDown {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			down[engine] = fmt.Sprintf("The %s runtime is not running.", engineName(engine))
			if isSilent(err) {
				down[engine], silent[engine] = silentText(engine), true
			}
			continue
		}
		if isSilent(err) { // slow: the saved states are the last known ones
			for _, rec := range mine {
				if home := homeIdentity(rec); home != "" && v.identity != "" && home != v.identity {
					s.other[rec.ID] = true
				}
			}
			continue
		}
		if err != nil {
			r.log.Warn("list containers", "engine", engine, "err", err)
			continue
		}
		if engine == model.EngineBuiltin {
			builtinBE = v.be
		}
		if err := r.syncDens(ctx, v, mine, creating, s); err != nil {
			return nil, err
		}
	}
	if len(s.deleted) > 0 {
		recs = slices.DeleteFunc(recs, func(rec store.Record) bool { return s.deleted[rec.ID] })
	}
	for i, rec := range recs {
		if home, ok := s.homes[rec.ID]; ok {
			recs[i].HomeEngine = home
		}
		if u, ok := s.changed[rec.ID]; ok {
			recs[i] = u
		}
		if s.other[rec.ID] {
			recs[i].State, recs[i].Error, recs[i].EngineOther = model.StateStopped, engineOtherText(rec), true
		}
		if text, ok := down[rec.Engine]; ok && !(silent[rec.Engine] && creating[rec.ID]) { // a creation goes on
			recs[i].State, recs[i].Error = model.StateStopped, text
		}
		if recs[i].State == model.StateCreating {
			recs[i].Progress = r.pullProgress(rec.ID)
		}
	}
	if err := r.fillPorts(ctx, recs); err != nil {
		return nil, err
	}
	mctx, cancel := context.WithTimeout(ctx, callWait)
	r.markRestartNeeded(mctx, builtinBE, recs)
	cancel()
	rb := r.recordingDens()
	for i := range recs {
		recs[i].Recording = rb[recs[i].ID]
	}
	r.fillActivity(recs)
	r.fillClones(recs)
	return recs, nil
}
