package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// reportEvery is how often a job reports its progress.
const reportEvery = 500 * time.Millisecond

// cleanupTimeout bounds the removal of what a canceled or failed job made.
var cleanupTimeout = 2 * time.Minute

// jobRun wraps the Run of a runner job: it ends when the runner closes, and
// Close waits for it. A job that meets Close before fn starts ends as canceled, as a job that runs.
func (r *Runner) jobRun(fn func(ctx context.Context, report func(*model.Progress)) error) func(context.Context, func(*model.Progress)) error {
	return func(ctx context.Context, report func(*model.Progress)) error {
		done, ok := r.track()
		if !ok {
			select {
			case <-ctx.Done(): // Close cancels its jobs before r.ctx
				return ctx.Err()
			case <-r.ctx.Done(): // a retry after Close, on a queue that outlives the runner
				return errors.New("the node is shutting down")
			}
		}
		defer done()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(r.ctx, cancel)
		defer stop()
		return fn(ctx, report)
	}
}

// reportLoop reports snap now, every reportEvery, and once more at stop.
func reportLoop(ctx context.Context, report func(*model.Progress), snap func() *model.Progress) (stop func()) {
	report(snap())
	quit := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(reportEvery)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				report(snap())
			}
		}
	}()
	return func() {
		close(quit)
		wg.Wait()
		report(snap())
	}
}

// readyOn reports whether the current image of kind is on engine id already.
func (m *imageManager) readyOn(ctx context.Context, id string, kind model.DenKind) bool {
	_, be, _, err := m.r.engineBackend(ctx, id)
	if err != nil {
		return false
	}
	st, _, _ := engineState(ctx, be, kind)
	return st == model.ImageReady
}

// runDownload downloads the release tarball of kind, resuming a .part of an
// earlier try. SHA256SUMS decides: a file that does not match is deleted.
func (m *imageManager) runDownload(ctx context.Context, id string, kind model.DenKind, rel *releaseInfo, im releaseImage, report func(*model.Progress)) error {
	if m.readyOn(ctx, id, kind) {
		return nil
	}
	sum := rel.sums[im.File]
	if sum == "" {
		return fmt.Errorf("SHA256SUMS of %s does not list %s", rel.rel.Name(), im.File)
	}
	dst := m.tarballPath(im)
	t := engine.NewTracker([]engine.Step{{ID: "download", Label: "Download", Bytes: im.Size}})
	t.Begin("download")
	var last int64
	if fi, err := os.Stat(dst + ".part"); err == nil {
		last = fi.Size()
		t.Resumed("download", last)
	}
	stop := reportLoop(ctx, report, t.Snapshot)
	err := rel.src.Download(ctx, rel.rel, im.File, sum, dst, func(done, _ int64) {
		if done < last {
			t.Resumed("download", done)
		} else {
			t.Received("download", done-last)
		}
		last = done
	})
	if err != nil {
		t.FailActive()
	} else {
		t.Done("download")
	}
	stop()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, update.ErrChecksum) {
			m.r.log.Warn("image download refused", "file", im.File, "err", err)
			return fmt.Errorf("%s does not match SHA256SUMS: the file is deleted and nothing is loaded", im.File)
		}
		return fmt.Errorf("download %s: %w", im.File, err)
	}
	return nil
}

// runLoad streams the downloaded tarball into the engine and checks the tag.
// It deletes the tarball after a load; a canceled or failed load leaves no
// image (the tarball stays only after a failure).
func (m *imageManager) runLoad(ctx context.Context, id string, kind model.DenKind, im releaseImage, report func(*model.Progress)) error {
	_, be, info, err := m.r.engineBackend(ctx, id)
	if err != nil {
		return err
	}
	dst := m.tarballPath(im)
	ref := images.Tag(string(kind))
	if st, _, _ := engineState(ctx, be, kind); st == model.ImageReady {
		m.setKnown(id, info.Identity, kind, st)
		removeFile(m.r, dst)
		return nil
	}
	fi, err := os.Stat(dst)
	if err != nil {
		return fmt.Errorf("the downloaded image is gone: %w", err)
	}
	before, err := takeSnapshot(ctx, be)
	if err != nil {
		return err
	}
	t := engine.NewTracker([]engine.Step{{ID: "load", Label: "Load", Bytes: fi.Size()}})
	t.Begin("load")
	stop := reportLoop(ctx, report, t.Snapshot)
	var out jobOutput
	err = loadFile(ctx, m.r, be, dst, ref, &out, func(n int64) { t.Received("load", n) })
	if err != nil {
		t.FailActive()
	} else {
		t.Done("load")
	}
	stop()
	if err != nil {
		m.undo(be, before, ref, &out)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	removeFile(m.r, dst)
	m.cleanup(ctx, id, be, before.identity, kind)
	m.r.log.Info("image ready", "engine", id, "kind", kind, "source", model.ImageSourceRelease)
	return nil
}

// loadFile streams a tarball into the engine and checks that ref is there. A
// cancel stops the upload; after a full upload the engine finishes the load
// anyway, so loadFile waits for it and then reports the cancel (the caller undoes it).
func loadFile(ctx context.Context, r *Runner, be backend.Backend, path, ref string, out *jobOutput, moved func(int64)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	lctx, end := r.untilSilent(ctx, be)
	defer end()
	if err := be.LoadImage(lctx, &countingReader{ctx: ctx, r: f, moved: moved}, out.add); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("load %s: %w", ref, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	ok, err := be.ImageExists(ctx, ref)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the release tarball did not load %s", ref)
	}
	return nil
}

type countingReader struct {
	ctx   context.Context
	r     io.Reader
	moved func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	if n > 0 {
		c.moved(int64(n))
	}
	return n, err
}

// runBuild builds the embedded Dockerfile of kind on the engine. Progress
// and ETA follow the previous build of this version on the engine; a
// canceled or failed build removes what its output named (undo).
func (m *imageManager) runBuild(ctx context.Context, id string, kind model.DenKind, report func(*model.Progress)) error {
	_, be, info, err := m.r.engineBackend(ctx, id)
	if err != nil {
		return err
	}
	if info.OS != "" && info.OS != "linux" {
		return fmt.Errorf("the %s runtime runs %s containers: den images need Linux containers", engineName(id), info.OS)
	}
	ref := images.Tag(string(kind))
	if st, _, _ := engineState(ctx, be, kind); st == model.ImageReady {
		m.setKnown(id, info.Identity, kind, st)
		return nil
	}
	before, err := takeSnapshot(ctx, be)
	if err != nil {
		return err
	}
	var mu sync.Mutex
	bp := newBuildProgress(m.buildTime(id, kind), nil)
	snap := func() *model.Progress {
		mu.Lock()
		defer mu.Unlock()
		return bp.snapshot()
	}
	stop := reportLoop(ctx, report, snap)
	var out jobOutput
	err = buildImage(ctx, be, string(kind), func(p backend.ImageProgress) {
		out.add(p)
		mu.Lock()
		step := bp.step
		bp.update(p)
		changed := bp.step != step
		mu.Unlock()
		if changed {
			report(snap())
		}
	})
	stop()
	if err != nil {
		m.undo(be, before, ref, &out)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	mu.Lock()
	bt := bp.finish()
	mu.Unlock()
	m.recordBuildTime(id, kind, bt)
	m.cleanup(ctx, id, be, before.identity, kind)
	m.r.log.Info("image ready", "engine", id, "kind", kind, "source", model.ImageSourceBuild, "secs", bt.Secs)
	return nil
}

// engineSnapshot is what an engine had before a build or load.
type engineSnapshot struct {
	identity string          // of the engine, "" when it has none
	images   map[string]bool // ids, untagged layers included
}

func takeSnapshot(ctx context.Context, be backend.Backend) (engineSnapshot, error) {
	s := engineSnapshot{images: map[string]bool{}}
	info, err := stableInfo(ctx, be, "")
	if err != nil {
		return s, err
	}
	s.identity = info.Identity
	imgs, err := be.AllImages(ctx)
	if err != nil {
		return s, fmt.Errorf("list images: %w", err)
	}
	for _, im := range imgs {
		s.images[im.ID] = true
	}
	return s, stillEngine(ctx, be, s.identity)
}

// jobOutput collects what the output of one build or load names as made by it.
type jobOutput struct {
	images []string        // ids, oldest first
	steps  []string        // ids of the containers of build steps
	seen   map[string]bool // image ids that the output named already
	theirs bool            // the next image id is a cached layer, or a base image that was there
}

// outputID matches the lines of the classic builder that name an image or the container of a step (short ids).
var outputID = regexp.MustCompile(`^---> (Running in )?([0-9a-f]{12,64})$`)

func (o *jobOutput) add(p backend.ImageProgress) {
	if p.ID != "" {
		return // the progress of a layer
	}
	line := p.Status
	if step := buildStep.FindStringSubmatch(line); step != nil {
		o.theirs = strings.HasPrefix(strings.ToUpper(step[3]), "FROM ")
		return
	}
	if id, ok := strings.CutPrefix(line, "Loaded image ID: "); ok {
		o.images = append(o.images, strings.TrimPrefix(id, "sha256:"))
		return
	}
	switch m := outputID.FindStringSubmatch(line); {
	case line == "---> Using cache":
		o.theirs = true
	case strings.HasPrefix(line, "Status: Downloaded newer image for "):
		o.theirs = false
	case m == nil:
	case m[1] != "":
		o.steps = append(o.steps, m[2])
	case !o.seen[m[2]]:
		if o.seen == nil {
			o.seen = map[string]bool{}
		}
		o.seen[m[2]] = true
		if !o.theirs {
			o.images = append(o.images, m[2])
		}
	}
}

// hasID reports whether id is one of the ids that an output named, which can be short.
func hasID(named []string, id string) bool {
	id = strings.TrimPrefix(id, "sha256:")
	return slices.ContainsFunc(named, func(short string) bool { return strings.HasPrefix(id, short) })
}

// stepsEnd is how long undo waits until dockerd removed the containers of a canceled build.
const stepsEnd = 10 * time.Second

// undo removes only what a canceled or failed build or load can name as its own: the tag ref and the images of out.
// Never delete something because it is new: the user works in the same engine (docs/ARCHITECTURE.md, "Jobs").
func (m *imageManager) undo(be backend.Backend, before engineSnapshot, ref string, out *jobOutput) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.r.ctx), cleanupTimeout)
	defer cancel()
	ctx, end := m.r.whileAnswers(ctx, be)
	defer end()
	log := m.r.log
	ignore := func(err error) bool {
		return err == nil || errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrConflict)
	}
	var gone error
	still := func() bool {
		if gone == nil {
			if gone = stillEngine(ctx, be, before.identity); gone != nil {
				log.Warn("an aborted image job leaves what it made: its engine does not answer", "image", ref, "err", gone)
			}
		}
		return gone == nil
	}
	if before.identity == "" {
		if err := be.RemoveImage(ctx, ref); !ignore(err) {
			log.Warn("remove aborted image", "image", ref, "err", err)
		}
		return
	}
	// dockerd removes the container of the running step itself, a moment after the client went away.
	var conts []backend.Container
	for end := time.Now().Add(stepsEnd); ; time.Sleep(100 * time.Millisecond) {
		var err error
		if conts, err = be.List(ctx, nil); err != nil {
			log.Warn("list containers after an aborted image job", "err", err)
			return
		}
		if time.Now().After(end) || !slices.ContainsFunc(conts, func(c backend.Container) bool { return hasID(out.steps, c.ID) }) {
			break
		}
	}
	used := map[string]bool{}
	for _, c := range conts {
		used[c.ImageID] = true
	}
	imgs, err := be.AllImages(ctx)
	if err != nil {
		log.Warn("list images after an aborted image job", "err", err)
		return
	}
	want, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		log.Warn("remove aborted image", "image", ref, "err", err)
		return
	}
	isRef := func(tag string) bool { return sameRef(tag, want) }
	remove := func(im backend.Image) {
		tagged := slices.ContainsFunc(im.Tags, isRef)
		other := slices.ContainsFunc(im.Tags, func(t string) bool { return !isRef(t) })
		var err error
		switch {
		case other && tagged && still():
			err = be.RemoveImage(ctx, ref) // removes only this tag
		case !other && !before.images[im.ID] && !used[im.ID] && still():
			err = be.RemoveImageID(ctx, im.ID)
		}
		if !ignore(err) {
			log.Warn("remove image of an aborted image job", "image", im.ID, "err", err)
		}
	}
	for _, im := range imgs {
		if slices.ContainsFunc(im.Tags, isRef) {
			remove(im)
		}
	}
	for _, id := range slices.Backward(out.images) { // a layer goes before its parent
		for _, im := range imgs {
			if hasID([]string{id}, im.ID) {
				remove(im)
			}
		}
	}
}
