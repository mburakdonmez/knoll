package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	msgCloneInRelay = "clones into a node come through the relay"
	cloneWhyFor     = time.Hour // how long this node tells why an incoming clone ended
)

var (
	// errCloneInCanceled ends a clone whose job was canceled on this node. The source node gets this text.
	errCloneInCanceled = conflict("the clone was canceled on the target node")
	// errCloneInStays answers an abort when the clone is not gone yet.
	errCloneInStays = conflict("the clone ended, and the target node still removes it")
)

// Times of incoming clones. Tests shorten them.
var (
	cloneIdleTimeout = 10 * time.Minute // no call and no byte: the partial clone goes
	cloneReapEvery   = time.Minute
	cloneAbortWait   = 20 * time.Second // an abort answers after this time, also when the removal still runs
)

// Hooks of the clone journal races. Tests run a recovery pass, or end a clone, in them.
var (
	cloneRowStored = func(string) {} // a clone stored its first journal row
	cloneScanned   = func(string) {} // a recovery pass read the row of a clone and did not decide yet
	cloneDecided   = func(string) {} // an incoming clone runs, and its journal row does not say so yet
)

// cloneIn is an incoming clone of this process, between prepare and finish. A clone from another node has a job in the
// queue of this node until its end (runCloneIn), so an update waits for it. An import has none: its request waits.
type cloneIn struct {
	m        model.CloneManifest
	d        cloneData
	caller   activity.Caller
	ctx      context.Context
	cancel   context.CancelFunc
	op       *createOp
	doneOnce sync.Once
	tracker  *engine.Tracker
	calls    chan struct{} // one prepare, section or finish at a time
	// retag is the image of the den when it differs from m.ImageRef (an import): the
	// loaded image gets this tag and loses m.ImageRef.
	retag string

	// Under Runner.mu.
	last     time.Time // the last call or byte
	busy     int       // > 0: this node works for the clone and waits for no byte, so the idle limit does not count
	sections map[string]model.CloneSection
	over     bool  // the end is decided (claimCloneIn)
	why      error // with over: why the clone ended, nil when it runs as a den
	removed  bool  // the partial clone is gone
}

// cloneWhy tells the source node why an incoming clone ended.
type cloneWhy struct {
	link string
	err  error
	at   time.Time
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
	link, err := cloneInScope(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	in := r.clonesIn[id]
	if in == nil {
		if e := r.cloneWhys[id]; e.err != nil && e.link == link {
			return nil, nil, errorf(model.ErrForbidden, "the clone ended on the target node: %v", e.err)
		}
		return nil, nil, errorf(model.ErrForbidden, msgCloneInRelay)
	}
	if in.d.LinkID != link {
		return nil, nil, errorf(model.ErrForbidden, msgCloneInRelay)
	}
	if in.why != nil {
		return nil, nil, in.why
	}
	in.last = time.Now()
	return in, func() {
		r.mu.Lock()
		in.last = time.Now()
		r.mu.Unlock()
	}, nil
}

// cloneNodeID reports whether id can stand in a title and in a log as the id of a node. It is not the form of all node ids:
// the owner of a relay can choose any id for the node in the same process.
func cloneNodeID(id string) bool {
	return id != "" && len(id) <= 64 && !strings.ContainsFunc(id, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) })
}

// PrepareCloneIn is POST /api/v1/clones: it checks the clone again on this
// node and stores its record in state creating.
func (r *Runner) PrepareCloneIn(ctx context.Context, m model.CloneManifest) (model.Den, error) {
	link, err := cloneInScope(ctx, m.CloneID)
	if err != nil {
		return model.Den{}, err
	}
	if !model.ValidDenID(m.Source) || !cloneNodeID(m.SourceNode) {
		return model.Den{}, badRequest("the clone has no valid source den and source node")
	}
	if m.RootFS == model.RootFSKeep {
		if err := cloneImageRef(m.ImageRef, m.CloneID); err != nil {
			return model.Den{}, err
		}
	}
	b, _, err := r.prepareIn(ctx, link, m, "", true)
	return b, err
}

// prepareIn checks an incoming copy of a den (a clone from another node, or an import) on this node,
// stores its record in state creating and its journal row. retag: see cloneIn.retag. job: the copy gets a job.
func (r *Runner) prepareIn(ctx context.Context, link string, m model.CloneManifest, retag string, job bool) (model.Den, *cloneIn, error) {
	if _, err := r.store.Get(ctx, m.CloneID); err == nil {
		return model.Den{}, nil, conflict("a den with the id %s exists on this node", m.CloneID)
	}
	if forgotten, err := r.store.Forgotten(ctx, m.CloneID); err != nil {
		return model.Den{}, nil, err
	} else if forgotten {
		return model.Den{}, nil, conflict("the id %s is the id of a den that this node removed or deleted, and its container can still come", m.CloneID)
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
		calls: make(chan struct{}, 1), last: time.Now(), busy: 1, sections: map[string]model.CloneSection{}, retag: retag}
	in.calls <- struct{}{}
	defer in.endCall()
	var steps []engine.Step
	if m.RootFS == model.RootFSKeep {
		steps = append(steps, engine.Step{ID: model.CloneSectionRootFS, Label: "Receive the files outside /home/knoll", Bytes: m.Bytes[model.CloneSectionRootFS]})
	}
	if m.HomeVolume {
		steps = append(steps, engine.Step{ID: model.CloneSectionHome, Label: "Receive /home/knoll", Bytes: m.Bytes[model.CloneSectionHome]})
	}
	in.tracker = engine.NewTracker(append(steps, engine.Step{ID: "create", Label: "Start the clone", Secs: 20}))
	in.op.cancel = func() { r.stopCloneIn(in, conflict("the clone was deleted")) }
	if job {
		// Before the record, the row and the work in the engine: either an update sees the job, or it refuses the clone here.
		j, err := r.enqueue(jobs.Spec{
			Kind: model.JobDenClone, Title: fmt.Sprintf("Clone %s to %s from node %s", cloneFromName(m), rec.Name, m.SourceNode),
			Engine: p.engine, Target: rec.ID, DenID: rec.ID, NoRetry: true,
			Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error { return r.runCloneIn(ctx, report, in) }),
			// Only for a job that a stop of Knoll cancels before runCloneIn starts.
			OnCancel: func() { r.cancelCloneIn(in) },
		})
		if err != nil {
			cancel()
			return model.Den{}, nil, err
		}
		in.op.cancel = func() { go r.jobs.Cancel(r.ctx, j.ID) } // the job ends the clone
	}
	// Owned before the row exists: a recovery pass (start, engine reconcile) ends the rows that no one owns.
	r.mu.Lock()
	switch {
	case in.over:
		err = in.why
	case r.clonesIn[rec.ID] != nil:
		err = conflict("this node receives clone %s already", rec.ID)
	default:
		r.clonesIn[rec.ID] = in
		r.creating[rec.ID] = in.op
	}
	r.mu.Unlock()
	if err != nil {
		if r.claimCloneIn(in, err) {
			cancel()
			in.end()
		}
		return model.Den{}, nil, err
	}
	err = r.cfg.LinkGate.Insert(rec.LinkID, func() error { return r.store.InsertClone(ctx, rec, clonePorts(ports, cloneCreator(ctx)), row) })
	if errors.Is(err, store.ErrNameTaken) {
		err = &Error{Code: model.ErrConflict, Detail: model.CloneProblemNameTaken,
			Message: fmt.Sprintf("a den named %q exists on this node", rec.Name)}
	}
	if err != nil {
		return model.Den{}, nil, r.failCloneIn(in, sourceGone(ctx, err))
	}
	cloneRowStored(rec.ID)
	r.mu.Lock()
	over, why := in.over, in.why
	in.busy--
	in.last = time.Now()
	r.mu.Unlock()
	if over { // the end waits for this call, then it removes the clone
		return model.Den{}, nil, why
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

// runCloneIn is the job of an incoming clone. The calls of the source node do the work: the job shows it until the clone
// ends, and a cancel of the job ends the clone.
func (r *Runner) runCloneIn(ctx context.Context, report func(*model.Progress), in *cloneIn) error {
	stop := reportLoop(ctx, report, in.tracker.Snapshot)
	defer stop()
	select {
	case <-in.op.done:
	case <-ctx.Done():
		r.cancelCloneIn(in)
		r.mu.Lock()
		runs := in.why == nil
		r.mu.Unlock()
		if runs { // the finish stores that the clone runs: the store is open until this job ends
			<-in.op.done
			break
		}
		select {
		case <-in.op.done:
		case <-r.closeCtx.Done(): // a stop does not wait for the engine: the next start removes the rest
		}
	}
	r.mu.Lock()
	why := in.why
	r.mu.Unlock()
	if why == errCloneInCanceled || why == ErrClosed {
		return cmp.Or(ctx.Err(), why) // a finish can meet the stop before this job is canceled
	}
	return why
}

// cancelCloneIn ends an incoming clone after a cancel of its job, by a user or by a stop.
func (r *Runner) cancelCloneIn(in *cloneIn) {
	why := errCloneInCanceled
	if r.shuttingDown() {
		why = ErrClosed
	}
	r.stopCloneIn(in, why)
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
// the partial clone. When the clone ends meanwhile, it answers at once, also when the engine does not end its call.
func (r *Runner) ReceiveCloneSection(ctx context.Context, id, name string, body io.Reader) (model.CloneSection, error) {
	in, done, err := r.cloneInCall(ctx, id)
	if err != nil {
		return model.CloneSection{}, err
	}
	defer done()
	if !in.tryCall() {
		return model.CloneSection{}, conflict("clone %s receives another section", id)
	}
	if err := r.sectionOrder(in, name); err != nil {
		in.endCall()
		return model.CloneSection{}, err
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(in.ctx, cancel)
	defer stop()
	var s model.CloneSection
	received := make(chan struct{})
	go func() {
		defer close(received)
		s, err = r.receiveSection(rctx, in, id, name, cancelableReader(rctx, body))
	}()
	select {
	case <-received:
		defer in.endCall()
	case <-in.ctx.Done():
		go func() { <-received; in.endCall() }() // the removal of the clone waits for the engine
		r.mu.Lock()
		defer r.mu.Unlock()
		return model.CloneSection{}, cmp.Or(in.why, error(ErrClosed))
	}
	if err != nil {
		r.log.Warn("receive a clone section", "clone", id, "section", name, "err", err)
		return model.CloneSection{}, r.failCloneIn(in, sourceGone(ctx, fmt.Errorf("receive the section %s: %w", name, err)))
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

// tryCall starts a call of the source node about the clone, or reports that another one runs.
func (in *cloneIn) tryCall() bool {
	select {
	case in.calls <- struct{}{}:
		return true
	default:
		return false
	}
}

func (in *cloneIn) endCall() { <-in.calls }

// cloneInWorks stops the idle limit of an incoming clone until end: the source node waits for this node.
func (r *Runner) cloneInWorks(in *cloneIn) (end func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	in.busy++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		in.busy--
		in.last = time.Now()
	}
}

// sourceGone is err, or a clear error when the source node ended its call ctx: then err is only the effect.
func sourceGone(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return conflict("the source node ended the transfer")
	}
	return err
}

// putPhaseIn writes the phase of incoming clone in while it lives: after an end removed the row, a write adds it again.
func (r *Runner) putPhaseIn(ctx context.Context, id string, in *cloneIn, phase string) error {
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(in.ctx, cancel) // the end of the clone ends the wait for the lock
	defer stop()
	err := r.lockClones(lctx) // the end removes the row under cloneMu
	if err == nil {
		defer r.unlockClones()
	}
	r.mu.Lock()
	why := in.why
	r.mu.Unlock()
	if err = cmp.Or(why, err); err != nil {
		return err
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
		err = r.loadCloneImage(ctx, be, raw, in, verify)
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
// verify (an import) runs after the archive is read to its end and before the load.
func (r *Runner) loadCloneImage(ctx context.Context, be backend.Backend, archive io.Reader, in *cloneIn, verify func() error) error {
	ref, retag := in.m.ImageRef, in.retag
	path := r.cloneArchivePath(in.m.CloneID)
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
	defer r.cloneInWorks(in)() // not during the wait above: the load of another clone can hang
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
		if !errors.Is(err, errLoadLeft) {
			r.img.undo(be, before, ref, &out)
		}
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
	defer r.cloneInWorks(in)() // a pull can take long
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
	if !in.tryCall() {
		return model.Den{}, conflict("clone %s still receives a section", id)
	}
	defer in.endCall()
	defer r.cloneInWorks(in)()
	if err := r.compareSections(in, f); err != nil {
		r.log.Warn("clone sections differ", "clone", id, "err", err)
		return model.Den{}, r.failCloneIn(in, err)
	}
	rec, err := r.finishIn(ctx, in, id)
	if err != nil {
		return model.Den{}, r.failCloneIn(in, sourceGone(ctx, err))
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
// After a failure, the caller removes the copy.
func (r *Runner) finishIn(ctx context.Context, in *cloneIn, id string) (store.Record, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(in.ctx, cancel)
	defer stop()
	rec, err := r.startCloneIn(ctx, in, id)
	if err != nil {
		r.log.Warn("start an incoming clone", "clone", id, "err", err)
		return rec, err
	}
	done, ok := r.track() // Close waits for the writes below before it closes the store
	if !ok {
		return rec, ErrClosed
	}
	defer done()
	if !r.claimCloneIn(in, nil) { // a cancel came first, and it removes the den
		return rec, in.why
	}
	cloneDecided(id)
	perr := r.putPhase(ctx, id, in.m.Source, store.CloneIn, phaseFinished, &in.d)
	derr := r.store.DeleteClone(context.WithoutCancel(ctx), id)
	if perr != nil || derr != nil {
		r.log.Warn("clone journal", "clone", id, "phase", perr, "delete", derr)
	}
	if perr != nil && derr != nil { // the next start removes the clone, so it does not run
		err := fmt.Errorf("store the end of the clone: %w", derr)
		r.mu.Lock()
		in.why = err
		r.mu.Unlock()
		in.cancel()
		r.removeCloneIn(in)
		return rec, err
	}
	r.forgetCloneIn(in)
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
	other := in != nil && in.d.LinkID != link
	receiving := in != nil && !other && in.why == nil
	if receiving {
		in.last = time.Now()
	}
	r.mu.Unlock()
	if other {
		return model.CloneState{}, errorf(model.ErrForbidden, msgCloneInRelay)
	}
	if receiving {
		return model.CloneState{ID: id, State: model.CloneStateReceiving}, nil
	}
	if runs, err := r.cloneInRuns(ctx, id, link); err == nil && runs {
		if _, jerr := r.store.Clone(ctx, id); errors.Is(jerr, store.ErrCloneNotFound) {
			return model.CloneState{ID: id, State: model.CloneStateFinished}, nil
		}
	}
	return model.CloneState{}, notFound("no incoming clone %q on this node", id)
}

// cloneInRuns reports whether id is a den of link that is not in creation: an incoming clone that finished.
func (r *Runner) cloneInRuns(ctx context.Context, id, link string) (bool, error) {
	rec, err := r.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && rec.LinkID == link && rec.State != model.StateCreating, err
}

func cloneInFinished(id string) error {
	return conflict("clone %s is finished: it is a den of this node now", id)
}

// AbortCloneIn is DELETE /api/v1/clones/{cid}: it removes a partial clone.
// A finished clone is a normal den and stays: the answer is a conflict. The answer comes after cloneAbortWait at the latest.
// Success means that the link has no den with this id on this node: the relay then forgets its creator and its tags.
func (r *Runner) AbortCloneIn(ctx context.Context, id string) error {
	link, err := cloneInScope(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, cloneAbortWait)
	defer cancel()
	r.mu.Lock()
	in := r.clonesIn[id]
	r.mu.Unlock()
	if in == nil {
		return r.abortUnowned(ctx, id, link)
	}
	if in.d.LinkID != link {
		return errorf(model.ErrForbidden, msgCloneInRelay)
	}
	r.stopCloneIn(in, conflict("the source node aborted the clone"))
	select {
	case <-in.op.done:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case in.removed:
		return nil
	case in.why == nil:
		return cloneInFinished(id)
	}
	return errCloneInStays
}

// abortUnowned answers an abort when no transfer of this process owns the clone. It removes the clone of a journal row, for
// example after a restart.
func (r *Runner) abortUnowned(ctx context.Context, id, link string) error {
	row, err := r.store.Clone(ctx, id)
	noRow := errors.Is(err, store.ErrCloneNotFound)
	if err != nil && !noRow {
		return err
	}
	var d cloneData
	if !noRow && (row.Direction != store.CloneIn || json.Unmarshal(row.Data, &d) != nil || d.LinkID != link) {
		return errorf(model.ErrForbidden, msgCloneInRelay)
	}
	if noRow || row.Phase == phaseFinished {
		if runs, err := r.cloneInRuns(ctx, id, link); err != nil {
			return err
		} else if runs {
			return cloneInFinished(id)
		}
		return nil
	}
	done, ok := r.track()
	if !ok {
		return ErrClosed
	}
	ended := make(chan error, 1)
	go func() {
		defer done()
		rctx, cancel := context.WithTimeout(r.ctx, cleanupTimeout)
		defer cancel()
		err := r.recoverUnowned(rctx, id)
		if err != nil {
			r.log.Warn("remove an incoming clone", "clone", id, "err", err)
		}
		ended <- err
	}()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
		return errCloneInStays
	}
}

// claimCloneIn decides the end of an incoming clone: why it ended, or nil when it runs as a den. Only the first call
// decides, and it reports true: its caller then ends the clone.
func (r *Runner) claimCloneIn(in *cloneIn, why error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if in.over {
		return false
	}
	in.over, in.why = true, shortReason(why)
	return true
}

// cloneReasonMax is the longest reason, in bytes, that an incoming clone keeps for its job and its answers.
const cloneReasonMax = 500

// shortReason is why with a text of at most cloneReasonMax bytes: the text can have names from an archive.
func shortReason(why error) error {
	if why == nil || len(why.Error()) <= cloneReasonMax {
		return why
	}
	const more = "..."
	d := ErrorDetail(why)
	return &Error{Code: d.Code, Detail: d.Detail, Kind: d.Kind, Engine: d.Engine,
		Message: strings.ToValidUTF8(d.Message[:cloneReasonMax-len(more)], "") + more}
}

// stopCloneIn ends an incoming clone from outside its calls. It does not wait: the removal runs in the background.
func (r *Runner) stopCloneIn(in *cloneIn, why error) {
	if r.claimCloneIn(in, why) {
		r.removeCloneInSoon(in)
	}
}

// removeCloneInSoon removes the partial clone of an incoming clone whose end is decided. A call that runs ends first: it
// could make a container after the removal. The wait has a limit, because an engine that hangs can keep the call.
func (r *Runner) removeCloneInSoon(in *cloneIn) {
	in.cancel()
	done, ok := r.track()
	if !ok {
		r.forgetCloneIn(in)
		return
	}
	go func() {
		defer done()
		limit := time.NewTimer(cleanupTimeout)
		defer limit.Stop()
		select {
		case in.calls <- struct{}{}:
			defer in.endCall()
		case <-r.ctx.Done():
		case <-limit.C:
			r.log.Warn("a call of an incoming clone does not end", "clone", in.m.CloneID)
		}
		r.removeCloneIn(in)
	}()
}

// failCloneIn ends an incoming clone in one of its calls. It returns the reason of the end: err, or the reason of an end
// that came first and made the call fail.
func (r *Runner) failCloneIn(in *cloneIn, err error) error {
	if r.claimCloneIn(in, err) {
		in.cancel()
		r.removeCloneIn(in)
	}
	return in.why
}

// removeCloneIn removes the partial clone of an incoming clone that ended. When Knoll or the runner stops, it leaves the
// rest to the recovery of the next start: a stop does not wait for the engine.
func (r *Runner) removeCloneIn(in *cloneIn) {
	defer r.forgetCloneIn(in)
	if r.shuttingDown() {
		return
	}
	id := in.m.CloneID
	r.log.Info("removing an incoming clone", "clone", id, "reason", in.why)
	ctx, cancel := context.WithTimeout(r.ctx, cleanupTimeout)
	defer cancel()
	err := r.recoverCloneID(ctx, id)
	if err != nil {
		r.log.Warn("remove an incoming clone", "clone", id, "err", err)
	}
	r.mu.Lock()
	in.removed = err == nil
	r.mu.Unlock()
}

// forgetCloneIn is the last step of an incoming clone: no recovery leaves its row alone any more, and its job ends.
func (r *Runner) forgetCloneIn(in *cloneIn) {
	r.mu.Lock()
	if id := in.m.CloneID; r.clonesIn[id] == in {
		delete(r.clonesIn, id)
		delete(r.creating, id)
		if in.why != nil {
			now := time.Now()
			maps.DeleteFunc(r.cloneWhys, func(_ string, e cloneWhy) bool { return now.Sub(e.at) > cloneWhyFor })
			r.cloneWhys[id] = cloneWhy{link: in.d.LinkID, err: in.why, at: now}
		}
	}
	r.mu.Unlock()
	in.end()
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
			var idle []*cloneIn
			r.mu.Lock()
			for _, in := range r.clonesIn {
				if !in.over && in.busy == 0 && time.Since(in.last) > cloneIdleTimeout {
					in.over, in.why = true, conflict("no call and no byte for %s", cloneIdleTimeout)
					idle = append(idle, in)
				}
			}
			r.mu.Unlock()
			for _, in := range idle {
				r.removeCloneInSoon(in)
			}
		}
	}()
}
