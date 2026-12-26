package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const msgCloneInRelay = "clones into a node come through the relay"

// Times of incoming clones. Tests shorten them.
var (
	cloneIdleTimeout = 10 * time.Minute // no call and no byte: the partial clone goes
	cloneReapEvery   = time.Minute
)

// Hooks of the clone journal races. Tests run a recovery pass, or end a clone, in them.
var (
	cloneRowStored = func(string) {} // a clone stored its first journal row
	cloneScanned   = func(string) {} // a recovery pass read the row of a clone and did not decide yet
)

// cloneIn is an incoming clone of this process, between prepare and finish.
type cloneIn struct {
	m        model.CloneManifest
	d        cloneData
	caller   activity.Caller
	ctx      context.Context
	cancel   context.CancelFunc
	op       *createOp
	doneOnce sync.Once
	tracker  *engine.Tracker
	recv     sync.Mutex // one section or finish at a time
	// retag is the image of the den when it differs from m.ImageRef (an import): the
	// loaded image gets this tag and loses m.ImageRef.
	retag string

	// Under Runner.mu.
	last     time.Time // the last call or byte
	waiting  bool      // a prepare or a finish call runs: no byte comes, and the reaper waits
	sections map[string]model.CloneSection
}

func (in *cloneIn) end() { in.doneOnce.Do(func() { close(in.op.done) }) }

// expected lists the sections of the clone, in order.
func (in *cloneIn) expected() []string {
	var out []string
	if in.d.RootFS == model.RootFSKeep {
		out = append(out, model.CloneSectionRootFS)
	}
	if in.d.HomeVolume {
		out = append(out, model.CloneSectionHome)
	}
	return out
}

// cloneInScope checks that a call about incoming clone id came through the
// relay with the grant of that id.
func cloneInScope(ctx context.Context, id string) (string, error) {
	link, ok := LinkFromContext(ctx)
	if !ok || link == "" || !model.ValidDenID(id) || cloneGrant(ctx) != id {
		return "", errorf(model.ErrForbidden, msgCloneInRelay)
	}
	return link, nil
}

// cloneInCall returns the incoming clone id and marks the time of the call; done marks its end.
func (r *Runner) cloneInCall(ctx context.Context, id string) (*cloneIn, func(), error) {
	if _, err := cloneInScope(ctx, id); err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.clonesIn[id]
	if in == nil {
		return nil, nil, errorf(model.ErrForbidden, msgCloneInRelay)
	}
	in.last = time.Now()
	return in, func() {
		r.mu.Lock()
		in.last = time.Now()
		r.mu.Unlock()
	}, nil
}

// PrepareCloneIn is POST /api/v1/clones: it checks the clone again on this
// node and stores its record in state creating.
func (r *Runner) PrepareCloneIn(ctx context.Context, m model.CloneManifest) (model.Den, error) {
	link, err := cloneInScope(ctx, m.CloneID)
	if err != nil {
		return model.Den{}, err
	}
	if m.RootFS == model.RootFSKeep {
		if err := cloneImageRef(m.ImageRef, m.CloneID); err != nil {
			return model.Den{}, err
		}
	}
	b, _, err := r.prepareIn(ctx, link, m, "")
	return b, err
}

// prepareIn checks an incoming copy of a den (a clone from another node, or an import) on this node,
// stores its record in state creating and its journal row. retag: see cloneIn.retag.
func (r *Runner) prepareIn(ctx context.Context, link string, m model.CloneManifest, retag string) (model.Den, *cloneIn, error) {
	if _, err := r.store.Get(ctx, m.CloneID); err == nil {
		return model.Den{}, nil, conflict("a den with the id %s exists on this node", m.CloneID)
	}
	if forgotten, err := r.store.Forgotten(ctx, m.CloneID); err != nil {
		return model.Den{}, nil, err
	} else if forgotten {
		return model.Den{}, nil, conflict("the id %s is the id of a den that was removed from Knoll only, and can come back", m.CloneID)
	}
	if r.act.Known(m.CloneID) {
		return model.Den{}, nil, conflict("the id %s is the id of a deleted den whose activity log this node keeps", m.CloneID)
	}
	ports, err := checkCloneManifest(m)
	if err != nil {
		return model.Den{}, nil, err
	}
	labels := m.Den.Labels
	name := m.Den.Name
	if labels[labelCloneAutoName] == "1" {
		if taken, err := r.store.NameExists(ctx, name); err != nil {
			return model.Den{}, nil, err
		} else if taken {
			if name, err = r.cloneName(ctx, strings.TrimSuffix(name, "-copy")); err != nil {
				return model.Den{}, nil, err
			}
		}
	}
	cr := model.CloneRequest{Engine: m.Den.Engine, Isolation: m.Isolation, Name: name, Resources: m.Den.Resources, RootFS: m.RootFS}
	if cr.Isolation == model.RuntimeAuto {
		cr.Isolation = ""
	}
	// Without a request (the relay sets it), the source node may only raise the isolation of the target default.
	srcIsolation := ""
	if cr.Isolation == "" && m.Den.Isolation == model.RuntimeRunsc {
		srcIsolation = model.RuntimeRunsc
	}
	src := model.CloneSource{
		Den: model.Den{ID: m.Source, Name: cloneFromName(m), Kind: m.Den.Kind, Image: m.Den.Image,
			Isolation: srcIsolation, Resources: m.Den.Resources, State: model.StateStopped},
		LinkScoped: true, Arch: m.Arch, HomeVolume: m.HomeVolume,
		ImageBytes: m.Bytes[model.CloneSectionRootFS], HomeBytes: m.Bytes[model.CloneSectionHome],
	}
	p, err := r.planClone(ctx, src, cr, false)
	if err != nil {
		return model.Den{}, nil, err
	}
	if need := m.Bytes[model.CloneSectionRootFS]; m.RootFS == model.RootFSKeep {
		if free := hostinfo.DiskFree(r.cloneArchivePath(m.CloneID)); free > 0 && uint64(need) > free {
			p.block(model.CloneProblemDisk, fmt.Sprintf("The image archive of the clone needs about %d MB in the Knoll folder of this node; %d MB are free.",
				need>>20, free>>20), "", p.engine)
		}
	}
	if len(p.plan.Blockers) > 0 {
		return model.Den{}, nil, problemError(p.plan.Blockers[0])
	}
	rec := store.Record{
		Den: model.Den{
			ID: m.CloneID, Name: p.plan.Name, NodeID: r.nodeID, Kind: m.Den.Kind, Engine: p.engine, Isolation: p.plan.Isolation,
			Image: m.Den.Image, State: model.StateCreating, Resources: p.res, CreatedAt: time.Now().UTC(),
			Labels: userLabels(labels), DeleteOnStop: m.Den.DeleteOnStop,
		},
		Env: m.Env, Managed: m.Managed, HomeEngine: homeNone,
	}
	if m.RootFS == model.RootFSKeep {
		rec.ContainerImage = cmp.Or(retag, m.ImageRef)
	} else {
		rec.Image = p.baseImage
	}
	if m.Den.Display != nil {
		d := *m.Den.Display
		rec.Display = &d
	}
	if rec.Kind == model.KindDesktop {
		rec.VNCPassword = newVNCPassword()
		if rec.Display == nil {
			rec.Display = &model.Display{Width: defaultWidth, Height: defaultHeight}
		}
	}
	setLink(ctx, &rec)
	d := cloneData{Name: rec.Name, TargetEngine: p.engine, LinkID: link, RootFS: m.RootFS, HomeVolume: m.HomeVolume, CommitRef: m.ImageRef,
		HomesKnown: true, TargetHome: p.info.Identity}
	raw, _ := json.Marshal(d)
	row := store.Clone{ID: rec.ID, SourceID: m.Source, Direction: store.CloneIn, Phase: phasePrepared, Data: raw}
	ictx, cancel := context.WithCancel(r.ctx)
	in := &cloneIn{m: m, d: d, caller: activity.CallerFrom(ctx), ctx: ictx, cancel: cancel, op: &createOp{done: make(chan struct{})},
		last: time.Now(), waiting: true, sections: map[string]model.CloneSection{}, retag: retag}
	var steps []engine.Step
	if m.RootFS == model.RootFSKeep {
		steps = append(steps, engine.Step{ID: model.CloneSectionRootFS, Label: "Receive the files outside /home/knoll", Bytes: m.Bytes[model.CloneSectionRootFS]})
	}
	if m.HomeVolume {
		steps = append(steps, engine.Step{ID: model.CloneSectionHome, Label: "Receive /home/knoll", Bytes: m.Bytes[model.CloneSectionHome]})
	}
	in.tracker = engine.NewTracker(append(steps, engine.Step{ID: "create", Label: "Start the clone", Secs: 20}))
	in.op.cancel = func() {
		cancel()
		go r.endCloneIn(rec.ID, "the clone was deleted")
	}
	// Owned before the row exists: a recovery pass (start, engine reconcile) ends the rows that no one owns.
	r.mu.Lock()
	r.clonesIn[rec.ID] = in
	r.creating[rec.ID] = in.op
	r.mu.Unlock()
	err = r.cfg.LinkGate.Insert(rec.LinkID, func() error { return r.store.InsertClone(ctx, rec, clonePorts(ports, cloneCreator(ctx)), row) })
	if err == nil {
		cloneRowStored(rec.ID)
	}
	r.mu.Lock()
	live := r.clonesIn[rec.ID] == in
	if err != nil && live {
		delete(r.clonesIn, rec.ID)
		delete(r.creating, rec.ID)
	}
	in.waiting, in.last = false, time.Now()
	r.mu.Unlock()
	if err != nil {
		cancel()
		in.end()
		if errors.Is(err, store.ErrNameTaken) {
			return model.Den{}, nil, &Error{Code: model.ErrConflict, Detail: model.CloneProblemNameTaken,
				Message: fmt.Sprintf("a den named %q exists on this node", rec.Name)}
		}
		return model.Den{}, nil, err
	}
	if !live { // an abort came before the row: nothing else removes it
		if err := r.recoverCloneID(context.WithoutCancel(ctx), rec.ID); err != nil {
			r.log.Warn("remove an incoming clone", "clone", rec.ID, "err", err)
		}
		return model.Den{}, nil, conflict("clone %s ended while it was prepared", rec.ID)
	}
	if err := r.act.Register(rec.ID, rec.Name, rec.LinkID, m.Activity); err != nil {
		r.log.Warn("cannot make the activity log of a den", "den", rec.ID, "err", err)
	}
	r.log.Info("receiving a copy of a den", "clone", rec.ID, "name", rec.Name, "from_node", m.SourceNode, "from_den", m.Source,
		"engine", p.engine, "isolation", rec.Isolation, "root_fs", m.RootFS, "import", retag != "")
	out := rec.Den
	out.Clone = in.role()
	return out, in, nil
}

func (in *cloneIn) role() *model.DenClone {
	c := &model.DenClone{Role: model.CloneRoleTarget, Peer: in.m.Source, Node: in.m.SourceNode}
	if in.m.Den.Clone != nil {
		c.JobID = in.m.Den.Clone.JobID
	}
	return c
}

// ReceiveCloneSection is PUT /api/v1/clones/{cid}/sections/{name}: body is
// zstd. It answers the decoded bytes and their SHA-256. A failure removes
// the partial clone.
func (r *Runner) ReceiveCloneSection(ctx context.Context, id, name string, body io.Reader) (model.CloneSection, error) {
	in, done, err := r.cloneInCall(ctx, id)
	if err != nil {
		return model.CloneSection{}, err
	}
	defer done()
	if !in.recv.TryLock() {
		return model.CloneSection{}, conflict("clone %s receives another section", id)
	}
	defer in.recv.Unlock()
	if err := r.sectionOrder(in, name); err != nil {
		return model.CloneSection{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(in.ctx, cancel)
	defer stop()
	s, err := r.receiveSection(ctx, in, id, name, cancelableReader(ctx, body))
	if err != nil {
		r.log.Warn("receive a clone section", "clone", id, "section", name, "err", err)
		r.endCloneIn(id, "a section failed: "+err.Error())
		return model.CloneSection{}, err
	}
	r.mu.Lock()
	in.sections[name] = s
	all := len(in.sections) == len(in.expected())
	r.mu.Unlock()
	if all {
		if err := r.putPhaseIn(ctx, id, in, phaseReceived); err != nil {
			return model.CloneSection{}, err
		}
	}
	return s, nil
}

// putPhaseIn writes the phase of incoming clone in while it lives: after an end removed the row, a write adds it again.
func (r *Runner) putPhaseIn(ctx context.Context, id string, in *cloneIn, phase string) error {
	if err := r.lockClones(ctx); err != nil { // the end removes the row under cloneMu
		return err
	}
	defer r.unlockClones()
	r.mu.Lock()
	live := r.clonesIn[id] == in
	r.mu.Unlock()
	if !live {
		return conflict("clone %s ended before its sections were stored", id)
	}
	return r.putPhase(ctx, id, in.m.Source, store.CloneIn, phase, &in.d)
}

// cancelableReader reads r until ctx ends. A request body does not see the
// context: without this, a frozen sender blocks the read, and the reaper's
// end of the clone, forever.
func cancelableReader(ctx context.Context, r io.Reader) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		_, err := io.Copy(pw, r)
		pw.CloseWithError(err)
	}()
	context.AfterFunc(ctx, func() { pr.CloseWithError(context.Cause(ctx)) })
	return pr
}

// sectionOrder checks that name is the next section of the clone.
func (r *Runner) sectionOrder(in *cloneIn, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	exp := in.expected()
	for _, n := range exp {
		if _, ok := in.sections[n]; ok {
			continue
		}
		if n != name {
			return conflict("the next section of clone %s is %s, not %q", in.m.CloneID, n, name)
		}
		return nil
	}
	return conflict("clone %s expects no section %q", in.m.CloneID, name)
}

func (r *Runner) receiveSection(ctx context.Context, in *cloneIn, id, name string, body io.Reader) (model.CloneSection, error) {
	dec, err := cloneDecoder(body)
	if err != nil {
		return model.CloneSection{}, err
	}
	defer dec.Close()
	return r.receiveRaw(ctx, in, id, name, dec, nil)
}

// receiveRaw stores the plain bytes src of section name. want (an import) is the size and SHA-256
// that the bytes must have: the image loads only after that check, and a home that differs fails.
func (r *Runner) receiveRaw(ctx context.Context, in *cloneIn, id, name string, src io.Reader, want *model.CloneSection) (model.CloneSection, error) {
	be, err := r.cloneBackend(ctx, &in.d, in.d.TargetEngine, in.d.TargetHome, id)
	if err != nil {
		return model.CloneSection{}, err
	}
	limit := cloneSectionLimit(in.m.Bytes[name])
	hc := newHashCounter()
	raw := &countingReader{ctx: ctx, r: io.TeeReader(&sectionLimit{r: src, name: name, left: limit, limit: limit}, hc), moved: func(n int64) {
		in.tracker.Received(name, n)
		r.mu.Lock()
		in.last = time.Now()
		r.mu.Unlock()
	}}
	var verify func() error
	if want != nil {
		verify = func() error {
			if _, err := io.Copy(io.Discard, raw); err != nil {
				return err
			}
			if got := hc.section(name); got.Bytes != want.Bytes || got.SHA256 != want.SHA256 {
				return &Error{Code: model.ErrBadRequest, Detail: model.DetailChecksum, Message: fmt.Sprintf(
					"the part %s of the archive has %d bytes with SHA-256 %s; its manifest says %d bytes with SHA-256 %s",
					want.Name, got.Bytes, got.SHA256, want.Bytes, want.SHA256)}
			}
			return nil
		}
	}
	start := time.Now()
	in.tracker.Begin(name)
	switch name {
	case model.CloneSectionRootFS:
		err = r.loadCloneImage(ctx, be, raw, id, in.m.ImageRef, in.retag, verify)
	case model.CloneSectionHome:
		err = r.receiveHome(ctx, be, id, in, raw)
		if err == nil && verify != nil {
			err = verify()
		}
	}
	if err == nil {
		_, err = io.Copy(io.Discard, raw) // the hash covers every byte the sender sent
	}
	if err != nil {
		in.tracker.FailActive()
		return model.CloneSection{}, err
	}
	in.tracker.Done(name)
	s := hc.section(name)
	r.log.Info("clone section received", "clone", id, "section", name, "raw_bytes", s.Bytes, "took", time.Since(start).Round(time.Millisecond))
	return s, nil
}

// retagImage moves the loaded image of an import from the tag of its archive to the tag of the den, in the engine with
// this identity.
func retagImage(ctx context.Context, be backend.Backend, identity, from, to string) error {
	if err := be.TagImage(ctx, from, to); err != nil {
		return fmt.Errorf("tag %s: %w", to, err)
	}
	if err := stillEngine(ctx, be, identity); err != nil {
		return err
	}
	if err := be.RemoveImage(ctx, from); err != nil && !errors.Is(err, backend.ErrNotFound) {
		return fmt.Errorf("remove the tag %s: %w", from, err)
	}
	return nil
}

// loadCloneImage loads the commit image of a clone from another node; a refusal or a failure leaves nothing.
// verify (an import) runs after the archive is read to its end and before the load. retag (an import) is
// the tag of the den that the loaded image moves to.
func (r *Runner) loadCloneImage(ctx context.Context, be backend.Backend, archive io.Reader, id, ref, retag string, verify func() error) error {
	path := r.cloneArchivePath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		f.Close()
		removeFile(r, path)
	}()
	a, err := checkImageArchive(io.TeeReader(archive, f), ref)
	if err != nil {
		return err
	}
	if verify != nil {
		if _, err := io.Copy(f, archive); err != nil {
			return err
		}
		if err := verify(); err != nil {
			return err
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// One load at a time: another import of an archive with the same tag cannot load over this image
	// before the retag, and the undo of a failed load cannot remove the image of another load.
	select {
	case r.img.cloneMu <- struct{}{}:
		defer func() { <-r.img.cloneMu }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if retag != "" {
		if ok, err := be.ImageExists(ctx, ref); err != nil {
			return err
		} else if ok {
			return conflict("the image %s of the archive exists on this runtime: an import of this archive runs, or a den uses it", ref)
		}
	}
	before, err := takeSnapshot(ctx, be)
	if err != nil {
		return err
	}
	tags, err := imageTags(ctx, be)
	if err != nil {
		return err
	}
	var out jobOutput
	err = loadStream(ctx, r, be, f, ref, &out, func(int64) {})
	if err == nil {
		err = r.restoreTags(ctx, be, before.identity, tags, a, ref)
	}
	if err == nil && retag != "" {
		if err = retagImage(ctx, be, before.identity, ref, retag); err != nil {
			lctx, end := r.untilSilent(ctx, be)
			_ = be.RemoveImage(lctx, retag)
			end()
		}
	}
	if err != nil {
		r.img.undo(be, before, ref, &out)
		return err
	}
	return nil
}

// receiveHome creates the clone container (once) and copies the checked home tar into its volume.
func (r *Runner) receiveHome(ctx context.Context, be backend.Backend, id string, in *cloneIn, tar io.Reader) error {
	rec, err := r.cloneInContainer(ctx, be, id, in)
	if err != nil {
		return err
	}
	checked, stop, wait := filterHomeTar(tar)
	err = be.CopyTo(ctx, rec.ContainerID, "/home", checked)
	stop()
	var refused *errHomeTar
	if ferr := wait(); errors.As(ferr, &refused) {
		return badRequest("%v", ferr)
	}
	if err != nil {
		return fmt.Errorf("write /home/knoll: %w", err)
	}
	return nil
}

// cloneInContainer creates the container of an incoming clone when it has none.
func (r *Runner) cloneInContainer(ctx context.Context, be backend.Backend, id string, in *cloneIn) (store.Record, error) {
	rec, err := r.store.Get(ctx, id)
	if err != nil {
		return rec, err
	}
	if rec.ContainerID != "" {
		return rec, nil
	}
	if in.d.RootFS == model.RootFSDrop {
		if err := r.cloneBaseImage(ctx, be, rec); err != nil {
			return rec, err
		}
	}
	return rec, r.createCloneContainer(ctx, be, &rec, in.d.HomeVolume)
}

// FinishCloneIn is POST /api/v1/clones/{cid}/finish: it compares the
// sections, then starts the clone. A mismatch or a failure removes it.
func (r *Runner) FinishCloneIn(ctx context.Context, id string, f model.CloneFinish) (model.Den, error) {
	in, done, err := r.cloneInCall(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	defer done()
	if !in.recv.TryLock() {
		return model.Den{}, conflict("clone %s still receives a section", id)
	}
	defer in.recv.Unlock()
	r.mu.Lock()
	in.waiting = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		in.waiting = false
		r.mu.Unlock()
	}()
	if err := r.compareSections(in, f); err != nil {
		r.log.Warn("clone sections differ", "clone", id, "err", err)
		r.endCloneIn(id, err.Error())
		return model.Den{}, err
	}
	rec, err := r.finishIn(ctx, in, id)
	if err != nil {
		return model.Den{}, err
	}
	from := cloneFromName(in.m)
	e := in.caller.Event(id, model.ActivityGroupLifecycle, "den.clone")
	e.Target = from
	e.Text = "Created as a clone of " + from + " on node " + in.m.SourceNode
	e.Details = map[string]any{"from_node": in.m.SourceNode, "from_den": in.m.Source, "from_name": from, "root_fs": in.d.RootFS}
	r.LogEvent(e, nil)
	r.log.Info("clone received", "clone", id, "name", rec.Name, "from_node", in.m.SourceNode)
	return rec.Den, nil
}

// finishIn starts an incoming copy whose sections are all stored and ends its journal row.
// A failure removes the copy.
func (r *Runner) finishIn(ctx context.Context, in *cloneIn, id string) (store.Record, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(in.ctx, cancel)
	defer stop()
	rec, err := r.startCloneIn(ctx, in, id)
	if err != nil {
		r.log.Warn("start an incoming clone", "clone", id, "err", err)
		r.endCloneIn(id, err.Error())
		return rec, err
	}
	if err := r.putPhase(ctx, id, in.m.Source, store.CloneIn, phaseFinished, &in.d); err != nil {
		r.log.Warn("clone journal", "clone", id, "err", err)
	}
	r.mu.Lock()
	delete(r.clonesIn, id)
	delete(r.creating, id)
	r.mu.Unlock()
	in.end()
	if err := r.store.DeleteClone(context.WithoutCancel(ctx), id); err != nil {
		r.log.Warn("clone journal", "clone", id, "err", err)
	}
	return rec, nil
}

// compareSections checks the sections the sender counted against the decoded ones.
func (r *Runner) compareSections(in *cloneIn, f model.CloneFinish) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := map[string]model.CloneSection{}
	for _, s := range f.Sections {
		sent[s.Name] = s
	}
	exp := in.expected()
	if len(sent) != len(exp) {
		return &Error{Code: model.ErrConflict, Detail: model.DetailChecksum,
			Message: fmt.Sprintf("clone %s: the sender lists %d sections, this node expects %d", in.m.CloneID, len(sent), len(exp))}
	}
	for _, n := range exp {
		got, ok := in.sections[n]
		want, sentOK := sent[n]
		if !ok || !sentOK || got.Bytes != want.Bytes || got.SHA256 != want.SHA256 {
			return &Error{Code: model.ErrConflict, Detail: model.DetailChecksum,
				Message: fmt.Sprintf("clone %s: section %s differs (sent %d bytes, received %d)", in.m.CloneID, n, want.Bytes, got.Bytes)}
		}
	}
	return nil
}

func (r *Runner) startCloneIn(ctx context.Context, in *cloneIn, id string) (store.Record, error) {
	be, err := r.cloneBackend(ctx, &in.d, in.d.TargetEngine, in.d.TargetHome, id)
	if err != nil {
		return store.Record{}, err
	}
	in.tracker.Begin("create")
	rec, err := r.cloneInContainer(ctx, be, id, in)
	if err == nil {
		err = r.startClone(ctx, be, &rec)
	}
	if err != nil {
		in.tracker.FailActive()
		return rec, err
	}
	in.tracker.Done("create")
	return rec, nil
}

// CloneStateIn is GET /api/v1/clones/{cid}.
func (r *Runner) CloneStateIn(ctx context.Context, id string) (model.CloneState, error) {
	link, err := cloneInScope(ctx, id)
	if err != nil {
		return model.CloneState{}, err
	}
	r.mu.Lock()
	in := r.clonesIn[id]
	if in != nil {
		in.last = time.Now()
	}
	r.mu.Unlock()
	if in != nil {
		return model.CloneState{ID: id, State: model.CloneStateReceiving}, nil
	}
	rec, err := r.store.Get(ctx, id)
	if err == nil && rec.LinkID == link && rec.State != model.StateCreating {
		if _, jerr := r.store.Clone(ctx, id); errors.Is(jerr, store.ErrCloneNotFound) {
			return model.CloneState{ID: id, State: model.CloneStateFinished}, nil
		}
	}
	return model.CloneState{}, notFound("no incoming clone %q on this node", id)
}

// AbortCloneIn is DELETE /api/v1/clones/{cid}: it removes a partial clone.
// A finished clone is a normal den and stays.
func (r *Runner) AbortCloneIn(ctx context.Context, id string) error {
	if _, err := cloneInScope(ctx, id); err != nil {
		return err
	}
	r.mu.Lock()
	in := r.clonesIn[id]
	r.mu.Unlock()
	if in != nil {
		r.endCloneIn(id, "the source node aborted the clone")
		return nil
	}
	row, err := r.store.Clone(ctx, id)
	if errors.Is(err, store.ErrCloneNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if row.Direction != store.CloneIn {
		return errorf(model.ErrForbidden, msgCloneInRelay)
	}
	return r.recoverClone(ctx, row)
}

// endCloneIn removes an incoming clone that did not finish.
func (r *Runner) endCloneIn(id, reason string) {
	r.mu.Lock()
	in := r.clonesIn[id]
	delete(r.clonesIn, id)
	if in != nil && r.creating[id] == in.op {
		delete(r.creating, id)
	}
	r.mu.Unlock()
	if in == nil {
		return
	}
	in.cancel()
	defer in.end()
	r.log.Info("removing an incoming clone", "clone", id, "reason", reason)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), cleanupTimeout)
	defer cancel()
	if err := r.recoverCloneID(ctx, id); err != nil {
		r.log.Warn("remove an incoming clone", "clone", id, "err", err)
	}
}

// recoverIn removes an incoming clone that did not finish.
func (r *Runner) recoverIn(ctx context.Context, row store.Clone, d *cloneData) error {
	if row.Phase != phaseFinished {
		be, err := r.recoverBackend(ctx, d, d.TargetEngine, d.TargetHome, row.ID)
		if err != nil {
			return err
		}
		if be != nil {
			ctx, end := r.whileAnswers(ctx, be)
			defer end()
			if err := r.removePartialClone(ctx, be, row.ID); err != nil {
				return err
			}
			if d.CommitRef != "" {
				removeImage(ctx, r, be, d.CommitRef)
			}
			if cause := context.Cause(ctx); isSilent(cause) {
				return cause
			}
		}
		removeFile(r, r.cloneArchivePath(row.ID))
	}
	r.log.Info("clone journal ended", "clone", row.ID, "direction", row.Direction, "phase", row.Phase)
	return r.store.DeleteClone(ctx, row.ID)
}

// watchClonesIn removes incoming clones without a call and a byte for
// cloneIdleTimeout, also while a section PUT stays open without bytes (a
// frozen sender): the end cancels that PUT.
func (r *Runner) watchClonesIn() {
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		t := time.NewTicker(cloneReapEvery)
		defer t.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-t.C:
			}
			var idle []string
			r.mu.Lock()
			for id, in := range r.clonesIn {
				if !in.waiting && time.Since(in.last) > cloneIdleTimeout {
					idle = append(idle, id)
				}
			}
			r.mu.Unlock()
			for _, id := range idle {
				r.endCloneIn(id, fmt.Sprintf("no call and no byte for %s", cloneIdleTimeout))
			}
		}
	}()
}
