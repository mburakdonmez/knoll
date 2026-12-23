package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// The home engine of a den is the engine that has its container (docs/ARCHITECTURE.md, "Home engine of a den").
// Another engine can answer at the same endpoint, or after a change of the endpoint. The containers are not there,
// but nobody removed them. So Knoll reads a missing container as "removed" only in the home engine.

// errEngineChanged: another engine than before answers at the endpoint. Nothing that it said counts.
var errEngineChanged = fmt.Errorf("%w: another engine answers at its endpoint now", backend.ErrUnavailable)

// engineOtherText is the error of a den whose container is in another engine. Team members read it: no endpoint.
func engineOtherText(engine string) string {
	if engine == model.EngineBuiltin {
		return "The container of this den is not in the Built-in runtime that Knoll uses now. " +
			"If the Built-in runtime was removed and installed again, the files of this den are gone. " +
			"Then remove the den from Knoll only (knoll den rm --forget)."
	}
	return "The container of this den is not in the Docker engine that Knoll uses now. Its files stay in its own engine. " +
		"To use the den, select that engine in Runtimes (custom endpoint). " +
		"If that engine or the container was removed, or the engine was reset, remove the den from Knoll only (knoll den rm --forget)."
}

func isEngineOther(err error) bool {
	return err != nil && ErrorDetail(err).Detail == model.DetailEngineOther
}

// stableInfo reads the info of be. known is the identity of the last read. An identity that is not known is read
// two times: an engine that makes a new one for each call (Podman) has none.
func stableInfo(ctx context.Context, be backend.Backend, known string) (backend.EngineInfo, error) {
	info, err := be.Info(ctx)
	if err != nil || info.Identity == "" || info.Identity == known {
		return info, err
	}
	again, err := be.Info(ctx)
	if err != nil {
		return backend.EngineInfo{}, err
	}
	if again.Identity != info.Identity {
		again.Identity = ""
	}
	return again, nil
}

// pinned is the backend that be uses now: a liveBackend can get another one between two calls.
func pinned(be backend.Backend) (backend.Backend, error) {
	if l, ok := be.(*liveBackend); ok {
		return l.get()
	}
	return be, nil
}

// provenList lists containers and makes sure that the engine with this identity gave the list. "" proves nothing.
func provenList(ctx context.Context, be backend.Backend, identity string, labels map[string]string) ([]backend.Container, error) {
	be, err := pinned(be)
	if err != nil {
		return nil, err
	}
	check := func() error {
		if identity == "" {
			return nil
		}
		info, err := be.Info(ctx)
		if err == nil && info.Identity != identity {
			return errEngineChanged
		}
		return err
	}
	if err := check(); err != nil {
		return nil, err
	}
	conts, err := be.List(ctx, labels)
	if err != nil {
		return nil, err
	}
	return conts, check()
}

// neverCreated reports whether rec, a den without a known home engine, has no container in any engine: its
// creation failed before that, or still runs in this process (creating).
func neverCreated(rec store.Record, creating bool) bool {
	return rec.HomeEngine == "" && rec.ContainerID == "" &&
		(rec.State == model.StateError && rec.Error != msgInterrupted || rec.State == model.StateCreating && creating)
}

// elsewhere reports whether the container of rec is in another engine than the one with this identity, or can be
// there. has tells that the engine shows a container of rec.
func elsewhere(rec store.Record, has bool, identity string, creating bool) bool {
	home := rec.HomeEngine != "" && rec.HomeEngine == identity
	return !has && !home && !neverCreated(rec, creating)
}

func containerDens(conts []backend.Container) map[string]bool {
	out := make(map[string]bool, len(conts))
	for _, c := range conts {
		out[c.Labels[backend.LabelDen]] = true
	}
	return out
}

// splitElsewhere takes the dens elsewhere out of recs.
func splitElsewhere(recs []store.Record, conts []backend.Container, identity string, creating map[string]bool) (here []store.Record, other map[string]bool) {
	has, other := containerDens(conts), map[string]bool{}
	for _, rec := range recs {
		if elsewhere(rec, has[rec.ID], identity, creating[rec.ID]) {
			other[rec.ID] = true
		} else {
			here = append(here, rec)
		}
	}
	return here, other
}

// needsProof reports whether a sync of recs with this list changes a home engine, or reads a missing container as removed.
func needsProof(recs []store.Record, conts []backend.Container, identity string) bool {
	if identity == "" {
		return false
	}
	has := containerDens(conts)
	return slices.ContainsFunc(recs, func(rec store.Record) bool {
		if has[rec.ID] {
			return rec.HomeEngine != identity
		}
		return rec.HomeEngine == identity && rec.State != model.StateCreating && (rec.State != model.StateError || rec.DeleteOnStop)
	})
}

// engineView is what an engine told about its dens.
type engineView struct {
	be       backend.Backend
	identity string
	conts    []backend.Container
}

// view lists the containers of this node on engine, for a sync of recs (dens of that engine). When the sync can
// conclude something that a wrong engine makes false, the identity is proven. down: the engine does not answer.
func (r *Runner) view(ctx context.Context, engine string, recs []store.Record) (v engineView, down bool, err error) {
	for try := 1; ; try++ {
		_, be, info, err := r.engineBackend(ctx, engine)
		if err != nil {
			return v, true, err
		}
		v = engineView{be: be, identity: info.Identity}
		if v.conts, err = be.List(ctx, r.nodeLabels()); err != nil {
			return v, false, err
		}
		if !needsProof(recs, v.conts, v.identity) {
			return v, false, nil
		}
		v.conts, err = provenList(ctx, be, v.identity, r.nodeLabels())
		if !errors.Is(err, errEngineChanged) || try > 1 {
			return v, false, err
		}
		r.engineMu.Lock()
		r.conns[engine].info = nil // read which engine it is, then look again
		r.engineMu.Unlock()
	}
}

// saveHomes stores the identity of v as the home engine of each den of recs that has a container there, and sets
// it in recs. Only this proof changes a home engine.
func (r *Runner) saveHomes(ctx context.Context, recs []store.Record, v engineView) (map[string]string, error) {
	has, changed := containerDens(v.conts), map[string]string{}
	for i := range recs {
		if !has[recs[i].ID] || recs[i].HomeEngine == v.identity {
			continue
		}
		if err := r.store.SetHomeEngine(ctx, recs[i].ID, v.identity); err != nil {
			return changed, err
		}
		recs[i].HomeEngine = v.identity
		changed[recs[i].ID] = v.identity
	}
	return changed, nil
}

func (r *Runner) denLabels(id string) map[string]string {
	return map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.nodeID, backend.LabelDen: id}
}

// locate asks the engine in use for the containers of rec. home: it is proven to be the home engine of rec.
func (r *Runner) locate(ctx context.Context, be backend.Backend, rec store.Record) (conts []backend.Container, home bool, err error) {
	if rec.HomeEngine != "" {
		conts, err = provenList(ctx, be, rec.HomeEngine, r.denLabels(rec.ID))
		if !errors.Is(err, errEngineChanged) {
			return conts, err == nil, err
		}
	}
	conts, err = be.List(ctx, r.denLabels(rec.ID))
	return conts, false, err
}

// checkHome answers 409 engine_other for a den elsewhere. identity is the engine in use.
func (r *Runner) checkHome(ctx context.Context, be backend.Backend, identity string, rec store.Record) error {
	if rec.HomeEngine != "" && rec.HomeEngine == identity {
		return nil
	}
	conts, home, err := r.locate(ctx, be, rec)
	if err != nil {
		return err
	}
	if len(conts) > 0 || home || neverCreated(rec, r.isCreating(rec.ID)) {
		return nil
	}
	return engineOther(rec)
}

// provenGone returns nil when no engine has the container of rec any more. Every path that found no container calls
// it before it says so or forgets the den.
func (r *Runner) provenGone(ctx context.Context, be backend.Backend, rec store.Record) error {
	conts, home, err := r.locate(ctx, be, rec)
	switch {
	case err != nil:
		return err
	case len(conts) > 0:
		return conflict("the runtime shows the container of den %s again. Try again", rec.Name)
	case home || neverCreated(rec, false):
		return nil
	}
	return engineOther(rec)
}

// notElsewhere refuses a change of a den elsewhere that needs no engine. A den whose engine does not answer passes.
func (r *Runner) notElsewhere(ctx context.Context, rec store.Record) error {
	if _, err := r.denBackend(ctx, rec); isEngineOther(err) {
		return err
	}
	return nil
}

// identityInUse is the identity of the engine that the runtime engine uses now, "" when it has none.
func (r *Runner) identityInUse(ctx context.Context, engine string) string {
	_, _, info, _ := r.engineBackend(ctx, engine)
	return info.Identity
}

func (r *Runner) isCreating(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.creating[id] != nil
}

func (r *Runner) creatingDens() map[string]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]bool, len(r.creating))
	for id := range r.creating {
		out[id] = true
	}
	return out
}

// Forget removes a den elsewhere from Knoll only (DELETE /api/v1/dens/{id}?forget=true): its record, ports and
// entrances. It deletes nothing in an engine. A den that Knoll can delete is refused.
func (r *Runner) Forget(ctx context.Context, id string) error {
	rec, err := r.deletable(ctx, id)
	if err != nil {
		return err
	}
	unlock := r.lock(id)
	defer unlock()
	if r.isCreating(id) {
		return conflict("den %s is still being created", rec.Name)
	}
	_, be, _, err := r.engineBackend(ctx, rec.Engine)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return r.forgetUnreachable(ctx, rec, err)
	}
	conts, home, err := r.locate(ctx, be, rec)
	if err != nil {
		return err
	}
	if len(conts) > 0 || home || neverCreated(rec, false) {
		return conflict("den %s is not in another engine: the runtime that Knoll uses now is its engine. Delete the den without forget (knoll den rm)", rec.Name)
	}
	if err := r.forgetRecord(ctx, id); err != nil {
		return err
	}
	r.log.Info("removed a den of another engine from knoll only; its container stays there", "den", id, "name", rec.Name, "engine", rec.Engine)
	// The other engine reconciles again when it answers: then its container comes back as a den. The runner can
	// still take it for the engine in use, when another one answers at its endpoint since the last info.
	r.engineMu.Lock()
	c := r.conns[rec.Engine]
	for key := range c.reconciled {
		if key != c.key() || key == "identity "+rec.HomeEngine {
			delete(c.reconciled, key)
		}
	}
	r.engineMu.Unlock()
	r.recoverClonesSoon() // a clone that waited for that engine
	return nil
}

// forgetRecord deletes a den from knoll.db, with its ports and entrances, and nothing in an engine.
func (r *Runner) forgetRecord(ctx context.Context, id string) error {
	if err := r.store.Delete(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	r.entrancesDenDeleted(id)
	r.forget(id)
	r.act.MarkDeleted(id)
	return nil
}

// otherEngines counts the visible dens elsewhere for each engine option, by home engine.
func (r *Runner) otherEngines(ctx context.Context, recs []store.Record) (map[string][]model.OtherEngine, error) {
	type key struct{ engine, home string }
	dens := map[key]int{}
	for _, rec := range recs {
		if rec.EngineOther && visible(ctx, rec) {
			dens[key{rec.Engine, rec.HomeEngine}]++
		}
	}
	if len(dens) == 0 {
		return nil, nil
	}
	endpoints, err := r.store.EngineEndpoints(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]model.OtherEngine{}
	for k, n := range dens {
		out[k.engine] = append(out[k.engine], model.OtherEngine{Dens: n, Endpoint: endpoints[k.home]})
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b model.OtherEngine) int {
			return cmp.Or(cmp.Compare(b.Endpoint, a.Endpoint), b.Dens-a.Dens) // without an endpoint last
		})
	}
	return out, nil
}
