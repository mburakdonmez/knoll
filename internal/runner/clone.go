package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Phases of the clone journal (docs/ARCHITECTURE.md, den clone). A phase
// is written when it is reached; names of what a step makes are written
// before the step makes them.
const (
	phaseStarted       = "started"
	phaseSourceStopped = "source_stopped"
	phaseSnapshotted   = "snapshotted"
	phaseSourceStarted = "source_started"
	phaseCopied        = "copied"
	phaseCreated       = "created"
	phaseVerified      = "verified"
	phasePrepared      = "prepared"
	phaseSent          = "sent"
	phaseFinished      = "finished"
	phaseReceived      = "received"
)

const (
	cloneRepository = "knoll-clone/" // commit images; image management ignores them
	labelClone      = "knoll.clone"  // commit images and staging containers
	labelImage      = "knoll.image"  // the kind of a knoll image, kept by a commit
	cloneStageDir   = "/stage"
	// cloneDiskMBps is the local copy speed of the downtime estimate: 126-250 MB/s measured on a Mac (R1, R2).
	cloneDiskMBps = 150
	cloneNameMax  = 40
)

// cloneData is the JSON of a journal row.
type cloneData struct {
	Request       model.CloneRequest `json:"request"`
	JobID         string             `json:"job_id,omitempty"`
	Name          string             `json:"name"`
	SourceEngine  string             `json:"source_engine"`
	TargetEngine  string             `json:"target_engine,omitempty"`
	TargetNode    string             `json:"target_node,omitempty"`
	LinkID        string             `json:"link_id,omitempty"`
	Mode          string             `json:"mode"` // stop or live
	RootFS        string             `json:"root_fs"`
	HomeVolume    bool               `json:"home_volume"`
	SourceRunning bool               `json:"source_running"` // the source ran when the snapshot began
	SourceStopped bool               `json:"source_stopped"` // the job stopped the source
	CommitRef     string             `json:"commit_ref,omitempty"`
	StageID       string             `json:"stage_container,omitempty"`
	StageVolume   string             `json:"stage_volume,omitempty"`
	// SourceHome and TargetHome are the identities of the two engines, "" for an engine without one. A row of
	// Knoll 0.3.1 has no HomesKnown.
	HomesKnown bool   `json:"homes_known,omitempty"`
	SourceHome string `json:"source_home,omitempty"`
	TargetHome string `json:"target_home,omitempty"`

	phase string // the phase of the row, set by putPhase
}

// cloneRun is a clone job of this process, or an export.
type cloneRun struct {
	id, source, job string
	node            string // other node (relay id), case c
	export          bool   // an export to a den archive: there is no clone den
	tracker         *engine.Tracker
}

// cloneSnap marks a source while the clone job or an export copies it.
type cloneSnap struct {
	job, clone string
	live       bool
	export     bool
}

// notSnapshotting answers 409 while a clone job copies den id. lifecycle
// is true for Start, Stop, Delete, port changes and a second clone; exec,
// files and the display are refused only during a stop copy.
func (r *Runner) notSnapshotting(id string, lifecycle bool) error {
	r.mu.Lock()
	s, ok := r.snapshotting[id]
	r.mu.Unlock()
	if !ok || (!lifecycle && s.live) {
		return nil
	}
	name := id
	if rec, err := r.store.Get(r.ctx, id); err == nil {
		name = rec.Name
	}
	if s.export {
		return &Error{Code: model.ErrConflict, Detail: model.CloneProblemState, Message: fmt.Sprintf("den %s is being copied for an export", name)}
	}
	return &Error{Code: model.ErrConflict, Detail: model.CloneProblemState,
		Message: fmt.Sprintf("den %s is being copied for a clone (job %s)", name, s.job)}
}

// fillClones sets Den.Clone of dens that take part in a clone job.
func (r *Runner) fillClones(recs []store.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range recs {
		id := recs[i].ID
		if s, ok := r.snapshotting[id]; ok && !s.export {
			c := model.DenClone{Role: model.CloneRoleSource, JobID: s.job, Peer: s.clone}
			if run := r.cloneRuns[s.clone]; run != nil {
				c.Node = run.node
			}
			recs[i].Clone = &c
		} else if run, ok := r.cloneRuns[id]; ok && run.node == "" {
			recs[i].Clone = &model.DenClone{Role: model.CloneRoleTarget, JobID: run.job, Peer: run.source}
			if recs[i].State == model.StateCreating && recs[i].Progress == nil {
				recs[i].Progress = run.tracker.Snapshot()
			}
		} else if in, ok := r.clonesIn[id]; ok {
			recs[i].Clone = in.role()
			if recs[i].State == model.StateCreating {
				recs[i].Progress = in.tracker.Snapshot()
			}
		}
	}
}

type cloneGrantKey struct{}

// WithCloneGrant carries the relay clone grant (X-Knoll-Clone-Grant) of a
// link-scoped request: the id of a clone to or from another node.
func WithCloneGrant(ctx context.Context, grant string) context.Context {
	return context.WithValue(ctx, cloneGrantKey{}, grant)
}

func cloneGrant(ctx context.Context) string {
	g, _ := ctx.Value(cloneGrantKey{}).(string)
	return g
}

// CloneGrantMissing is the answer to a clone to another node through a link
// without a relay grant: the relay is older than the node.
func CloneGrantMissing() error {
	return &Error{Code: model.ErrForbidden,
		Message: "Update the relay to Knoll v" + model.RelayFeatureSince[model.RelayFeatureClone] + " to clone between nodes"}
}

// CloneSource is GET /api/v1/dens/{id}/clone/source.
func (r *Runner) CloneSource(ctx context.Context, id string) (model.CloneSource, error) {
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.CloneSource{}, err
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return model.CloneSource{}, err
	}
	return r.cloneSource(ctx, rec, be)
}

func (r *Runner) cloneSource(ctx context.Context, rec store.Record, be backend.Backend) (model.CloneSource, error) {
	src := model.CloneSource{Den: rec.Den, LinkScoped: rec.LinkID != "", HomeBytes: -1, Ports: []model.Port{}}
	ps, err := r.store.Ports(ctx, rec.ID)
	if err != nil {
		return src, err
	}
	for i := range ps {
		ps[i].Connections = 0
	}
	src.Ports = ps
	files, err := r.store.SecretFiles(ctx, rec.ID)
	if err != nil {
		return src, err
	}
	src.SecretFiles = len(files)
	if rec.ContainerID == "" {
		return src, nil
	}
	full, err := inspect(ctx, be, rec.ContainerID)
	if errors.Is(err, backend.ErrNotFound) {
		return src, nil
	} else if err != nil {
		return src, err
	}
	src.HomeVolume = slices.Contains(full.Volumes, homeVolume(rec.ID))
	img, err := ask(ctx, readLimit, func(ctx context.Context) (backend.Image, error) {
		return be.InspectImage(ctx, cmp.Or(full.ImageID, full.Image))
	})
	if err == nil {
		src.Arch, src.ImageBytes = img.Arch, img.Size
	} else {
		r.log.Warn("inspect the image of a clone source", "den", rec.ID, "err", err)
	}
	du, err := be.DiskUsage(ctx)
	if err != nil {
		r.log.Warn("disk usage of a clone source", "den", rec.ID, "err", err)
	}
	src.RootFSBytes = du.ContainerRW[full.ID]
	if !src.HomeVolume {
		src.HomeBytes = 0
	} else if n, ok := du.VolumeSize[homeVolume(rec.ID)]; ok {
		src.HomeBytes = n
	} else if full.Running {
		src.HomeBytes = homeDU(ctx, be, full.ID)
	}
	return src, nil
}

// homeDU measures /home/knoll in a running container (-1: unknown).
func homeDU(ctx context.Context, be backend.Backend, cid string) int64 {
	out := &capped{max: 256}
	res, err := be.Exec(ctx, cid, backend.ExecOptions{Cmd: []string{"du", "-sb", knollHome}, User: "0", Stdout: out, Timeout: 30 * time.Second})
	if err != nil || res.ExitCode != 0 {
		return -1
	}
	f := strings.Fields(out.String())
	if len(f) == 0 {
		return -1
	}
	n, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// CheckClone is POST /api/v1/clones/check on the target node: the plan of a
// clone of req.Source to this node.
func (r *Runner) CheckClone(ctx context.Context, req model.CloneCheckRequest) (model.ClonePlan, error) {
	same := false
	if model.ValidDenID(req.Source.Den.ID) {
		if rec, err := r.store.Get(ctx, req.Source.Den.ID); err == nil && visible(ctx, rec) {
			same = true
		}
	}
	p, err := r.planClone(ctx, req.Source, req.Request, same)
	return p.plan, err
}

// clonePlanned is a plan with what the clone needs on the target engine.
type clonePlanned struct {
	plan      model.ClonePlan
	engine    string
	be        backend.Backend
	info      backend.EngineInfo
	res       model.Resources
	baseImage string // RootFSDrop: the image the clone starts from
	rootFS    string
	stopCopy  bool
}

func (p *clonePlanned) block(code, msg string, kind model.DenKind, eng string) {
	p.plan.Blockers = append(p.plan.Blockers, model.CloneProblem{Code: code, Message: msg, Kind: kind, Engine: eng})
}

func (p *clonePlanned) warn(code, msg string) {
	p.plan.Warnings = append(p.plan.Warnings, model.CloneProblem{Code: code, Message: msg})
}

// planClone checks a clone of src to this node; same is true when src is a
// den of this node.
func (r *Runner) planClone(ctx context.Context, src model.CloneSource, cr model.CloneRequest, same bool) (clonePlanned, error) {
	b := src.Den
	p, err := sourcePlan(src, cr)
	if err != nil {
		return p, err
	}
	if !same && !src.LinkScoped {
		p.block(model.CloneProblemNeedsRelay, "This den is local to this machine. Clone it on this machine, or create it through a team.", "", "")
	}
	eng := cr.Engine
	if eng == "" && same {
		eng = b.Engine
	}
	name := cr.Name
	if name != "" {
		taken, err := r.store.NameExists(ctx, name)
		if err != nil {
			return p, err
		}
		if taken {
			p.block(model.CloneProblemNameTaken, fmt.Sprintf("A den named %q exists on this node.", name), "", "")
		}
	} else {
		var err error
		if name, err = r.cloneName(ctx, b.Name); err != nil {
			return p, err
		}
	}
	p.plan.Name = name
	id, be, info, err := r.engineBackend(ctx, eng)
	if err != nil {
		if c := Code(err); c == model.ErrNotFound || c == model.ErrBadRequest {
			return p, err
		}
		if ctx.Err() != nil {
			return p, ctx.Err()
		}
		p.plan.Engine = eng
		p.block(model.CloneProblemEngineNotReady, err.Error(), "", eng)
		p.steps(src, same)
		return p, nil
	}
	p.engine, p.be, p.info, p.plan.Engine = id, be, info, id
	iso := cr.Isolation
	if iso == "" {
		iso = r.isolationDefault(id)
		if info.HasRuntime(b.Isolation) {
			iso = b.Isolation
		}
	}
	if rt, err := selectIsolation(iso, r.isolationDefault(id), info); err != nil {
		p.block(model.CloneProblemIsolation, err.Error(), "", id)
	} else {
		p.plan.Isolation = rt
	}
	if p.rootFS == model.RootFSKeep && src.Arch != "" && info.Arch != "" && src.Arch != info.Arch {
		p.block(model.CloneProblemArchMismatch, fmt.Sprintf("The files outside /home/knoll are built for %s; the %s runtime runs %s. Copy only /home/knoll.",
			src.Arch, engineName(id), info.Arch), "", id)
	}
	if p.rootFS == model.RootFSDrop {
		if err := p.dropImage(ctx, b); err != nil {
			return p, err
		}
	}
	res := b.Resources
	if cr.Resources.CPUs != 0 {
		res.CPUs = cr.Resources.CPUs
	}
	if cr.Resources.MemoryMB != 0 {
		res.MemoryMB = cr.Resources.MemoryMB
	}
	if p.res, err = validateResources(b.Kind, res, info); err != nil {
		p.block(model.CloneProblemResources, err.Error(), "", id)
	}
	if free := r.engineDiskFreeMB(id, info); free > 0 {
		if need := p.diskNeed(src, same && id == b.Engine); need > int64(free)<<20 {
			p.block(model.CloneProblemDisk, fmt.Sprintf("The clone needs about %d MB on the %s runtime; %d MB are free.", need>>20, engineName(id), free), "", id)
		}
	}
	if b.Kind == model.KindDesktop {
		if st, _, err := engineState(ctx, be, model.KindDesktop); err == nil && st != model.ImageReady && st != model.ImageOutdated {
			p.warn(model.CloneWarnRecording, fmt.Sprintf("Recordings of the clone need the desktop image on the %s runtime.", engineName(id)))
		}
	}
	p.steps(src, same)
	return p, nil
}

// sourcePlan starts a plan with the checks of the source.
func sourcePlan(src model.CloneSource, cr model.CloneRequest) (clonePlanned, error) {
	b := src.Den
	p := clonePlanned{rootFS: cmp.Or(cr.RootFS, model.RootFSKeep)}
	p.plan.Steps, p.plan.Blockers, p.plan.Warnings = []string{}, []model.CloneProblem{}, []model.CloneProblem{}
	if p.rootFS != model.RootFSKeep && p.rootFS != model.RootFSDrop {
		return p, badRequest("root_fs must be %q or %q (got %q)", model.RootFSKeep, model.RootFSDrop, cr.RootFS)
	}
	if b.Kind != model.KindDesktop && b.Kind != model.KindShell {
		return p, badRequest("the source has no valid kind (%q)", b.Kind)
	}
	if cr.Name != "" && !model.ValidDenName(cr.Name) {
		return p, badRequest("name must match [a-z0-9-]{1,40} (got %q)", cr.Name)
	}
	// A stop deletes a source with DeleteOnStop: it is always copied while it runs.
	p.stopCopy = b.State == model.StateRunning && !cr.Live && !b.DeleteOnStop
	switch {
	case b.State == model.StateCreating:
		p.block(model.CloneProblemState, fmt.Sprintf("%s is still being created.", b.Name), "", "")
	case b.Clone != nil && b.Clone.Role == model.CloneRoleSource:
		p.block(model.CloneProblemState, fmt.Sprintf("%s is being copied for another clone.", b.Name), "", "")
	case b.State == model.StateError && b.Error == msgContainerGone:
		p.block(model.CloneProblemState, fmt.Sprintf("%s has no container: %s.", b.Name, msgContainerGone), "", "")
	}
	if p.rootFS == model.RootFSDrop && !src.HomeVolume {
		p.block(model.CloneProblemNothingToClone, "Without the files outside /home/knoll and without a home volume, the clone is a new den: create one.", "", "")
	}
	switch {
	case src.SecretFiles > 0 && !p.stopCopy && b.DeleteOnStop:
		p.block(model.CloneProblemTemporary, fmt.Sprintf("%s has secret files, so Knoll cannot copy it while it runs, and it has Delete when stopped, "+
			"so a stop copy would delete it. Turn off Delete when stopped first (Keep this den, or knoll den set %s --rm=false).", b.Name, model.CommandArg(b.Name, b.ID)), "", "")
	case src.SecretFiles > 0 && !p.stopCopy:
		p.block(model.CloneProblemSecretFiles, fmt.Sprintf("%s has secret files that are not removed yet. Start it once, or make a stop copy.", b.Name), "", "")
	}
	return p, nil
}

// dropImage finds the base image of a RootFSDrop clone on the target engine.
func (p *clonePlanned) dropImage(ctx context.Context, b model.Den) error {
	ok, err := ask(ctx, readLimit, func(ctx context.Context) (bool, error) { return p.be.ImageExists(ctx, b.Image) })
	if err != nil {
		return err
	}
	if ok || !knollKind(b.Image, b.Kind) {
		p.baseImage = b.Image // a custom image that is missing is pulled
		return nil
	}
	st, imgs, err := engineState(ctx, p.be, b.Kind)
	if err != nil {
		return err
	}
	switch st {
	case model.ImageReady:
		p.baseImage = images.Tag(string(b.Kind))
	case model.ImageOutdated:
		p.baseImage = newestOld(imgs, b.Kind)
	default:
		p.block(model.CloneProblemImageMissing, fmt.Sprintf("The %s image is not ready on the %s runtime. Prepare it first: knoll image prepare %s",
			b.Kind, engineName(p.engine), b.Kind), b.Kind, p.engine)
	}
	return nil
}

// diskNeed is the target disk a clone needs, in bytes. A load writes the
// archive into the content store and unpacks it: twice the image.
func (p *clonePlanned) diskNeed(src model.CloneSource, sameEngine bool) int64 {
	home := max(src.HomeBytes, 0)
	if p.rootFS == model.RootFSDrop {
		return home
	}
	if sameEngine {
		return src.RootFSBytes + home
	}
	return 2*(src.ImageBytes+src.RootFSBytes) + home
}

// steps fills the steps, the transfer and the downtime of the plan.
func (p *clonePlanned) steps(src model.CloneSource, same bool) {
	b := src.Den
	keep := p.rootFS == model.RootFSKeep
	other := same && p.engine != "" && p.engine != b.Engine
	home := max(src.HomeBytes, 0)
	if p.stopCopy {
		p.plan.Steps = append(p.plan.Steps, "stop")
	}
	if keep {
		p.plan.Steps = append(p.plan.Steps, "commit")
	}
	if src.HomeVolume {
		p.plan.Steps = append(p.plan.Steps, "home")
	}
	if p.stopCopy {
		p.plan.Steps = append(p.plan.Steps, "start-source")
	}
	switch {
	case !same:
		p.plan.Steps = append(p.plan.Steps, "prepare")
		if keep {
			p.plan.Steps = append(p.plan.Steps, "send-image")
		}
		if src.HomeVolume {
			p.plan.Steps = append(p.plan.Steps, "send-home")
		}
		// The target node creates and starts the clone inside finish.
		p.plan.Steps = append(p.plan.Steps, "finish")
	case other && keep:
		p.plan.Steps = append(p.plan.Steps, "image")
	}
	if same {
		p.plan.Steps = append(p.plan.Steps, "create")
	}
	p.plan.Steps = append(p.plan.Steps, "cleanup")
	p.plan.TransferBytes = home
	if keep && (!same || other) {
		p.plan.TransferBytes += src.ImageBytes + src.RootFSBytes
	}
	if p.stopCopy {
		boot := 10
		if b.Kind == model.KindDesktop {
			boot = 30
		}
		copied := home
		if keep {
			copied += src.RootFSBytes
		}
		p.plan.DowntimeSec = 10 + int(copied/(cloneDiskMBps<<20)) + boot
		p.warn(model.CloneWarnDowntime, fmt.Sprintf("%s stops for about %d s while Knoll copies it.", b.Name, p.plan.DowntimeSec))
	}
	if b.DeleteOnStop && b.State == model.StateRunning {
		p.warn(model.CloneWarnTemporary, fmt.Sprintf("%s has Delete when stopped: a stop would delete it, so Knoll copies it while it runs.", b.Name))
	}
	if src.Den.State == model.StateRunning && !p.stopCopy {
		p.warn(model.CloneWarnLive, "Files in /home/knoll can change during the copy: a file that a program writes (a browser profile, a database) can be damaged in the clone.")
	}
	p.warn(model.CloneWarnNotCopied, "The clone gets no forwards, entrances, routes or secrets. Port settings are copied.")
	if !keep {
		p.warn(model.CloneWarnDrop, "Files outside /home/knoll are not copied: the clone starts from the image.")
	}
}

// engineDiskFreeMB is the free disk of an engine (0: unknown).
func (r *Runner) engineDiskFreeMB(id string, info backend.EngineInfo) int {
	r.engineMu.Lock()
	c := r.conns[id]
	host := ""
	if c != nil {
		host = c.host
	}
	r.engineMu.Unlock()
	return r.nodeCapacity(info, host).DiskFreeMB
}

// cloneName is the first free "<base>-copy", "<base>-copy-2", ... that fits ValidName.
func (r *Runner) cloneName(ctx context.Context, base string) (string, error) {
	for i := 1; i <= 100; i++ {
		suffix := "-copy"
		if i > 1 {
			suffix += "-" + strconv.Itoa(i)
		}
		b := base
		if len(b)+len(suffix) > cloneNameMax {
			b = strings.TrimRight(b[:cloneNameMax-len(suffix)], "-")
		}
		name := b + suffix
		if !model.ValidDenName(name) {
			continue
		}
		taken, err := r.store.NameExists(ctx, name)
		if err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return r.uniqueName(ctx)
}

// problemError is the answer of a clone call to the first blocker.
func problemError(p model.CloneProblem) error {
	code := model.ErrConflict
	switch p.Code {
	case model.CloneProblemIsolation, model.CloneProblemArchMismatch, model.CloneProblemResources,
		model.CloneProblemNothingToClone, model.CloneProblemNeedsRelay, model.CloneProblemOtherTeam:
		code = model.ErrBadRequest
	case model.CloneProblemQuota:
		code = model.ErrQuotaExceeded
	}
	return &Error{Code: code, Message: p.Message, Detail: p.Code, Kind: p.Kind, Engine: p.Engine}
}

// cloneCreator is the creator of the copied port settings.
func cloneCreator(ctx context.Context) string {
	if a := activity.CallerFrom(ctx).Actor; a.Kind == model.ActorUser && a.ID != "" {
		return a.ID
	}
	return "local"
}

// Clone is POST /api/v1/dens/{id}/clone: it checks the clone, makes the
// clone record in state creating and queues the job that copies the source.
func (r *Runner) Clone(ctx context.Context, id string, cr model.CloneRequest) (model.CloneResponse, error) {
	link, linked := LinkFromContext(ctx)
	grant := cloneGrant(ctx)
	if grant != "" && linked && link != "" {
		return r.cloneOut(ctx, id, cr, grant)
	}
	if cr.Node != "" {
		if !linked || link == "" {
			return model.CloneResponse{}, &Error{Code: model.ErrBadRequest, Detail: model.DetailNeedsRelay,
				Message: "This den is local to this machine. Clone it on this machine, or create it through a team."}
		}
		return model.CloneResponse{}, CloneGrantMissing()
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
	p, err := r.planClone(ctx, src, cr, true)
	if err != nil {
		return model.CloneResponse{}, err
	}
	if len(p.plan.Blockers) > 0 {
		return model.CloneResponse{}, problemError(p.plan.Blockers[0])
	}
	home, err := r.identityInUse(ctx, rec.Engine)
	if err != nil {
		return model.CloneResponse{}, err
	}
	clone := r.cloneRecord(ctx, rec, p, newID())
	clone.DeleteOnStop = cr.DeleteOnStop // never the setting of the source
	d := cloneData{
		Request: cr, Name: clone.Name, SourceEngine: rec.Engine, TargetEngine: p.engine, LinkID: rec.LinkID,
		Mode: "stop", RootFS: p.rootFS, HomeVolume: src.HomeVolume, HomesKnown: true, SourceHome: home, TargetHome: p.info.Identity,
	}
	if cr.Live || rec.DeleteOnStop {
		d.Mode = "live"
	}
	ports := clonePorts(src.Ports, cloneCreator(ctx))
	run := &cloneRun{id: clone.ID, source: rec.ID, tracker: cloneTracker(p, src, rec.Engine)}
	title := fmt.Sprintf("Clone %s to %s", rec.Name, clone.Name)
	if p.engine != rec.Engine {
		title += " on " + engineName(p.engine)
	}
	j, err := r.startCloneJob(ctx, clone, ports, d, run, jobs.Spec{
		Kind: model.JobDenClone, Title: title, Engine: p.engine, Target: clone.ID, DenID: rec.ID,
		Heavy: p.engine != rec.Engine, NoRetry: true, Key: "clone:" + clone.ID,
	}, func(ctx context.Context, report func(*model.Progress), d *cloneData) error {
		return r.runCloneLocal(ctx, report, clone, p, src, run, d)
	})
	if err != nil {
		return model.CloneResponse{}, err
	}
	r.log.Info("cloning den", "den", rec.ID, "name", rec.Name, "clone", clone.ID, "clone_name", clone.Name,
		"engine", p.engine, "isolation", clone.Isolation, "root_fs", p.rootFS, "mode", d.Mode, "job", j.ID)
	out := clone.Den
	out.Clone = &model.DenClone{Role: model.CloneRoleTarget, JobID: j.ID, Peer: rec.ID}
	return model.CloneResponse{Job: j, Clone: out}, nil
}

// cloneRecord is the record of a clone of rec in state creating.
func (r *Runner) cloneRecord(ctx context.Context, rec store.Record, p clonePlanned, id string) store.Record {
	c := store.Record{
		Den: model.Den{
			ID: id, Name: p.plan.Name, NodeID: r.nodeID, Kind: rec.Kind, Engine: p.engine, Isolation: p.plan.Isolation,
			Image: rec.Image, State: model.StateCreating, Resources: p.res, CreatedAt: time.Now().UTC(),
			Labels: userLabels(rec.Labels),
		},
		Env:        maps.Clone(rec.Env),
		Managed:    rec.Managed,
		LinkID:     rec.LinkID,
		HomeEngine: homeNone,
	}
	if p.rootFS == model.RootFSDrop {
		c.Image = p.baseImage
	}
	if rec.Display != nil {
		d := *rec.Display
		c.Display = &d
	}
	if rec.Kind == model.KindDesktop {
		c.VNCPassword = newVNCPassword()
		if c.Display == nil {
			c.Display = &model.Display{Width: defaultWidth, Height: defaultHeight}
		}
	}
	if c.LinkID != "" {
		if c.Labels == nil {
			c.Labels = map[string]string{}
		}
		c.Labels[backend.LabelLink] = c.LinkID
	}
	return c
}

// clonePorts copies the port settings to a clone, created by creator.
func clonePorts(ps []model.Port, creator string) []model.Port {
	now := time.Now().UTC()
	out := make([]model.Port, 0, len(ps))
	for _, p := range ps {
		out = append(out, model.Port{Port: p.Port, Protocol: p.Protocol, Name: p.Name, HTTP: p.HTTP, Enabled: p.Enabled,
			CreatedBy: creator, CreatedAt: now})
	}
	return out
}

// cloneTracker plans the progress steps of a clone job.
func cloneTracker(p clonePlanned, src model.CloneSource, sourceEngine string) *engine.Tracker {
	labels := map[string]string{
		"stop": "Stop the source", "commit": "Copy the files outside /home/knoll", "home": "Copy /home/knoll",
		"start-source": "Start the source", "image": "Load the image on " + engineName(p.engine),
		"prepare": "Prepare the target node", "send-image": "Send the files outside /home/knoll",
		"send-home": "Send /home/knoll", "finish": "Start the clone", "create": "Start the clone", "cleanup": "Clean up",
	}
	secs := map[string]float64{"stop": 10, "commit": 10, "start-source": 20, "prepare": 2, "finish": 20, "create": 20, "cleanup": 2}
	home := max(src.HomeBytes, 0)
	var steps []engine.Step
	for _, s := range p.plan.Steps {
		st := engine.Step{ID: s, Label: labels[s], Secs: secs[s]}
		switch s {
		case "home", "send-home":
			st.Bytes, st.Secs = home, 0
		case "image", "send-image":
			st.Bytes, st.Secs = src.ImageBytes+src.RootFSBytes, 0
		}
		if st.Bytes == 0 && st.Secs == 0 {
			st.Secs = 1
		}
		steps = append(steps, st)
	}
	return engine.NewTracker(steps)
}

// startCloneJob stores the clone (record, ports, journal row), marks it
// creating and queues its job. run gets the journal data; the job ends with
// the recovery of its phase when run fails or is canceled.
func (r *Runner) startCloneJob(ctx context.Context, clone store.Record, ports []model.Port, d cloneData, run *cloneRun, spec jobs.Spec,
	fn func(ctx context.Context, report func(*model.Progress), d *cloneData) error) (model.Job, error) {
	raw, _ := json.Marshal(d)
	row := store.Clone{ID: clone.ID, SourceID: run.source, Direction: store.CloneLocal, Phase: phaseStarted, Data: raw}
	insert := func() error {
		return r.cfg.LinkGate.Insert(clone.LinkID, func() error { return r.store.InsertClone(ctx, clone, ports, row) })
	}
	if run.node != "" {
		// The clone record lives on the target node.
		row.Direction = store.CloneOut
		insert = func() error { return r.store.PutClone(ctx, row) }
	}
	// Owned before the row exists: a recovery pass (start, engine reconcile) ends the rows that no one owns.
	r.mu.Lock()
	r.cloneRuns[clone.ID] = run
	r.mu.Unlock()
	if err := insert(); err != nil {
		r.mu.Lock()
		delete(r.cloneRuns, clone.ID)
		r.mu.Unlock()
		if errors.Is(err, store.ErrNameTaken) {
			return model.Job{}, &Error{Code: model.ErrConflict, Detail: model.CloneProblemNameTaken,
				Message: fmt.Sprintf("a den named %q exists on this node", clone.Name)}
		}
		return model.Job{}, err
	}
	cloneRowStored(clone.ID)
	if run.node == "" {
		settings := r.act.Defaults()
		settings.Mode = r.act.Mode(run.source)
		settings.ClipboardText = r.act.ClipboardText(run.source)
		if err := r.act.Register(clone.ID, clone.Name, clone.LinkID, &settings); err != nil {
			r.log.Warn("cannot make the activity log of a den", "den", clone.ID, "err", err)
		}
	}
	pctx, pcancel := context.WithCancel(r.ctx)
	op := &createOp{done: make(chan struct{})}
	var once sync.Once
	closeDone := func() { once.Do(func() { close(op.done) }) }
	var ran sync.Once
	started := false
	caller := activity.CallerFrom(ctx)
	ready := make(chan struct{}) // the job id is known
	spec.Run = r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
		ran.Do(func() { started = true })
		defer closeDone()
		<-ready
		defer func() {
			r.mu.Lock()
			delete(r.creating, clone.ID)
			delete(r.cloneRuns, clone.ID)
			r.mu.Unlock()
		}()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(pctx, cancel)
		defer stop()
		start := time.Now()
		dd := d
		dd.phase = phaseStarted
		err := fn(ctx, report, &dd)
		r.logClone(caller, run, dd, clone, time.Since(start), err)
		return err
	})
	spec.OnCancel = func() {
		ran.Do(func() {})
		if !started {
			// Canceled while queued: nothing was copied.
			cctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), cleanupTimeout)
			if err := r.recoverCloneID(cctx, clone.ID); err != nil { // the row stays: the next recovery removes the clone
				r.log.Warn("clean up a canceled clone", "clone", clone.ID, "err", err)
			}
			cancel()
			r.mu.Lock()
			delete(r.creating, clone.ID)
			delete(r.cloneRuns, clone.ID)
			r.mu.Unlock()
		}
		closeDone()
	}
	j, err := r.enqueue(spec)
	if err != nil {
		spec.OnCancel() // nothing was copied: the record and the journal row go
		pcancel()
		return model.Job{}, err
	}
	r.mu.Lock()
	run.job = j.ID // fillClones reads it: run is in cloneRuns already
	r.mu.Unlock()
	op.cancel = func() {
		pcancel()
		if cur, ok := r.jobs.Get(j.ID); ok && cur.State == model.JobQueued {
			_, _ = r.jobs.Cancel(r.ctx, j.ID)
		}
	}
	d.JobID = j.ID
	raw, _ = json.Marshal(d)
	row.Data = raw
	if err := r.store.PutClone(ctx, row); err != nil {
		r.log.Warn("clone journal", "clone", clone.ID, "err", err)
	}
	if run.node == "" {
		r.mu.Lock()
		r.creating[clone.ID] = op
		r.mu.Unlock()
	}
	close(ready)
	return j, nil
}

// logClone writes den.clone on the source and on the clone.
func (r *Runner) logClone(c activity.Caller, run *cloneRun, d cloneData, clone store.Record, took time.Duration, err error) {
	if errors.Is(err, context.Canceled) {
		err = errors.New("the clone was canceled")
	}
	src := c.Event(run.source, model.ActivityGroupLifecycle, "den.clone")
	name := cmp.Or(d.Name, clone.Name)
	src.Target = name
	src.Details = map[string]any{"to_node": run.node, "to_den": clone.ID, "to_name": name, "mode": d.Mode,
		"root_fs": d.RootFS, "took": took.Round(time.Second).String()}
	if p := run.tracker.Snapshot(); p != nil {
		src.Details["bytes"] = p.BytesDone
	}
	src.Text = "Cloned the den to " + name
	if run.node != "" {
		src.Text += " on node " + run.node
	}
	if err != nil {
		src.Text = "Clone to " + name + " failed"
	}
	r.LogEvent(src, err)
	if err != nil || run.node != "" {
		return
	}
	srcName := ""
	if rec, gerr := r.store.Get(r.ctx, run.source); gerr == nil {
		srcName = rec.Name
	}
	e := c.Event(clone.ID, model.ActivityGroupLifecycle, "den.clone")
	e.Target = srcName
	e.Text = "Created as a clone of " + srcName
	e.Details = map[string]any{"from_node": "", "from_den": run.source, "from_name": srcName, "mode": d.Mode, "root_fs": d.RootFS}
	r.LogEvent(e, nil)
}

// putPhase writes the phase and the data of a journal row.
func (r *Runner) putPhase(ctx context.Context, id, source, dir, phase string, d *cloneData) error {
	d.phase = phase
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return r.store.PutClone(context.WithoutCancel(ctx), store.Clone{ID: id, SourceID: source, Direction: dir, Phase: phase, Data: raw})
}
