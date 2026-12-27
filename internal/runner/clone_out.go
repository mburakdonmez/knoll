package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"runtime"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Manifest labels from the source node; the target strips them.
const (
	labelCloneFromName = "knoll.clone.from-name" // the source name, for the log of the clone
	labelCloneAutoName = "knoll.clone.auto-name" // "1": the name is a default; the target may add -2, -3, ...
)

// cloneAbortLimit is the time of the call that aborts a clone on its target node. It is longer than cloneAbortWait of the
// target. Tests shorten it.
var cloneAbortLimit = 30 * time.Second

// cloneReadTimeout ends a section whose engine gives no byte for this time. The idle limit of the target node comes first,
// and its answer cannot arrive while the call waits for this read. Tests shorten it.
var cloneReadTimeout = cloneIdleTimeout + time.Minute

// cloneOut is POST /api/v1/dens/{id}/clone to another node: the relay
// granted clone id grant on node cr.Node.
func (r *Runner) cloneOut(ctx context.Context, id string, cr model.CloneRequest, grant string) (model.CloneResponse, error) {
	if r.cfg.Clones == nil {
		return model.CloneResponse{}, errorf(model.ErrUnavailable, "this node has no relay link")
	}
	if !model.ValidDenID(grant) {
		return model.CloneResponse{}, badRequest("invalid clone grant %q", grant)
	}
	if cr.Node == "" {
		return model.CloneResponse{}, badRequest("node is empty: the relay sent a clone grant without a target node")
	}
	if err := r.notSnapshotting(id, true); err != nil {
		return model.CloneResponse{}, err
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.CloneResponse{}, err
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return model.CloneResponse{}, err
	}
	src, err := r.cloneSource(ctx, rec, be)
	if err != nil {
		return model.CloneResponse{}, err
	}
	p, err := sourcePlan(src, cr)
	if err != nil {
		return model.CloneResponse{}, err
	}
	if src.HomeVolume && src.HomeBytes > 0 {
		_, _, info, err := r.engineBackend(ctx, rec.Engine)
		if err != nil {
			return model.CloneResponse{}, err
		}
		if free := r.engineDiskFreeMB(rec.Engine, info); free > 0 && src.HomeBytes > int64(free)<<20 {
			p.block(model.CloneProblemDisk, fmt.Sprintf("The copy of /home/knoll needs about %d MB on the %s runtime of this node; %d MB are free.",
				src.HomeBytes>>20, engineName(rec.Engine), free), "", rec.Engine)
		}
	}
	if len(p.plan.Blockers) > 0 {
		return model.CloneResponse{}, problemError(p.plan.Blockers[0])
	}
	if _, err := r.store.Get(ctx, grant); err == nil {
		return model.CloneResponse{}, conflict("a den with the id %s exists on this node", grant)
	}
	home, err := r.identityInUse(ctx, rec.Engine)
	if err != nil {
		return model.CloneResponse{}, err
	}
	name, auto := cr.Name, cr.Name == ""
	if auto {
		name = firstCloneName(rec.Name)
	}
	d := cloneData{
		Request: cr, Name: name, SourceEngine: rec.Engine, TargetEngine: cr.Engine, TargetNode: cr.Node, LinkID: rec.LinkID,
		Mode: "stop", RootFS: p.rootFS, HomeVolume: src.HomeVolume, HomesKnown: true, SourceHome: home,
	}
	if cr.Live || rec.DeleteOnStop {
		d.Mode = "live"
	}
	p.engine = rec.Engine
	p.steps(src, false)
	run := &cloneRun{id: grant, source: rec.ID, node: cr.Node, tracker: cloneTracker(p, src, rec.Engine)}
	m := r.cloneManifest(rec, src, cr, grant, name, auto, p.rootFS)
	clone := store.Record{Den: model.Den{ID: grant, Name: name, Kind: rec.Kind, State: model.StateCreating}}
	j, err := r.startCloneJob(ctx, clone, nil, d, run, jobs.Spec{
		Kind: model.JobDenClone, Title: fmt.Sprintf("Clone %s to %s on node %s", rec.Name, name, cr.Node),
		Engine: rec.Engine, Target: grant, DenID: rec.ID, NoRetry: true, Key: "clone:" + grant,
	}, func(ctx context.Context, report func(*model.Progress), d *cloneData) error {
		return r.runCloneOut(ctx, report, clone, m, run, d)
	})
	if err != nil {
		return model.CloneResponse{}, err
	}
	r.log.Info("cloning den to another node", "den", rec.ID, "name", rec.Name, "clone", grant, "node", cr.Node,
		"root_fs", p.rootFS, "mode", d.Mode, "job", j.ID)
	out := model.Den{ID: grant, Name: name, Kind: rec.Kind, State: model.StateCreating,
		Clone: &model.DenClone{Role: model.CloneRoleTarget, JobID: j.ID, Peer: rec.ID}}
	return model.CloneResponse{Job: j, Clone: out}, nil
}

// firstCloneName is the default clone name before the target node checks it.
func firstCloneName(base string) string {
	const suffix = "-copy"
	if len(base)+len(suffix) > cloneNameMax {
		base = base[:cloneNameMax-len(suffix)]
	}
	for len(base) > 0 && base[len(base)-1] == '-' {
		base = base[:len(base)-1]
	}
	return base + suffix
}

// cloneManifest describes the clone for the target node.
func (r *Runner) cloneManifest(rec store.Record, src model.CloneSource, cr model.CloneRequest, id, name string, auto bool, rootFS string) model.CloneManifest {
	res := rec.Resources
	if cr.Resources.CPUs != 0 {
		res.CPUs = cr.Resources.CPUs
	}
	if cr.Resources.MemoryMB != 0 {
		res.MemoryMB = cr.Resources.MemoryMB
	}
	labels := userLabels(rec.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[labelCloneFromName] = rec.Name
	if auto {
		labels[labelCloneAutoName] = "1"
	}
	b := model.Den{Name: name, Kind: rec.Kind, Image: rec.Image, Engine: cr.Engine, Isolation: rec.Isolation, Resources: res, Labels: labels,
		DeleteOnStop: cr.DeleteOnStop} // never the setting of the source
	if rec.Display != nil {
		dd := *rec.Display
		b.Display = &dd
	}
	settings := r.act.Defaults()
	settings.Mode = r.act.Mode(rec.ID)
	settings.ClipboardText = r.act.ClipboardText(rec.ID)
	m := model.CloneManifest{
		CloneID: id, Source: rec.ID, SourceNode: r.nodeID, Isolation: cr.Isolation, Den: b, Managed: rec.Managed, Env: maps.Clone(rec.Env),
		HomeVolume: src.HomeVolume, RootFS: rootFS, Arch: src.Arch, Ports: src.Ports, Activity: &settings,
		Bytes: map[string]int64{},
	}
	if src.HomeVolume {
		m.Bytes[model.CloneSectionHome] = max(src.HomeBytes, 0)
	}
	if rootFS == model.RootFSKeep {
		m.Bytes[model.CloneSectionRootFS] = src.ImageBytes + src.RootFSBytes
	}
	return m
}

// runCloneOut copies a den to another node: snapshot into a staging
// volume, start the source again, then prepare, send and finish through the relay.
func (r *Runner) runCloneOut(ctx context.Context, report func(*model.Progress), clone store.Record, m model.CloneManifest, run *cloneRun, d *cloneData) error {
	stop := reportLoop(ctx, report, run.tracker.Snapshot)
	defer stop()
	steps := &cloneSteps{t: run.tracker}
	start := time.Now()
	err := r.cloneOutSteps(ctx, clone, m, run, d, steps)
	if err != nil {
		r.log.Warn("clone to another node failed", "clone", clone.ID, "node", run.node, "source", run.source, "err", err, "steps", steps.times)
		if r.ctx.Err() != nil {
			return err // Knoll stops: the recovery at the next start ends the clone
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), cloneAbortLimit+cleanupTimeout)
		defer cancel()
		if rerr := r.recoverCloneID(cctx, clone.ID); rerr != nil {
			r.log.Warn("clean up a failed clone", "clone", clone.ID, "err", rerr)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	r.log.Info("clone to another node done", "clone", clone.ID, "node", run.node, "source", run.source,
		"took", time.Since(start).Round(time.Millisecond), "steps", steps.times)
	return nil
}

func (r *Runner) cloneOutSteps(ctx context.Context, clone store.Record, m model.CloneManifest, run *cloneRun, d *cloneData, steps *cloneSteps) error {
	dir := store.CloneOut
	snap, err := r.snapshotSource(ctx, clone, run, d, steps, func(snap *snapshot) error {
		return r.stageHome(ctx, snap, clone.ID, d, dir, steps)
	})
	if err != nil {
		return err
	}
	r.logSnapshot(clone.ID, snap)
	m.ImageRef = d.CommitRef
	m.Den.Clone = &model.DenClone{Role: model.CloneRoleSource, JobID: d.JobID, Peer: run.source}
	if d.HomeVolume {
		m.Bytes[model.CloneSectionHome] = snap.homeSize
	}
	if d.CommitRef != "" {
		// The target limits the section to about this size: the commit size is more exact than the estimate of the plan.
		img, err := snap.srcBE.InspectImage(ctx, d.CommitRef)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", d.CommitRef, err)
		}
		m.Bytes[model.CloneSectionRootFS] = max(img.Size, m.Bytes[model.CloneSectionRootFS])
	}
	cr := r.cfg.Clones
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phasePrepared, d); err != nil {
		return err
	}
	if err := steps.run("prepare", func() error {
		b, err := cr.Prepare(ctx, d.LinkID, clone.ID, m)
		if err == nil && b.Name != "" {
			d.Name = b.Name
		}
		return err
	}); err != nil {
		return fmt.Errorf("prepare the clone on node %s: %w", run.node, err)
	}
	var sections []model.CloneSection
	send := func(step, name string, open func(context.Context) (io.ReadCloser, error)) error {
		return steps.run(step, func() error {
			ctx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			noData := fmt.Errorf("the runtime of the source den gave no data for %s", cloneReadTimeout)
			limit := time.AfterFunc(cloneReadTimeout, func() { cancel(noData) })
			defer limit.Stop()
			rc, err := open(ctx)
			limit.Stop()
			var s model.CloneSection
			if err == nil {
				defer rc.Close()
				s, err = r.sendSection(ctx, func() { cancel(nil) }, d.LinkID, clone.ID, name, &timedReader{rc, limit}, func(n int64) { run.tracker.Received(step, n) })
			}
			if err != nil && context.Cause(ctx) == noData { // err is only the effect
				err = noData
			}
			if err != nil {
				return fmt.Errorf("send %s: %w", name, err)
			}
			sections = append(sections, s)
			return nil
		})
	}
	if d.CommitRef != "" {
		if err := send("send-image", model.CloneSectionRootFS, func(ctx context.Context) (io.ReadCloser, error) {
			return snap.srcBE.SaveImage(ctx, d.CommitRef)
		}); err != nil {
			return err
		}
	}
	if d.HomeVolume {
		if err := send("send-home", model.CloneSectionHome, func(ctx context.Context) (io.ReadCloser, error) {
			return snap.srcBE.CopyFrom(ctx, d.StageID, cloneStageDir+"/knoll")
		}); err != nil {
			return err
		}
	}
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phaseSent, d); err != nil {
		return err
	}
	if err := steps.run("finish", func() error {
		_, err := cr.Finish(ctx, d.LinkID, clone.ID, model.CloneFinish{Sections: sections})
		if err == nil || ctx.Err() != nil {
			return err
		}
		// The answer may be lost after the target finished: ask it.
		if st, serr := cr.State(ctx, d.LinkID, clone.ID); serr == nil && st.State == model.CloneStateFinished {
			return nil
		}
		return err
	}); err != nil {
		return fmt.Errorf("finish the clone on node %s: %w", run.node, err)
	}
	if err := r.putPhase(ctx, clone.ID, run.source, dir, phaseFinished, d); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	cctx, end := r.whileAnswers(cctx, snap.srcBE)
	defer end()
	_ = steps.run("cleanup", func() error {
		r.removeStage(cctx, snap.srcBE, clone.ID, d)
		if d.CommitRef != "" {
			removeImage(cctx, r, snap.srcBE, d.CommitRef)
		}
		return r.store.DeleteClone(cctx, clone.ID)
	})
	return nil
}

// Encoder settings of clone sections (docs/ARCHITECTURE.md).
func cloneEncoder(w io.Writer, level zstd.EncoderLevel) (*zstd.Encoder, error) {
	return zstd.NewWriter(w, zstd.WithEncoderLevel(level),
		zstd.WithEncoderConcurrency(min(4, runtime.GOMAXPROCS(0))))
}

// The first block of a section picks its encoder level. Below cloneMinRatio
// the bytes are compressed already (the gzip layers of docker save, media,
// archives): the strong level then only costs CPU, and the fastest one keeps
// the same wire format.
const (
	cloneProbeBytes = 4 << 20
	cloneMinRatio   = 1.05
)

// cloneLevel is the encoder level of a section that starts with first.
func cloneLevel(first []byte) zstd.EncoderLevel {
	if len(first) == 0 {
		return zstd.SpeedBetterCompression
	}
	n := &byteCounter{w: io.Discard}
	enc, err := zstd.NewWriter(n, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return zstd.SpeedBetterCompression
	}
	_, _ = enc.Write(first)
	if enc.Close() != nil || float64(len(first)) >= cloneMinRatio*float64(n.n) {
		return zstd.SpeedBetterCompression
	}
	return zstd.SpeedFastest
}

func cloneDecoder(r io.Reader) (*zstd.Decoder, error) {
	return zstd.NewReader(r, zstd.WithDecoderMaxWindow(32<<20), zstd.WithDecoderConcurrency(1))
}

// hashCounter hashes and counts the raw bytes of a section.
type hashCounter struct {
	h hash.Hash
	n int64
}

func newHashCounter() *hashCounter { return &hashCounter{h: sha256.New()} }

func (c *hashCounter) Write(p []byte) (int, error) {
	c.h.Write(p)
	c.n += int64(len(p))
	return len(p), nil
}

func (c *hashCounter) section(name string) model.CloneSection {
	return model.CloneSection{Name: name, Bytes: c.n, SHA256: hex.EncodeToString(c.h.Sum(nil))}
}

// byteCounter counts the bytes written through it.
type byteCounter struct {
	w io.Writer
	n int64
}

func (c *byteCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// timedReader reads the engine. limit runs only during a read, not while the network or the target node holds up the section.
type timedReader struct {
	r     io.Reader
	limit *time.Timer
}

func (t *timedReader) Read(p []byte) (int, error) {
	t.limit.Reset(cloneReadTimeout)
	defer t.limit.Stop()
	return t.r.Read(p)
}

// sendSection streams raw as zstd to the target node and compares the
// bytes and SHA-256 that the target decoded with the raw bytes sent. stop ends the read of raw: an engine that gives no
// more bytes does not keep a send that failed.
func (r *Runner) sendSection(ctx context.Context, stop context.CancelFunc, linkID, cloneID, name string, raw io.Reader, moved func(int64)) (model.CloneSection, error) {
	pr, pw := io.Pipe()
	hc := newHashCounter()
	wire := &byteCounter{w: pw}
	start := time.Now()
	encDone := make(chan error, 1)
	level := zstd.SpeedBetterCompression
	go func() {
		src := io.TeeReader(&countingReader{ctx: ctx, r: raw, moved: moved}, hc)
		first := make([]byte, cloneProbeBytes)
		n, err := io.ReadFull(src, first)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = nil
		}
		var enc *zstd.Encoder
		if err == nil {
			level = cloneLevel(first[:n])
			enc, err = cloneEncoder(wire, level)
		}
		if err == nil {
			if _, err = enc.Write(first[:n]); err == nil {
				_, err = io.Copy(enc, src)
			}
			if cerr := enc.Close(); err == nil {
				err = cerr
			}
		}
		pw.CloseWithError(err)
		encDone <- err
	}()
	got, err := r.cfg.Clones.Send(ctx, linkID, cloneID, name, pr)
	pr.CloseWithError(errors.New("the send ended"))
	if err != nil {
		stop()
	}
	encErr := <-encDone
	if err != nil {
		return model.CloneSection{}, err
	}
	if encErr != nil {
		return model.CloneSection{}, encErr
	}
	want := hc.section(name)
	took := time.Since(start)
	r.log.Info("clone section sent", "clone", cloneID, "section", name, "level", level.String(), "raw_bytes", want.Bytes, "wire_bytes", wire.n,
		"took", took.Round(time.Millisecond), "raw_mb_per_sec", fmt.Sprintf("%.1f", float64(want.Bytes)/(1<<20)/max(took.Seconds(), 0.001)))
	if got.Bytes != want.Bytes || got.SHA256 != want.SHA256 {
		return want, &Error{Code: model.ErrConflict, Detail: model.DetailChecksum,
			Message: fmt.Sprintf("section %s differs on the target node: sent %d bytes, it decoded %d", name, want.Bytes, got.Bytes)}
	}
	return want, nil
}
