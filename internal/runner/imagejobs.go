package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// reportEvery is how often a job reports its progress.
const reportEvery = 500 * time.Millisecond

// cleanupTimeout bounds the removal of what a canceled or failed job made.
const cleanupTimeout = 2 * time.Minute

// jobRun wraps the Run of a runner job: it ends when the runner closes, and
// Close waits for it.
func (r *Runner) jobRun(fn func(ctx context.Context, report func(*model.Progress)) error) func(context.Context, func(*model.Progress)) error {
	return func(ctx context.Context, report func(*model.Progress)) error {
		done, ok := r.track()
		if !ok {
			return errors.New("the node is shutting down")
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
	_, be, _, err := m.r.engineBackend(ctx, id)
	if err != nil {
		return err
	}
	dst := m.tarballPath(im)
	ref := images.Tag(string(kind))
	if st, _, _ := engineState(ctx, be, kind); st == model.ImageReady {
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
	err = loadFile(ctx, be, dst, ref, func(n int64) { t.Received("load", n) })
	if err != nil {
		t.FailActive()
	} else {
		t.Done("load")
	}
	stop()
	if err != nil {
		m.undo(be, before, ref)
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
func loadFile(ctx context.Context, be backend.Backend, path, ref string, moved func(int64)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := be.LoadImage(context.WithoutCancel(ctx), &countingReader{ctx: ctx, r: f, moved: moved}, nil); err != nil {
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
// canceled or failed build removes everything it made.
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
	err = buildImage(ctx, be, string(kind), func(p backend.ImageProgress) {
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
		m.undo(be, before, ref)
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
	identity   string          // of the engine, "" when it has none
	images     map[string]bool // ids, untagged layers included
	containers map[string]bool
}

func takeSnapshot(ctx context.Context, be backend.Backend) (engineSnapshot, error) {
	s := engineSnapshot{images: map[string]bool{}, containers: map[string]bool{}}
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
	conts, err := be.List(ctx, nil)
	if err != nil {
		return s, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range conts {
		s.containers[c.ID] = true
	}
	return s, stillEngine(ctx, be, s.identity)
}

// imageIDRef matches a container image given as an id, as build steps use.
var imageIDRef = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

// undo removes what a canceled or failed build or load made: the tag ref,
// leftover build containers, and every new image (untagged layers and a
// pulled base image included) that no container uses, newest first. In another engine than the one of before,
// everything looks new: so undo reads the identity before each delete, and stops when it differs or cannot be read.
// In an engine without an identity it removes only the tag ref.
func (m *imageManager) undo(be backend.Backend, before engineSnapshot, ref string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.r.ctx), cleanupTimeout)
	defer cancel()
	log := m.r.log
	ignore := func(err error) bool {
		return err == nil || errors.Is(err, backend.ErrNotFound) || errors.Is(err, backend.ErrConflict)
	}
	still := func() bool {
		err := stillEngine(ctx, be, before.identity)
		if err != nil {
			log.Warn("an aborted image job leaves what it made: its engine does not answer", "image", ref, "err", err)
		}
		return err == nil
	}
	if !still() {
		return
	}
	if err := be.RemoveImage(ctx, ref); !ignore(err) {
		log.Warn("remove aborted image", "image", ref, "err", err)
	}
	if before.identity == "" {
		return
	}
	imgs, err := be.AllImages(ctx)
	if err != nil {
		log.Warn("list images after an aborted image job", "err", err)
		return
	}
	var fresh []backend.Image
	isNew := map[string]bool{}
	for _, im := range imgs {
		if !before.images[im.ID] {
			fresh = append(fresh, im)
			isNew[im.ID] = true
		}
	}
	conts, err := be.List(ctx, nil)
	if err != nil {
		log.Warn("list containers after an aborted image job", "err", err)
		return
	}
	used := map[string]bool{}
	for _, c := range conts {
		leftover := !before.containers[c.ID] && c.Labels[backend.LabelDen] == "" &&
			(isNew[c.ImageID] || imageIDRef.MatchString(c.Image))
		if leftover {
			if !still() {
				return
			}
			err := be.Remove(ctx, c.ID)
			if ignore(err) {
				continue
			}
			log.Warn("remove build container", "container", c.ID, "err", err)
		}
		used[c.ImageID] = true
	}
	// Newest first; another pass catches a parent that had a child of the same second.
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].Created.After(fresh[j].Created) })
	for removed := true; removed && len(fresh) > 0; {
		removed = false
		var left []backend.Image
		for _, im := range fresh {
			if used[im.ID] {
				continue
			}
			if !still() {
				return
			}
			err := be.RemoveImageID(ctx, im.ID)
			switch {
			case err == nil, errors.Is(err, backend.ErrNotFound):
				removed = true
			case errors.Is(err, backend.ErrConflict):
				left = append(left, im)
			default:
				log.Warn("remove image of an aborted image job", "image", im.ID, "err", err)
			}
		}
		fresh = left
	}
}
