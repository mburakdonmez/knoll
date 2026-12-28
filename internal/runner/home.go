package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// The home engine of a den is the engine that has its container (docs/ARCHITECTURE.md, "Home engine of a den").
// Another engine can answer at the same endpoint, or after a change of the endpoint. The containers are not there,
// but nobody removed them. So Knoll reads a missing container as "removed" only in the home engine.

// Values of Record.HomeEngine that are no identity. "" is a den of Knoll 0.3.1 whose container no newer version saw:
// Knoll never saves it.
const (
	homeNone    = "none"    // Knoll made no container for this den, in no engine
	homeUnknown = "unknown" // an engine without an identity was asked for the container, or showed it
)

// homeMark is the HomeEngine of a den whose container is in the engine with this identity.
func homeMark(identity string) string { return cmp.Or(identity, homeUnknown) }

// homeSaved is for tests: the home engine of a new den is saved, and the engine was not asked for a container yet.
var homeSaved = func(context.Context, string) {}

// homeIdentity is the identity of the home engine of rec, "" when it is not known.
func homeIdentity(rec store.Record) string {
	if rec.HomeEngine == homeNone || rec.HomeEngine == homeUnknown {
		return ""
	}
	return rec.HomeEngine
}

// errEngineChanged: another engine than before answers at the endpoint. Nothing that it said counts.
var errEngineChanged = fmt.Errorf("%w: another engine answers at its endpoint now", backend.ErrUnavailable)

// engineOtherText is the error of a den whose container is in another engine. Team members read it: no endpoint.
func engineOtherText(rec store.Record) string {
	if rec.ContainerID == "" && homeIdentity(rec) == "" { // for example a den of Knoll 0.3.1
		return "The creation of this den was interrupted. Knoll does not know if a container of the den exists, so it cannot delete it. " +
			"Remove the den from Knoll only (knoll den rm --forget), and create it again."
	}
	if rec.Engine == model.EngineBuiltin {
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
	info, err := ask(ctx, readLimit, be.Info)
	if err != nil || info.Identity == "" || info.Identity == known {
		return info, err
	}
	again, err := ask(ctx, readLimit, be.Info)
	if err != nil {
		return backend.EngineInfo{}, err
	}
	if again.Identity != info.Identity {
		again.Identity = ""
	}
	return again, nil
}

// stillEngine makes sure that be still leads to the engine with this identity: one socket path can lead to another
// engine from one call to the next. "" proves nothing.
func stillEngine(ctx context.Context, be backend.Backend, identity string) error {
	if identity == "" {
		return nil
	}
	info, err := ask(ctx, readLimit, be.Info)
	if err == nil && info.Identity != identity {
		return errEngineChanged
	}
	return err
}

// isHelper reports whether c is a container that Knoll made for a job: the stage of a clone, an encoder or a gVisor
// check. It is never the container of a den, also when its image has the labels of one. A clone made by Knoll 0.3.0
// has the label of its commit image: its name tells that it is a den.
func isHelper(c backend.Container) bool {
	return c.Name != "knoll-"+c.Labels[backend.LabelDen] &&
		slices.ContainsFunc(helperMarks, func(k string) bool { return c.Labels[k] != "" })
}

var helperMarks = []string{labelClone, labelRecorder, labelRecording, labelGVisorCheck}

// helperLabels are the labels of a helper container: own, and an empty value for each other knoll.* label that the
// container could take from its image.
func helperLabels(own map[string]string) map[string]string {
	out := map[string]string{backend.LabelManaged: "", backend.LabelNode: "", backend.LabelDen: ""}
	for _, k := range imageLabelsCleared {
		out[k] = ""
	}
	maps.Copy(out, own)
	return out
}

// listDens lists den containers.
func listDens(ctx context.Context, be backend.Backend, labels map[string]string) ([]backend.Container, error) {
	conts, err := ask(ctx, readLimit, func(ctx context.Context) ([]backend.Container, error) { return be.List(ctx, labels) })
	return slices.DeleteFunc(conts, isHelper), err
}

// createContainer makes the container of rec and saves its id. Before that it saves the home engine, read from the
// connection that makes the container. So a stop of Knoll or a failed write never leaves a container that knoll.db
// does not know about (homeNone).
func (r *Runner) createContainer(ctx context.Context, be backend.Backend, rec *store.Record, spec backend.Spec) error {
	info, err := stableInfo(ctx, be, "")
	if err != nil {
		return err
	}
	rec.HomeEngine = homeMark(info.Identity)
	// A canceled write can be saved and still give an error.
	if err = r.store.SetHomeEngine(context.WithoutCancel(ctx), rec.ID, rec.HomeEngine); err == nil {
		homeSaved(ctx, rec.ID)
		err = ctx.Err()
	}
	if err != nil { // the engine got no create call, so it cannot have a container
		r.saveNoHome(context.WithoutCancel(ctx), rec)
		return err
	}
	id, err := be.Create(ctx, spec)
	if err != nil {
		// Only an answer of the engine proves that no container comes. After a cancel or a lost connection the engine can
		// still finish the call, so a list proves nothing.
		if errors.Is(err, backend.ErrUnavailable) || ctx.Err() != nil {
			return fmt.Errorf("create container: %w", err)
		}
		if conts, lerr := provenList(ctx, be, info.Identity, r.denLabels(rec.ID)); lerr == nil && len(conts) == 0 && ctx.Err() == nil {
			r.saveNoHome(ctx, rec)
		}
		return fmt.Errorf("create container: %w", err)
	}
	rec.ContainerID = id
	return r.store.SetCreated(ctx, *rec)
}

// saveNoHome stores that no engine has a container of rec.
func (r *Runner) saveNoHome(ctx context.Context, rec *store.Record) {
	rec.HomeEngine = homeNone
	if err := r.store.SetHomeEngine(ctx, rec.ID, homeNone); err != nil {
		r.log.Warn("store that a den has no container", "den", rec.ID, "err", err)
	}
}

// provenList lists den containers and makes sure that the engine with this identity gave the list. "" proves nothing.
func provenList(ctx context.Context, be backend.Backend, identity string, labels map[string]string) ([]backend.Container, error) {
	if err := stillEngine(ctx, be, identity); err != nil {
		return nil, err
	}
	conts, err := listDens(ctx, be, labels)
	if err != nil {
		return nil, err
	}
	return conts, stillEngine(ctx, be, identity)
}

// neverCreated reports whether rec has no container in any engine: its creation ended before that. Knoll 0.3.1
// saved no homeNone: there only the error of the creation tells it.
func neverCreated(rec store.Record) bool {
	return rec.ContainerID == "" && (rec.HomeEngine == homeNone ||
		rec.HomeEngine == "" && rec.State == model.StateError && rec.Error != msgInterrupted)
}

// elsewhere reports whether the container of rec is in another engine than the one with this identity, or can be
// there. has tells that the engine shows a container of rec. A creation of this process (creating) shows as one.
func elsewhere(rec store.Record, has bool, identity string, creating bool) bool {
	home := rec.HomeEngine != "" && rec.HomeEngine == identity
	return !has && !home && !creating && !neverCreated(rec)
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

// syncConts lists the containers of this node on be, for a sync of recs (dens of that engine). When the sync can
// conclude something that a wrong engine makes false, the identity is proven.
func (r *Runner) syncConts(ctx context.Context, be backend.Backend, identity string, recs []store.Record) ([]backend.Container, error) {
	conts, err := listDens(ctx, be, r.nodeLabels())
	if err != nil || !needsProof(recs, conts, identity) {
		return conts, err
	}
	return provenList(ctx, be, identity, r.nodeLabels())
}

// view is what engine tells about recs (dens of that engine). down: the engine is away or silent. A slow engine gives
// errNoAnswer and its identity, and so does one whose dens the looks sync (lookLists): its dens keep the state that is known.
func (r *Runner) view(ctx context.Context, engine string, recs []store.Record) (v engineView, down bool, err error) {
	for try := 1; ; try++ {
		e, err := r.readyEngine(ctx, engine)
		if err != nil {
			return v, true, err
		}
		v = engineView{be: e.be, identity: e.info.Identity}
		if e.slow || r.lookLists(e) {
			return v, false, errNoAnswer
		}
		v.conts, err = ask(ctx, callWait, func(ctx context.Context) ([]backend.Container, error) {
			return r.syncConts(ctx, e.be, v.identity, recs)
		})
		if isSilent(err) {
			r.lateList(e)
		}
		if !errors.Is(err, errEngineChanged) || try > 1 {
			return v, false, err
		}
		r.engineMu.Lock()
		r.conns[e.id].info = nil // read which engine it is, then look again
		r.engineMu.Unlock()
	}
}

// saveHomes stores the engine of v (homeMark) as the home engine of each den of recs that has a container there, and
// sets it in recs. Only this proof changes a home engine.
func (r *Runner) saveHomes(ctx context.Context, recs []store.Record, v engineView) (map[string]string, error) {
	has, changed, home := containerDens(v.conts), map[string]string{}, homeMark(v.identity)
	for i := range recs {
		if !has[recs[i].ID] || recs[i].HomeEngine == home {
			continue
		}
		if err := r.store.SetHomeEngine(ctx, recs[i].ID, home); err != nil {
			return changed, err
		}
		recs[i].HomeEngine = home
		changed[recs[i].ID] = home
	}
	return changed, nil
}

func (r *Runner) denLabels(id string) map[string]string {
	return map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.nodeID, backend.LabelDen: id}
}

// locate asks the engine in use for the containers of rec. home: it is proven to be the home engine of rec.
func (r *Runner) locate(ctx context.Context, be backend.Backend, rec store.Record) (conts []backend.Container, home bool, err error) {
	if identity := homeIdentity(rec); identity != "" {
		conts, err = provenList(ctx, be, identity, r.denLabels(rec.ID))
		if !errors.Is(err, errEngineChanged) {
			return conts, err == nil, err
		}
	}
	conts, err = listDens(ctx, be, r.denLabels(rec.ID))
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
	if len(conts) > 0 || home || neverCreated(rec) {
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
	case home || neverCreated(rec):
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
func (r *Runner) identityInUse(ctx context.Context, engine string) (string, error) {
	_, _, info, err := r.engineBackend(ctx, engine)
	return info.Identity, err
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
	if r.isCreating(id) {
		if _, err := r.engine(ctx, rec.Engine); isSilent(err) { // a delete is refused now, so the creation stops here
			if _, err := r.stopCreation(ctx, id); err != nil {
				return err
			}
			defer r.saveCanceled(ctx, id) // when the den stays after all
		}
	}
	unlock, err := r.lockFor(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	creating := r.isCreating(id)
	if rec, err = r.deletable(ctx, id); err != nil { // after the look, see stillCreating
		return err
	}
	if creating && rec.State == model.StateCreating {
		return conflict("den %s is still being created. Delete it without forget (knoll den rm): this stops the creation", rec.Name)
	}
	be, err := r.engineBackendNow(ctx, rec.Engine)
	if isSilent(err) {
		return r.forgetRecord(ctx, rec, true) // nothing is known about its container: the user decides
	}
	if err != nil {
		return r.forgetUnreachable(ctx, rec, err, true, false)
	}
	conts, home, err := r.locate(ctx, be, rec)
	if err != nil {
		return err
	}
	if len(conts) > 0 || home || neverCreated(rec) {
		return conflict("den %s is not in another engine: the runtime that Knoll uses now is its engine. Delete the den without forget (knoll den rm)", rec.Name)
	}
	if err := r.forgetRecord(ctx, rec, true); err != nil {
		return err
	}
	r.log.Info("removed a den of another engine from knoll only; its container stays there", "den", id, "name", rec.Name, "engine", rec.Engine)
	r.recoverClonesSoon() // a clone that waited for that engine
	return nil
}

// mayForget refuses the removal of a den from Knoll only, unless err (of engineBackendNow) proves that its engine is
// away. Each other error says nothing about the container: then nothing changes. forced: the user asked to remove the den from Knoll only. Else
// the den also stays while Knoll starts or stops the engine (acts, see actsOn).
func (r *Runner) mayForget(ctx context.Context, rec store.Record, err error, forced, acts bool) error {
	proof := awayProof(err)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case isSilent(err):
		return deleteRefused(rec)
	case proof == nil:
		return err
	case !forced && (acts || errors.Is(proof, engine.ErrBusy)):
		return engineNotReady(rec.Engine, "den %s runs on the %s runtime. The runtime starts or stops now. Wait until it ends, then delete the den again. "+
			"To remove the den from Knoll only, without its files, run knoll den rm --forget.", rec.Name, engineName(rec.Engine))
	}
	return nil
}

// forgetUnreachable forgets a den whose engine is away, see mayForget.
func (r *Runner) forgetUnreachable(ctx context.Context, rec store.Record, err error, forced, acts bool) error {
	if err := r.mayForget(ctx, rec, err, forced, acts); err != nil {
		return err
	}
	r.log.Warn("deleting den of an unreachable engine; its container stays there", "den", rec.ID, "engine", rec.Engine, "err", awayProof(err))
	return r.forgetRecord(ctx, rec, forced)
}

// forgetRecord deletes a den from knoll.db, with its ports and entrances, closes everything that is open to it, and
// deletes nothing in an engine. When its engine answers again, the container comes back as a local den (adopt). forced: see
// mayForget. Without it, the user deleted the den, so a temporary den goes when it comes back.
func (r *Runner) forgetRecord(ctx context.Context, rec store.Record, forced bool) error {
	id := rec.ID
	r.stopRecordings(id, model.StopDenStopped)
	forget := r.store.DeleteAway
	if forced {
		forget = r.store.Forget
	}
	if err := forget(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	r.closePortConns(id, 0, "", "", ReasonStopped)
	r.closeSessions(id)
	r.entrancesDenDeleted(id)
	r.forget(id)
	r.act.MarkDeleted(id)
	// Its engine reconciles again at its next answer. An engine that is not known can be any of them.
	r.engineMu.Lock()
	defer r.engineMu.Unlock()
	if c := r.conns[rec.Engine]; c != nil {
		c.forgot++
		if identity := homeIdentity(rec); identity != "" {
			delete(c.reconciled, engineKey(identity, ""))
		} else {
			clear(c.reconciled)
		}
	}
	return nil
}

// otherEngines counts the visible dens elsewhere for each engine option, by home engine. The caller of a link gets
// one count without the endpoints: these are for the operator of the node.
func (r *Runner) otherEngines(ctx context.Context, recs []store.Record) (map[string][]model.OtherEngine, error) {
	type key struct{ engine, home string }
	_, scoped := LinkFromContext(ctx)
	dens := map[key]int{}
	for _, rec := range recs {
		if rec.EngineOther && visible(ctx, rec) {
			k := key{rec.Engine, homeIdentity(rec)}
			if scoped {
				k.home = ""
			}
			dens[k]++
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
