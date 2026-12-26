package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	userImage   = "sha256:d4d4d4d4d4d4d4d4d4d4d4d4" // of a container that the user started by its image id
	userDraft   = "sha256:e5e5e5e5e5e5e5e5e5e5e5e5" // not used, without a tag
	exportImage = cloneRepository + "k1:aa"
)

// workDuringJob is what the user and an export make in f while a job runs there.
func workDuringJob(f *fakeBackend) {
	userThings(f)
	f.addContainer(backend.Container{ID: "userid", Name: "app", Image: userImage, ImageID: userImage, Running: true})
	f.addContainer(backend.Container{ID: "stage", Name: "knoll-clone-k1-stage", Image: exportImage, ImageID: "sha256:" + exportImage,
		Labels: helperLabels(map[string]string{labelClone: "k1"})})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.untagged[userImage], f.untagged[userDraft] = time.Now(), time.Now()
	f.images[exportImage] = true
}

func wantWorkDuringJob(t *testing.T, f *fakeBackend) {
	t.Helper()
	wantUserThings(t, f)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range []string{"userid", "stage"} {
		if f.conts[id] == nil {
			t.Errorf("Knoll deleted the container %s", id)
		}
	}
	for _, id := range []string{userImage, userDraft} {
		if f.untagged[id].IsZero() {
			t.Errorf("Knoll deleted the image %s", id)
		}
	}
	if !f.images[exportImage] {
		t.Error("Knoll deleted the commit image of an export")
	}
}

// loadEnd calls end when the engine loaded an image, before the load answers. archive is the upload.
type loadEnd struct {
	*fakeBackend
	mu  sync.Mutex
	end func(archive io.Reader)
}

func (l *loadEnd) LoadImage(ctx context.Context, archive io.Reader, progress func(backend.ImageProgress)) error {
	err := l.fakeBackend.LoadImage(ctx, archive, progress)
	l.mu.Lock()
	end := l.end
	l.mu.Unlock()
	if err == nil && end != nil {
		end(archive)
	}
	return err
}

// untilCanceled waits until the job that sends archive is canceled.
func untilCanceled(archive io.Reader) {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if _, err := archive.Read(make([]byte, 1)); errors.Is(err, context.Canceled) {
			return
		}
	}
}

// An image job that does not end well deletes what it made, and nothing that others made meanwhile in the same engine.
func TestUndoKeepsTheWorkOfOthers(t *testing.T) {
	ctx := context.Background()
	for _, end := range []string{"failure", "cancel", "stop of Knoll"} {
		t.Run("build, "+end, func(t *testing.T) {
			own := newFake()
			block := make(chan struct{})
			own.imageBlock, own.imageWaiting = block, make(chan string, 1)
			own.buildMakes, own.buildErr = []string{layer1, layer2, layer3}, errors.New("exit code 100")
			own.buildConts = []backend.Container{{ID: stepCont, Image: layer3, ImageID: layer3, Running: true}}
			r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
			st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
			<-own.imageWaiting
			workDuringJob(own)
			// The user also takes two layers of the build: one with a container, one with a tag.
			own.addContainer(backend.Container{ID: "debug", Image: layer1, ImageID: layer1})
			own.mu.Lock()
			own.images["example/layer:1"], own.ids = true, map[string]string{"example/layer:1": layer2}
			delete(own.untagged, layer2)
			own.mu.Unlock()
			switch end {
			case "failure":
				close(block)
				waitJob(t, r, st.JobID)
			case "cancel":
				if _, err := r.Jobs().Cancel(ctx, st.JobID); err != nil {
					t.Fatal(err)
				}
			default:
				r.Close()
			}
			wantWorkDuringJob(t, own)
			own.mu.Lock()
			defer own.mu.Unlock()
			if own.conts["debug"] == nil || own.untagged[layer1].IsZero() || !own.images["example/layer:1"] {
				t.Errorf("Knoll deleted layers that the user uses: untagged %v, images %v", own.untagged, own.images)
			}
			if !own.untagged[layer3].IsZero() || own.conts[stepCont] != nil {
				t.Errorf("the build left its last layer: %v", own.untagged)
			}
		})
	}
	t.Run("load", func(t *testing.T) {
		r, f := releaseRunner(t, newReleaseFixture(t), testRelease)
		f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
		prepareImage(t, r, model.KindShell, "")
		<-f.imageWaiting
		workDuringJob(f)
		cancelImage(t, r, model.KindShell)
		wantWorkDuringJob(t, f)
		if hasImage(f, images.Tag("shell")) {
			t.Error("the load left its image")
		}
	})
	t.Run("load, and the user tags the image", func(t *testing.T) {
		r, f := releaseRunner(t, newReleaseFixture(t), testRelease)
		f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
		prepareImage(t, r, model.KindShell, "")
		<-f.imageWaiting
		if err := f.TagImage(ctx, images.Tag("shell"), "example/shell:1"); err != nil {
			t.Fatal(err)
		}
		cancelImage(t, r, model.KindShell)
		if hasImage(f, images.Tag("shell")) || !hasImage(f, "example/shell:1") {
			t.Errorf("images %v: want only the tag of the user", f.images)
		}
	})
	clones := func(f *fakeBackend) (out []string) {
		imgs, _ := f.AllImages(ctx)
		for _, im := range imgs {
			for _, tag := range im.Tags {
				if strings.HasPrefix(tag, cloneRepository) && tag != exportImage {
					out = append(out, tag)
				}
			}
		}
		return out
	}
	t.Run("clone", func(t *testing.T) {
		own, target := cloneFake(), &loadEnd{fakeBackend: cloneFake()}
		d := fakeDeps(own, target.fakeBackend, &fakeEngine{status: model.EngineRunning})
		dial := d.dial
		d.dial = func(host string) (backend.Backend, error) {
			if host == fakeBuiltinHost {
				return target, nil
			}
			return dial(host)
		}
		d.dialTLS = func(host, _ string) (backend.Backend, error) { return d.dial(host) }
		r := newEngineTestRunner(t, tempHome(t), d, Config{})
		src := cloneSourceDen(t, r, own, "dev")
		loaded := make(chan struct{})
		target.mu.Lock()
		target.end = func(archive io.Reader) {
			workDuringJob(target.fakeBackend)
			close(loaded)
			untilCanceled(archive)
		}
		target.mu.Unlock()
		res, err := r.Clone(ctx, src.ID, model.CloneRequest{Engine: model.EngineBuiltin, Isolation: model.RuntimeRunc})
		if err != nil {
			t.Fatal(err)
		}
		<-loaded
		if _, err := r.Jobs().Cancel(ctx, res.Job.ID); err != nil {
			t.Fatal(err)
		}
		waitJob(t, r, res.Job.ID)
		wantWorkDuringJob(t, target.fakeBackend)
		if left := clones(target.fakeBackend); len(left) != 0 {
			t.Errorf("the clone left %v", left)
		}
	})
	t.Run("import", func(t *testing.T) {
		own := &loadEnd{fakeBackend: cloneFake()}
		r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
		archive := exportArchive(t, r, cloneSourceDen(t, r, own.fakeBackend, "dev").ID, false)
		ictx, cancel := context.WithCancel(ctx)
		defer cancel()
		own.mu.Lock()
		own.end = func(archive io.Reader) {
			workDuringJob(own.fakeBackend)
			cancel()
			untilCanceled(archive)
		}
		own.mu.Unlock()
		if _, err := r.ImportDen(ictx, bytes.NewReader(archive), model.ImportDenRequest{Name: "in"}); err == nil {
			t.Fatal("the import worked")
		}
		wantWorkDuringJob(t, own.fakeBackend)
		if left := clones(own.fakeBackend); len(left) != 0 {
			t.Errorf("the import left %v", left)
		}
	})
}

// copyGate calls onCopy at the next copy into a container.
type copyGate struct {
	*fakeBackend
	mu     sync.Mutex
	onCopy func()
}

func (g *copyGate) CopyTo(ctx context.Context, id, dir string, rd io.Reader) error {
	g.mu.Lock()
	f := g.onCopy
	g.onCopy = nil
	g.mu.Unlock()
	if f != nil {
		f()
	}
	return g.fakeBackend.CopyTo(ctx, id, dir, rd)
}

// A build that fails while an export copies the home folder does not stop the export.
func TestExportDuringAFailedBuild(t *testing.T) {
	own := cloneFake()
	g := &copyGate{fakeBackend: own}
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, g), Config{})
	src := cloneSourceDen(t, r, own, "dev")
	block := make(chan struct{})
	own.mu.Lock()
	delete(own.images, images.Tag("desktop"))
	own.imageBlock, own.imageWaiting, own.buildErr = block, make(chan string, 1), errors.New("exit code 100")
	own.mu.Unlock()
	st := prepareImage(t, r, model.KindDesktop, model.ImageSourceBuild)
	<-own.imageWaiting
	g.mu.Lock()
	g.onCopy = func() {
		close(block)
		waitJob(t, r, st.JobID)
	}
	g.mu.Unlock()
	exportArchive(t, r, src.ID, false)
	select {
	case <-block:
	default:
		t.Fatal("the build did not end during the export")
	}
}

// A saved look that found no engine does not decide a delete: the engine can answer again.
func TestDeleteAfterTheEngineIsBack(t *testing.T) {
	ctx := context.Background()
	for _, forget := range []bool{false, true} {
		own := seedImages(newFake())
		r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, own), Config{})
		b := linkDen(t, r, "team", model.CreateDenRequest{Name: "dev"})
		setDown(r, own, true)
		if _, err := r.List(ctx); err != nil {
			t.Fatal(err)
		}
		own.mu.Lock()
		own.infoErr = nil
		own.mu.Unlock()
		if forget {
			if err := r.Forget(ctx, b.ID); Code(err) != model.ErrConflict {
				t.Errorf("forget = %v, want a conflict", err)
			}
			if isGone(r, b.ID) || denContainer(own, b.ID) == nil {
				t.Error("the forget changed something")
			}
			continue
		}
		if err := r.Delete(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		if forgotten, _ := r.store.Forgotten(ctx, b.ID); forgotten || !isGone(r, b.ID) || denContainer(own, b.ID) != nil {
			t.Errorf("forgotten %v, record gone %v, container there %v", forgotten, isGone(r, b.ID), denContainer(own, b.ID) != nil)
		}
	}
}

// A look whose caller went away is not saved as "no engine answers".
func TestCanceledLookIsNotSaved(t *testing.T) {
	f := seedImages(newFake())
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, ctxBackend{f}), Config{})
	waitStarted(t, f)
	r.engineMu.Lock()
	r.detachLocked(r.conns[model.EngineDocker])
	r.engineMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := r.engineBackend(ctx, model.EngineDocker); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}
	if _, _, _, err := r.engineBackend(context.Background(), model.EngineDocker); err != nil {
		t.Fatalf("the next call: %v", err)
	}
}

// The metrics of a den that came back are for the callers that see the den. The history stays.
func TestMetricsOfADenThatCameBack(t *testing.T) {
	ctx := context.Background()
	team := WithLink(ctx, "team")
	own, other := seedImages(newFake()), secondEngine()
	socket := newSocket(own)
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, socket), Config{})
	r.cfg.MetricsOff = false
	linkDen(t, r, "team", model.CreateDenRequest{Name: "stay"}) // a list without dens asks no engine
	b := linkDen(t, r, "team", model.CreateDenRequest{Name: "dev"})
	point := func(cpu float64, age time.Duration) {
		t.Helper()
		if err := r.store.AppendMetrics(ctx, 0, map[string][]model.MetricPoint{b.ID: {{T: time.Now().Add(-age), CPU: cpu}}}); err != nil {
			t.Fatal(err)
		}
	}
	point(1, 60*time.Second)
	useEngine(t, r, socket, other)
	if err := r.Forget(team, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.MetricsHistory(team, b.ID, HistoryQuery{}); err != nil {
		t.Errorf("the team reads the history of the removed den: %v", err)
	}
	useEngine(t, r, socket, own)
	if rec := stored(t, r, b.ID); rec.LinkID != "" {
		t.Fatalf("the den came back with the link %q", rec.LinkID)
	}
	point(2, 20*time.Second)
	if _, err := r.MetricsHistory(team, b.ID, HistoryQuery{}); Code(err) != model.ErrNotFound {
		t.Errorf("the team reads the metrics of a local den: %v", err)
	}
	h, err := r.MetricsHistory(ctx, b.ID, HistoryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, cpu := range []float64{1, 2} {
		if !slices.ContainsFunc(h.Points, func(p model.MetricPoint) bool { return p.CPU == cpu }) {
			t.Errorf("the history has no point with cpu %v: %+v", cpu, h.Points)
		}
	}
}

// An id that the activity log knows is not free for a clone from another node.
func TestCloneInRefusesTheIDOfADeletedDen(t *testing.T) {
	ctx := context.Background()
	r := newEngineTestRunner(t, tempHome(t), twoEngines(nil, seedImages(newFake())), Config{})
	b := linkDen(t, r, "team", model.CreateDenRequest{Name: "dev"})
	r.LogEvent(activity.NodeCaller().Event(b.ID, model.ActivityGroupLifecycle, "exec.run"), nil)
	if err := r.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	before := logTexts(t, r, ctx, b.ID)
	m := model.CloneManifest{CloneID: b.ID, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Engine: model.EngineDocker, Image: images.Tag("shell")}}
	if _, err := r.PrepareCloneIn(WithCloneGrant(WithLink(ctx, "second"), b.ID), m); Code(err) != model.ErrConflict {
		t.Errorf("prepare = %v, want a conflict", err)
	}
	if after := logTexts(t, r, ctx, b.ID); len(before) == 0 || !slices.Equal(after, before) {
		t.Errorf("the log has %v, before %v", after, before)
	}
}
