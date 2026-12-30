package runner

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// imageManager prepares, cancels and removes the knoll images of every
// engine through jobs, and tracks custom image pulls. Nothing downloads or
// builds unless a user action or the auto image update queues it.
type imageManager struct {
	r *Runner

	mu     sync.Mutex
	failed map[imageKey]imageFailure // last failed job, until the next prepare
	known  map[imageKey]knownImage   // see knownKey
	late   map[string]time.Time      // engine -> when it did not answer an image list in time
	pulls  map[string]*pullState     // den id -> custom image pull

	release releaseCache
	filesMu sync.Mutex    // build-times.json, image-updates.json
	autoMu  sync.Mutex    // one auto image update check at a time
	cloneMu chan struct{} // one clone or import image load at a time (loadCloneImage)

	autoQueued map[string]bool // under autoMu: engines whose auto image update this runner queued

	// autoJobsMu: an auto image update queues all its jobs or none. Close sets closed under it. No engine call runs under it.
	autoJobsMu sync.Mutex
}

type imageKey struct {
	engine string
	kind   model.DenKind
}

type imageFailure struct {
	source string
	err    string
}

// imageLook is one look at a kind on an engine: its image jobs and its last failure (nil: none) at one moment, and then
// what the engine answered (see engineState).
type imageLook struct {
	jobs   []model.Job
	failed *imageFailure
	status string
	imgs   []backend.Image
}

// knownImage is the last known status of a kind on an engine ("": not known). changes counts the jobs and removals.
type knownImage struct {
	status  string
	changes int
}

func newImageManager(r *Runner) *imageManager {
	return &imageManager{
		r:       r,
		failed:  map[imageKey]imageFailure{},
		known:   map[imageKey]knownImage{},
		late:    map[string]time.Time{},
		pulls:   map[string]*pullState{},
		cloneMu: make(chan struct{}, 1),

		autoQueued: map[string]bool{},
	}
}

func knownKind(kind model.DenKind) bool { return slices.Contains(images.Kinds(), string(kind)) }

func repository(kind model.DenKind) string { return images.Repository + string(kind) }

// imageLabel is the label of an image, for example "Desktop image".
func imageLabel(kind model.DenKind) string {
	k := string(kind)
	if k == "" {
		return "Image"
	}
	return strings.ToUpper(k[:1]) + k[1:] + " image"
}

// engineState reads the versions of kind on the engine: ready when the
// version of this build is there, outdated when only others are.
func engineState(ctx context.Context, be backend.Backend, kind model.DenKind) (string, []backend.Image, error) {
	imgs, err := ask(ctx, readLimit, func(ctx context.Context) ([]backend.Image, error) { return be.ListImages(ctx, repository(kind)) })
	if err != nil {
		return model.ImageError, nil, err
	}
	ref := images.Tag(string(kind))
	for _, im := range imgs {
		if slices.Contains(im.Tags, ref) {
			return model.ImageReady, imgs, nil
		}
	}
	if len(imgs) > 0 {
		return model.ImageOutdated, imgs, nil
	}
	return model.ImageMissing, imgs, nil
}

// newestOld is the tag of the newest older version in imgs ("" when none).
func newestOld(imgs []backend.Image, kind model.DenKind) string {
	ref := images.Tag(string(kind))
	var best string
	var bestAt time.Time
	for _, im := range imgs {
		for _, t := range im.Tags {
			if t == ref {
				continue
			}
			if best == "" || im.Created.After(bestAt) || (im.Created.Equal(bestAt) && t > best) {
				best, bestAt = t, im.Created
			}
		}
	}
	return best
}

// imageJobKinds are the job kinds that prepare an image.
var imageJobKinds = []string{model.JobImageDownload, model.JobImageLoad, model.JobImageBuild}

// isImageJob reports whether j prepares the image of kind on engine.
func isImageJob(j model.Job, engine string, kind model.DenKind) bool {
	return j.Engine == engine && j.Target == string(kind) && slices.Contains(imageJobKinds, j.Kind)
}

// jobsOf are the jobs of kind on engine: running first, then queued in run order, then finished.
func (m *imageManager) jobsOf(engine string, kind model.DenKind) []model.Job {
	return slices.DeleteFunc(m.r.jobs.List(), func(j model.Job) bool { return !isImageJob(j, engine, kind) })
}

// active are the queued or running jobs of js.
func active(js []model.Job) []model.Job {
	var out []model.Job
	for _, j := range js {
		if j.State == model.JobQueued || j.State == model.JobRunning {
			out = append(out, j)
		}
	}
	return out
}

// activeJobs are the queued or running jobs of kind on engine: running first,
// then queued in run order.
func (m *imageManager) activeJobs(engine string, kind model.DenKind) []model.Job {
	return active(m.jobsOf(engine, kind))
}

// look reads the jobs and the last failure of kind, for a look at the engine. This comes first: an answer that is older
// than the end of a job then belongs to a job that still runs in the list.
func (m *imageManager) look(engine string, kind model.DenKind) imageLook {
	m.mu.Lock() // a job sets its failure before it ends
	defer m.mu.Unlock()
	l := imageLook{jobs: m.jobsOf(engine, kind)}
	if f, ok := m.failed[imageKey{engine, kind}]; ok {
		l.failed = &f
	}
	return l
}

// knownKey is the key of the known status of kind on the engine with this identity: another engine can come in its place.
func knownKey(engine, identity string, kind model.DenKind) imageKey {
	return imageKey{engine + " " + identity, kind}
}

// setKnown records what a job or a removal ("") left. A look that began before it does not replace it.
func (m *imageManager) setKnown(engine, identity string, kind model.DenKind, status string) {
	k := knownKey(engine, identity, kind)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.known[k] = knownImage{status, m.known[k].changes + 1}
}

// dismiss drops the failed and canceled jobs of kind on engine from the job
// list, and forgets its last failure: the UI then shows no Retry for it.
// Queued, running and done jobs stay.
func (m *imageManager) dismiss(engine string, kind model.DenKind) {
	m.r.jobs.Dismiss(func(j model.Job) bool { return isImageJob(j, engine, kind) })
	m.clearFailed(engine, kind)
}

// jobStatus is the image status that the active jobs give, and the job to show.
func jobStatus(active []model.Job) (string, model.Job) {
	j := active[0]
	if j.State != model.JobRunning {
		return model.ImageQueued, j
	}
	switch j.Kind {
	case model.JobImageDownload:
		return model.ImageDownloading, j
	case model.JobImageLoad:
		return model.ImageLoading, j
	}
	return model.ImageBuilding, j
}

func jobSource(kind string) string {
	if kind == model.JobImageBuild {
		return model.ImageSourceBuild
	}
	return model.ImageSourceRelease
}

// state is a look for the node info at the engine with this identity. For an engine that is late (be nil: slow) it gives
// the last known status.
func (m *imageManager) state(ctx context.Context, engine, identity string, be backend.Backend, kind model.DenKind) imageLook {
	k := knownKey(engine, identity, kind)
	last := func(l imageLook) imageLook {
		m.mu.Lock()
		defer m.mu.Unlock()
		l.status = cmp.Or(m.known[k].status, model.ImageError)
		return l
	}
	l := m.look(engine, kind)
	m.mu.Lock()
	late, before := be == nil || time.Since(m.late[engine]) < engineInfoTTL, m.known[k].changes
	m.mu.Unlock()
	if late {
		return last(l)
	}
	st, err := ask(ctx, callWait, func(ctx context.Context) (string, error) {
		st, _, err := engineState(ctx, be, kind)
		return st, err
	})
	// A load can set the tag before its end, and a cancel removes it.
	made := st == model.ImageReady && len(active(l.jobs)) > 0
	m.mu.Lock()
	switch {
	case isSilent(err):
		m.late[engine] = time.Now()
	case err == nil && !made && m.known[k].changes == before:
		m.known[k] = knownImage{st, before}
	}
	m.mu.Unlock()
	if isSilent(err) {
		return last(l)
	}
	l.status = st
	return l
}

// imageStatus is the status of the knoll image of kind on engine, and
// whether dens can start from it now (ready or outdated). It asks only
// the engine (see state) and the job queue, never the network.
func (r *Runner) imageStatus(ctx context.Context, engine, identity string, be backend.Backend, kind model.DenKind) (string, bool) {
	l := r.img.state(ctx, engine, identity, be, kind)
	usable := l.status == model.ImageReady || l.status == model.ImageOutdated
	if busy := active(l.jobs); len(busy) > 0 {
		s, _ := jobStatus(busy)
		return s, usable
	}
	if l.failed != nil && l.status != model.ImageReady {
		return model.ImageError, usable
	}
	return l.status, usable
}

// imageUse is who uses the versions of a kind on an engine.
type imageUse struct {
	tags  map[string]bool // refs a den record uses
	names []string        // visible dens, sorted
	other int             // dens the caller may not see
}

func (m *imageManager) usage(ctx context.Context, engine, identity string, kind model.DenKind) (imageUse, error) {
	recs, err := m.r.store.List(ctx)
	if err != nil {
		return imageUse{}, err
	}
	return usageOf(ctx, recs, engine, identity, kind), nil
}

// usageOf is who uses kind on engine. A den whose home engine is another one uses no image of the engine with this identity.
func usageOf(ctx context.Context, recs []store.Record, engine, identity string, kind model.DenKind) imageUse {
	u := imageUse{tags: map[string]bool{}}
	prefix := repository(kind) + ":"
	for _, rec := range recs {
		// A record without an engine may be on any engine: keep its image.
		if (rec.Engine != engine && rec.Engine != "") || !strings.HasPrefix(rec.Image, prefix) {
			continue
		}
		if home := homeIdentity(rec); home != "" && identity != "" && home != identity {
			continue
		}
		u.tags[rec.Image] = true
		if visible(ctx, rec) {
			u.names = append(u.names, rec.Name)
		} else {
			u.other++
		}
	}
	sort.Strings(u.names)
	return u
}

func (u imageUse) describe() string {
	s := strings.Join(u.names, ", ")
	if u.other > 0 {
		if s != "" {
			s += " and "
		}
		s += fmt.Sprintf("%d other dens", u.other)
	}
	return s
}

// Images lists the knoll images of an engine ("" = the default engine).
func (r *Runner) Images(ctx context.Context, engine string) ([]model.ImageStatus, error) {
	id, be, info, err := r.engineBackend(ctx, engine)
	if err != nil {
		return nil, err
	}
	rel := r.img.releaseInfo(ctx)
	recs, err := r.store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.ImageStatus, 0, len(images.Kinds()))
	lctx, cancel := context.WithTimeout(ctx, callWait) // for the image lists of all kinds
	defer cancel()
	for _, k := range images.Kinds() {
		kind := model.DenKind(k)
		row := r.img.row(lctx, id, be, info, kind, rel, usageOf(ctx, recs, id, info.Identity, kind))
		if lctx.Err() != nil && ctx.Err() == nil && row.Error != "" {
			row.Error = silentText(id)
		}
		out = append(out, row)
	}
	return out, nil
}

// row is the ImageStatus of kind on engine.
func (m *imageManager) row(ctx context.Context, engine string, be backend.Backend, info backend.EngineInfo, kind model.DenKind, rel *releaseInfo, use imageUse) model.ImageStatus {
	ref := images.Tag(string(kind))
	st := model.ImageStatus{
		Engine: engine, Kind: kind, Ref: ref, Version: images.Version,
		AvailableSources: []string{}, Actions: []string{}, UsedBy: use.names,
	}
	l := m.look(engine, kind)
	var err error
	l.status, l.imgs, err = engineState(ctx, be, kind)
	st.Status = l.status
	if err != nil {
		st.Error = err.Error()
	}
	removable := false
	for _, im := range l.imgs {
		for _, t := range im.Tags {
			if t == ref {
				st.SizeBytes = im.Size
			} else {
				st.OldVersions = append(st.OldVersions, strings.TrimPrefix(t, repository(kind)+":"))
			}
			removable = removable || !use.tags[t]
		}
	}
	if bt := m.buildTime(engine, kind); bt != nil {
		st.BuildSecs = bt.Secs
	}
	busy := active(l.jobs)
	switch {
	case len(busy) > 0:
		var j model.Job
		st.Status, j = jobStatus(busy)
		st.JobID, st.Source = j.ID, jobSource(j.Kind)
		if j.State == model.JobRunning {
			st.Progress = j.Progress
		}
	case l.failed != nil && l.status != model.ImageReady:
		st.Status, st.Source, st.Error = model.ImageError, l.failed.source, l.failed.err
	}
	if im, err := rel.find(kind, info.Arch); err == nil {
		st.AvailableSources = append(st.AvailableSources, model.ImageSourceRelease)
		st.DownloadBytes = im.Size
	} else {
		st.ReleaseDetail = err.Error()
	}
	st.AvailableSources = append(st.AvailableSources, model.ImageSourceBuild)
	if len(busy) > 0 {
		st.Actions = append(st.Actions, model.ImageActionCancel)
	} else {
		if l.status != model.ImageReady {
			st.Actions = append(st.Actions, model.ImageActionPrepare)
		}
		if removable {
			st.Actions = append(st.Actions, model.ImageActionRemove)
		}
		dismissible := func(j model.Job) bool { return j.State == model.JobFailed || j.State == model.JobCanceled }
		if l.failed != nil || slices.ContainsFunc(l.jobs, dismissible) {
			st.Actions = append(st.Actions, model.ImageActionDismiss)
		}
	}
	return st
}

// ImageAction prepares, cancels, removes or dismisses the knoll image of kind
// (POST /api/v1/images/{kind}). Prepare queues jobs and returns at once.
func (r *Runner) ImageAction(ctx context.Context, kind model.DenKind, req model.ImageActionRequest) (model.ImageStatus, error) {
	if !knownKind(kind) {
		return model.ImageStatus{}, notFound("no image for kind %q (use desktop or shell)", kind)
	}
	id, be, info, err := r.engineBackend(ctx, req.Engine)
	if err != nil {
		return model.ImageStatus{}, err
	}
	var queued []model.Job
	switch req.Action {
	case model.ImageActionPrepare:
		queued, err = r.prepareImage(ctx, id, be, info, kind, req.Source)
	case model.ImageActionCancel:
		err = r.img.cancel(ctx, id, kind)
	case model.ImageActionRemove:
		err = r.img.remove(ctx, id, be, info.Identity, kind)
	case model.ImageActionDismiss:
		r.img.dismiss(id, kind)
	default:
		err = badRequest("unknown image action %q (use prepare, cancel, remove or dismiss)", req.Action)
	}
	if err != nil {
		return model.ImageStatus{}, err
	}
	use, err := r.img.usage(ctx, id, info.Identity, kind)
	if err != nil {
		return model.ImageStatus{}, err
	}
	st := r.img.row(ctx, id, be, info, kind, r.img.releaseInfo(ctx), use)
	if st.JobID == "" && len(queued) > 0 {
		st.JobID = queued[0].ID // the jobs may have ended already
	}
	return st, nil
}

// sourceOf resolves the source of a request: empty uses the image_source setting.
func (r *Runner) sourceOf(source string) (string, error) {
	switch source {
	case "":
		return r.imageSource(), nil
	case model.ImageSourceRelease, model.ImageSourceBuild:
		return source, nil
	}
	return "", badRequest("unknown image source %q (use release or build)", source)
}

// releaseMissing is the 400 of a release prepare when the release has no image.
func releaseMissing(err error) error {
	return badRequest("Release images are not available: %v. Use source build to build the images on the runtime.", err)
}

// prepareImage queues the prepare of kind on a ready engine and returns its
// jobs. A ready image needs nothing; a queued or running prepare stays.
func (r *Runner) prepareImage(ctx context.Context, id string, be backend.Backend, info backend.EngineInfo, kind model.DenKind, source string) ([]model.Job, error) {
	source, err := r.sourceOf(source)
	if err != nil {
		return nil, err
	}
	if info.OS != "" && info.OS != "linux" {
		return nil, conflict("The %s runtime runs %s containers: den images need Linux containers", engineName(id), info.OS)
	}
	if active := r.img.activeJobs(id, kind); len(active) > 0 {
		return active, nil
	}
	status, _, err := engineState(ctx, be, kind)
	if err != nil {
		return nil, err
	}
	if status == model.ImageReady {
		r.img.clearFailed(id, kind)
		return nil, nil
	}
	var im releaseImage
	var rel *releaseInfo
	if source == model.ImageSourceRelease {
		rel = r.img.releaseInfo(ctx)
		if im, err = rel.find(kind, info.Arch); err != nil {
			return nil, releaseMissing(err)
		}
	}
	return r.img.enqueue(id, kind, source, rel, im, nil)
}

func (m *imageManager) clearFailed(engine string, kind model.DenKind) {
	m.mu.Lock()
	delete(m.failed, imageKey{engine, kind})
	m.mu.Unlock()
}

func (m *imageManager) setFailed(engine string, kind model.DenKind, source string, err error) {
	m.mu.Lock()
	m.failed[imageKey{engine, kind}] = imageFailure{source: source, err: err.Error()}
	m.mu.Unlock()
}

// tarballPath is where the release tarball im downloads to.
func (m *imageManager) tarballPath(im releaseImage) string {
	return filepath.Join(m.r.cfg.Home, "images", im.File)
}

// enqueue queues the jobs that prepare kind on engine id, after the jobs in
// after: download + load (release) or build. It returns them in run order.
func (m *imageManager) enqueue(id string, kind model.DenKind, source string, rel *releaseInfo, im releaseImage, after []string) ([]model.Job, error) {
	if active := m.activeJobs(id, kind); len(active) > 0 {
		return active, nil
	}
	m.clearFailed(id, kind)
	r := m.r
	key := "image/" + id + "/" + string(kind)
	label := imageLabel(kind)
	queued := func(js ...model.Job) ([]model.Job, error) {
		r.log.Info("image prepare queued", "engine", id, "kind", kind, "source", source)
		return js, nil
	}
	if source == model.ImageSourceBuild {
		j, err := r.enqueue(jobs.Spec{
			Kind: model.JobImageBuild, Title: "Build " + label, Engine: id, Target: string(kind), Heavy: true,
			After: after, Key: key + "/build",
			Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
				return m.track(id, kind, source, m.runBuild(ctx, id, kind, report))
			}),
		})
		if err != nil {
			return nil, err
		}
		return queued(j)
	}
	dst := m.tarballPath(im)
	dl, err := r.enqueue(jobs.Spec{
		Kind: model.JobImageDownload, Title: "Download " + label, Engine: id, Target: string(kind),
		After: after, Key: key + "/download",
		Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
			return m.track(id, kind, source, m.runDownload(ctx, id, kind, rel, im, report))
		}),
		// A canceled download leaves nothing; a failed one keeps its .part for a retry. Another engine can use the
		// same file: the path has only the version of the image.
		File: dst, Write: true,
		Unused: func(state string) {
			if state == model.JobCanceled {
				removeFile(r, dst+".part")
			}
		},
	})
	if err != nil {
		return nil, err
	}
	ld, err := r.enqueue(jobs.Spec{
		Kind: model.JobImageLoad, Title: "Load " + label, Engine: id, Target: string(kind), Heavy: true,
		After: append(slices.Clone(after), dl.ID), Key: key + "/load",
		Run: r.jobRun(func(ctx context.Context, report func(*model.Progress)) error {
			return m.track(id, kind, source, m.runLoad(ctx, id, kind, im, report))
		}),
		File: dst, Unused: func(string) { removeFile(r, dst) },
	})
	if err != nil {
		return nil, err
	}
	return queued(dl, ld)
}

// track records the end of an image job for the image row: a failure shows
// until the next prepare, a success clears it. It returns err.
func (m *imageManager) track(engine string, kind model.DenKind, source string, err error) error {
	switch {
	case err == nil:
		m.clearFailed(engine, kind)
	case errors.Is(err, context.Canceled):
		m.r.log.Info("image job canceled", "engine", engine, "kind", kind)
	default:
		m.setFailed(engine, kind, source, err)
		m.r.log.Warn("image job failed", "engine", engine, "kind", kind, "err", err)
	}
	return err
}

func removeFile(r *Runner, path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		r.log.Warn("remove file", "file", path, "err", err)
	}
}

// cancel cancels every queued or running job of kind on engine. Nothing they
// made stays.
func (m *imageManager) cancel(ctx context.Context, engine string, kind model.DenKind) error {
	for _, j := range m.activeJobs(engine, kind) {
		if _, err := m.r.jobs.Cancel(ctx, j.ID); err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

// cleanup records that a job made the current version of kind, and removes the other versions on the engine that no den
// record uses. The engine refuses images that containers use. identity: see stillEngine.
func (m *imageManager) cleanup(ctx context.Context, engine string, be backend.Backend, identity string, kind model.DenKind) {
	m.setKnown(engine, identity, kind, model.ImageReady)
	ref := images.Tag(string(kind))
	imgs, err := be.ListImages(ctx, repository(kind))
	if err != nil {
		m.r.log.Warn("list old images", "kind", kind, "err", err)
		return
	}
	use, err := m.usage(ctx, engine, identity, kind)
	if err != nil {
		m.r.log.Warn("list old images", "kind", kind, "err", err)
		return
	}
	for _, im := range imgs {
		for _, t := range im.Tags {
			if t == ref || use.tags[t] {
				continue
			}
			if err := stillEngine(ctx, be, identity); err != nil {
				m.r.log.Warn("remove old images", "engine", engine, "kind", kind, "err", err)
				return
			}
			err := be.RemoveImage(ctx, t)
			switch {
			case err == nil:
				m.r.log.Info("removed old image", "engine", engine, "image", t)
			case errors.Is(err, backend.ErrConflict), errors.Is(err, backend.ErrNotFound):
			default:
				m.r.log.Warn("remove old image", "engine", engine, "image", t, "err", err)
			}
		}
	}
}

// remove deletes every version of kind on the engine that no den uses.
// It also dismisses the failed and canceled jobs of kind: a deliberate
// remove ends the old prepare, so its Retry goes away.
func (m *imageManager) remove(ctx context.Context, engine string, be backend.Backend, identity string, kind model.DenKind) error {
	if active := m.activeJobs(engine, kind); len(active) > 0 {
		st, _ := jobStatus(active)
		return conflict("The %s image is busy (%s): cancel it first", kind, st)
	}
	imgs, err := be.ListImages(ctx, repository(kind))
	if err != nil {
		return err
	}
	use, err := m.usage(ctx, engine, identity, kind)
	if err != nil {
		return err
	}
	removed, kept := 0, 0
	for _, im := range imgs {
		for _, t := range im.Tags {
			if use.tags[t] {
				kept++
				continue
			}
			if err := stillEngine(ctx, be, identity); err != nil {
				return err
			}
			err := be.RemoveImage(ctx, t)
			m.setKnown(engine, identity, kind, "") // also after an error: the engine can have removed it
			switch {
			case err == nil:
				removed++
			case errors.Is(err, backend.ErrNotFound):
			case errors.Is(err, backend.ErrConflict):
				kept++
			default:
				return fmt.Errorf("remove %s: %w", t, err)
			}
		}
	}
	if removed == 0 && kept > 0 {
		if who := use.describe(); who != "" {
			return conflict("Dens use the %s image: %s. Delete them first.", kind, who)
		}
		return conflict("Containers on the %s runtime use the %s image", engineName(engine), kind)
	}
	m.dismiss(engine, kind)
	return nil
}

// buildImage builds the embedded image of kind as images.Tag(kind).
func buildImage(ctx context.Context, be backend.Backend, kind string, progress func(backend.ImageProgress)) error {
	ref := images.Tag(kind)
	tarball, err := images.Context(kind)
	if err != nil {
		return err
	}
	if err := be.BuildImage(ctx, ref, bytes.NewReader(tarball), progress); err != nil {
		return fmt.Errorf("build %s: %w", ref, err)
	}
	return nil
}

// BuildImage builds the embedded image of kind on be, unless it exists. It
// is for the images/build tool; the runner builds only in an image_build job.
func BuildImage(ctx context.Context, be backend.Backend, kind string, progress func(backend.ImageProgress)) error {
	if ok, err := be.ImageExists(ctx, images.Tag(kind)); err != nil || ok {
		return err
	}
	return buildImage(ctx, be, kind, progress)
}

// pullState is the progress of a custom image pull, summed over its layers.
type pullState struct {
	mu      sync.Mutex
	ref     string
	layers  map[string]*layerBytes
	order   []string
	moved   int64 // bytes received in this pull
	started time.Time
}

func (p *pullState) update(m backend.ImageProgress) {
	if m.ID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.layers[m.ID]
	if !ok {
		l = &layerBytes{}
		p.layers[m.ID] = l
		p.order = append(p.order, m.ID)
	}
	switch m.Status {
	case "Downloading":
		if m.Total > 0 {
			l.total = m.Total
		}
		if m.Current > l.done {
			p.moved += m.Current - l.done
			l.done = m.Current
		}
	case "Download complete", "Extracting", "Pull complete", "Already exists":
		l.done = l.total
	}
}

func (p *pullState) snapshot(now time.Time) *model.Progress {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := &model.Progress{Step: "Pull " + p.ref}
	for _, id := range p.order {
		out.BytesDone += p.layers[id].done
		out.BytesTotal += p.layers[id].total
	}
	if out.BytesTotal > 0 {
		out.Percent = float64(out.BytesDone) * 100 / float64(out.BytesTotal)
	}
	if dt := now.Sub(p.started).Seconds(); dt >= 1 && p.moved > 0 {
		out.BytesPerSec = int64(float64(p.moved) / dt)
		if out.BytesTotal > out.BytesDone {
			out.EtaSec = (out.BytesTotal - out.BytesDone + out.BytesPerSec - 1) / out.BytesPerSec
		}
	}
	out.Steps = []model.ProgressStep{{ID: "pull", Label: "Pull image", State: model.StepActive, Weight: 100,
		BytesDone: out.BytesDone, BytesTotal: out.BytesTotal}}
	return out
}

// pullImage pulls a custom image for a den; pullProgress reports it.
func (r *Runner) pullImage(ctx context.Context, be backend.Backend, denID, ref string) error {
	ps := &pullState{ref: ref, layers: map[string]*layerBytes{}, started: time.Now()}
	r.img.mu.Lock()
	r.img.pulls[denID] = ps
	r.img.mu.Unlock()
	defer func() {
		r.img.mu.Lock()
		delete(r.img.pulls, denID)
		r.img.mu.Unlock()
	}()
	return be.PullImage(ctx, ref, ps.update)
}

// pullProgress is the progress of the image pull of a den; nil when none runs.
func (r *Runner) pullProgress(denID string) *model.Progress {
	r.img.mu.Lock()
	ps := r.img.pulls[denID]
	r.img.mu.Unlock()
	if ps == nil {
		return nil
	}
	return ps.snapshot(time.Now())
}
