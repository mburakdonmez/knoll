package runner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/update"
)

const testRelease = "1.2.3"

// releaseFixture is a signed release mirror with image tarballs for amd64.
// It serves them in the images release images-<images.Version>, or with
// appRelease in the app release v<testRelease> (the layout up to 0.2.7).
type releaseFixture struct {
	srv   *httptest.Server
	pub   ed25519.PublicKey
	files map[string][]byte // what the mirror serves

	mu         sync.Mutex
	ranges     []string
	paths      []string // the paths of the requests
	appRelease bool
	// gate, when set, makes tarball downloads send half the file and then
	// wait for it to close or for the client to go away. The rest that a
	// resumed download asks for waits too.
	gate chan struct{}
	// broken makes a tarball download cut after half the file and refuse a resume.
	broken bool
}

func tarballName(kind string) string {
	return "knoll-image-" + kind + "-" + images.Version + "-linux-amd64.tar.gz"
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fx := &releaseFixture{pub: pub, files: map[string][]byte{}}
	man := releaseManifest{Version: images.Version}
	for _, k := range images.Kinds() {
		pad := make([]byte, 256<<10)
		_, _ = rand.Read(pad)
		data := append([]byte(images.Tag(k)+"\n"), pad...)
		fx.files[tarballName(k)] = data
		man.Images = append(man.Images, releaseImage{Kind: k, OS: "linux", Arch: "amd64", File: tarballName(k), Size: int64(len(data)), ImageSize: 3 * int64(len(data))})
	}
	mb, _ := json.Marshal(man)
	fx.files[manifestName()] = mb
	var sums bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(fx.files)) {
		h := sha256.Sum256(fx.files[name])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), name)
	}
	fx.files["SHA256SUMS"] = sums.Bytes()
	fx.files["SHA256SUMS.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums.Bytes())))
	fx.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fx.mu.Lock()
		prefix := "/download/" + update.ImagesTag(images.Version) + "/"
		if fx.appRelease {
			prefix = "/download/v" + testRelease + "/"
		}
		name, ok := strings.CutPrefix(req.URL.Path, prefix)
		data, found := fx.files[name]
		gate, broken := fx.gate, fx.broken
		if rg := req.Header.Get("Range"); rg != "" {
			fx.ranges = append(fx.ranges, rg)
		}
		fx.paths = append(fx.paths, req.URL.Path)
		fx.mu.Unlock()
		if !ok || !found {
			http.NotFound(w, req)
			return
		}
		if broken && strings.HasPrefix(name, "knoll-image-") {
			if req.Header.Get("Range") != "" {
				http.Error(w, "no", http.StatusForbidden) // an auth error ends the download without more tries
				return
			}
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		if gate != nil && strings.HasPrefix(name, "knoll-image-") && req.Header.Get("Range") == "" {
			w.Header().Set("Content-Length", fmt.Sprint(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			select {
			case <-gate:
				_, _ = w.Write(data[len(data)/2:])
			case <-req.Context().Done():
			}
			return
		}
		if gate != nil && strings.HasPrefix(name, "knoll-image-") {
			select {
			case <-gate:
			case <-req.Context().Done():
				return
			}
		}
		http.ServeContent(w, req, name, time.Time{}, bytes.NewReader(data))
	}))
	t.Cleanup(func() {
		fx.mu.Lock()
		if fx.gate != nil {
			select {
			case <-fx.gate:
			default:
				close(fx.gate)
			}
		}
		fx.mu.Unlock()
		fx.srv.Close()
	})
	return fx
}

func (fx *releaseFixture) source(string) *update.Source {
	return &update.Source{Mirror: fx.srv.URL, Keys: []ed25519.PublicKey{fx.pub}}
}

func (fx *releaseFixture) set(name string, data []byte) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.files[name] = data
}

func (fx *releaseFixture) rangeRequests() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return slices.Clone(fx.ranges)
}

func (fx *releaseFixture) requests() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return slices.Clone(fx.paths)
}

// releaseRunner is a runner of release testRelease on a fake docker engine.
func releaseRunner(t *testing.T, fx *releaseFixture, version string) (*Runner, *fakeBackend) {
	t.Helper()
	f := newFake()
	r := newTestRunner(t, tempHome(t), f, Config{Version: version})
	if fx != nil {
		r.deps.release = fx.source
	}
	return r, f
}

func imageRow(t *testing.T, r *Runner, kind model.DenKind) model.ImageStatus {
	t.Helper()
	rows, err := r.Images(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Kind == kind {
			return row
		}
	}
	t.Fatalf("no image row %s in %+v", kind, rows)
	return model.ImageStatus{}
}

func isBusy(status string) bool {
	return status == model.ImageQueued || status == model.ImageDownloading || status == model.ImageLoading || status == model.ImageBuilding
}

// waitIdle waits until the image of kind has no queued or running job.
func waitIdle(t *testing.T, r *Runner, kind model.DenKind) model.ImageStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		row := imageRow(t, r, kind)
		if !isBusy(row.Status) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("image %s still %s: %+v", kind, row.Status, row.Progress)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func prepareImage(t *testing.T, r *Runner, kind model.DenKind, source string) model.ImageStatus {
	t.Helper()
	st, err := r.ImageAction(context.Background(), kind, model.ImageActionRequest{Action: model.ImageActionPrepare, Source: source})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func cancelImage(t *testing.T, r *Runner, kind model.DenKind) model.ImageStatus {
	t.Helper()
	st, err := r.ImageAction(context.Background(), kind, model.ImageActionRequest{Action: model.ImageActionCancel})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// lastJob is the newest job of kind for target.
func lastJob(t *testing.T, r *Runner, kind string, target model.DenKind) model.Job {
	t.Helper()
	var out model.Job
	for _, j := range r.Jobs().List() {
		if j.Kind == kind && j.Target == string(target) && (out.ID == "" || j.CreatedAt.After(out.CreatedAt)) {
			out = j
		}
	}
	if out.ID == "" {
		t.Fatalf("no %s job for %s in %+v", kind, target, r.Jobs().List())
	}
	return out
}

func insertDen(t *testing.T, r *Runner, name, image string) {
	t.Helper()
	rec := store.Record{Den: model.Den{ID: "id" + name, Name: name, Kind: model.KindShell, Engine: model.EngineDocker,
		Image: image, State: model.StateStopped, CreatedAt: time.Now()}, Managed: true}
	if err := r.store.Insert(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestPrepareFromRelease(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	ref := images.Tag("shell")
	f.images["knoll/shell:old"] = true
	f.images["knoll/shell:used"] = true
	insertDen(t, r, "keeper", "knoll/shell:used")

	row := imageRow(t, r, model.KindShell)
	if row.Status != model.ImageOutdated || !slices.Equal(row.AvailableSources, []string{model.ImageSourceRelease, model.ImageSourceBuild}) ||
		row.DownloadBytes != int64(len(fx.files[tarballName("shell")])) || row.ReleaseDetail != "" ||
		!slices.Equal(row.OldVersions, []string{"old", "used"}) || !slices.Equal(row.UsedBy, []string{"keeper"}) ||
		!slices.Equal(row.Actions, []string{model.ImageActionPrepare, model.ImageActionRemove}) {
		t.Fatalf("row before prepare %+v", row)
	}
	if st := prepareImage(t, r, model.KindShell, ""); st.Status != model.ImageReady && (st.JobID == "" || st.Source != model.ImageSourceRelease) {
		t.Fatalf("prepare answered %+v", st)
	}
	row = waitIdle(t, r, model.KindShell)
	if row.Status != model.ImageReady || row.Error != "" || row.SizeBytes != fakeImageSize || row.JobID != "" || slices.Contains(row.Actions, model.ImageActionPrepare) {
		t.Fatalf("row after prepare %+v", row)
	}
	if !f.images[ref] || f.images["knoll/shell:old"] || !f.images["knoll/shell:used"] {
		t.Fatalf("images after prepare %v: want the new one, the used old one, and no unused old one", f.images)
	}
	if fileExists(filepath.Join(r.cfg.Home, "images", tarballName("shell"))) {
		t.Fatal("the tarball must be deleted after the load")
	}
	dl, ld := lastJob(t, r, model.JobImageDownload, model.KindShell), lastJob(t, r, model.JobImageLoad, model.KindShell)
	if dl.State != model.JobDone || dl.Title != "Download Shell image" || dl.Engine != model.EngineDocker ||
		ld.State != model.JobDone || ld.Title != "Load Shell image" {
		t.Fatalf("jobs %+v %+v", dl, ld)
	}
	if dl.Progress == nil || dl.Progress.BytesTotal != int64(len(fx.files[tarballName("shell")])) || dl.Progress.BytesDone != dl.Progress.BytesTotal {
		t.Fatalf("download progress %+v", dl.Progress)
	}
	if st, usable := r.imageStatus(context.Background(), model.EngineDocker, "", f, model.KindShell); st != model.ImageReady || !usable {
		t.Fatalf("imageStatus %s %v", st, usable)
	}
}

func TestPrepareRefusesTamperedTarball(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	bad := slices.Clone(fx.files[tarballName("shell")])
	bad[len(bad)-1] ^= 0xff
	fx.set(tarballName("shell"), bad)
	prepareImage(t, r, model.KindShell, "")
	row := waitIdle(t, r, model.KindShell)
	if row.Status != model.ImageError || !strings.Contains(row.Error, "does not match SHA256SUMS") || row.Source != model.ImageSourceRelease ||
		!slices.Contains(row.Actions, model.ImageActionPrepare) {
		t.Fatalf("row %+v", row)
	}
	if f.loads != 0 || f.images[images.Tag("shell")] {
		t.Fatalf("a tampered tarball was loaded")
	}
	dir := filepath.Join(r.cfg.Home, "images")
	if fileExists(filepath.Join(dir, tarballName("shell")+".part")) || fileExists(filepath.Join(dir, tarballName("shell"))) {
		t.Fatal("a bad download must not stay")
	}
	if dl := lastJob(t, r, model.JobImageDownload, model.KindShell); dl.State != model.JobFailed || !strings.Contains(dl.Error, "does not match SHA256SUMS") {
		t.Fatalf("download job %+v", dl)
	}
	if ld := lastJob(t, r, model.JobImageLoad, model.KindShell); ld.State != model.JobFailed || ld.Error != "Download Shell image failed" {
		t.Fatalf("load job %+v", ld)
	}
}

func TestPrepareRefusesTamperedSums(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	sums := slices.Clone(fx.files["SHA256SUMS"])
	// Another hex digit keeps the file valid, so only the signature catches it.
	if sums[0] == '0' {
		sums[0] = '1'
	} else {
		sums[0] = '0'
	}
	fx.set("SHA256SUMS", sums)
	_, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare})
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "signature") || !strings.Contains(err.Error(), "build") {
		t.Fatalf("want 400 about the signature that offers build, got %v", err)
	}
	row := imageRow(t, r, model.KindShell)
	if row.ReleaseDetail != "The release signature does not verify" || !slices.Equal(row.AvailableSources, []string{model.ImageSourceBuild}) {
		t.Fatalf("row %+v", row)
	}
	if f.loads != 0 || len(r.Jobs().List()) != 0 {
		t.Fatal("nothing may be queued")
	}
}

func TestPrepareResumesPart(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	data := fx.files[tarballName("desktop")]
	dir := filepath.Join(r.cfg.Home, "images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	half := len(data) / 3
	if err := os.WriteFile(filepath.Join(dir, tarballName("desktop")+".part"), data[:half], 0o600); err != nil {
		t.Fatal(err)
	}
	prepareImage(t, r, model.KindDesktop, model.ImageSourceRelease)
	if row := waitIdle(t, r, model.KindDesktop); row.Status != model.ImageReady {
		t.Fatalf("row %+v", row)
	}
	if !slices.Contains(fx.rangeRequests(), fmt.Sprintf("bytes=%d-", half)) {
		t.Fatalf("no resume: range requests %v", fx.rangeRequests())
	}
	if f.loads != 1 || !f.images[images.Tag("desktop")] {
		t.Fatalf("loads %d images %v", f.loads, f.images)
	}
}

// A failed download keeps its .part; a retry of the job resumes it and loads.
func TestDownloadFailureThenRetryResumes(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.broken = true
	r, f := releaseRunner(t, fx, testRelease)
	prepareImage(t, r, model.KindShell, "")
	row := waitIdle(t, r, model.KindShell)
	if row.Status != model.ImageError || row.Error == "" {
		t.Fatalf("row after a failed download %+v", row)
	}
	part := filepath.Join(r.cfg.Home, "images", tarballName("shell")+".part")
	fi, err := os.Stat(part)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("a failed download keeps its .part: %v", err)
	}
	dl := lastJob(t, r, model.JobImageDownload, model.KindShell)
	if dl.State != model.JobFailed || !slices.Equal(dl.Actions, []string{model.JobActionRetry}) {
		t.Fatalf("download job %+v", dl)
	}
	ranges := len(fx.rangeRequests())
	fx.mu.Lock()
	fx.broken = false
	fx.mu.Unlock()
	if _, err := r.Jobs().Retry(dl.ID); err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r, lastJob(t, r, model.JobImageLoad, model.KindShell).ID); j.State != model.JobDone {
		t.Fatalf("the load runs again after the retried download: %+v", j)
	}
	got := fx.rangeRequests()
	if len(got) <= ranges || got[len(got)-1] != fmt.Sprintf("bytes=%d-", fi.Size()) {
		t.Fatalf("the retry must resume at %d: %v", fi.Size(), got)
	}
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageReady || row.Error != "" || f.loads != 1 {
		t.Fatalf("row %+v loads %d", row, f.loads)
	}
}

// TestPrepareReadsImagesRelease: a node reads the images release of its
// images.Version, and never the app release, when the images release exists.
func TestPrepareReadsImagesRelease(t *testing.T) {
	fx := newReleaseFixture(t)
	r, _ := releaseRunner(t, fx, testRelease)
	prepareImage(t, r, model.KindShell, "")
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady {
		t.Fatalf("row %+v", row)
	}
	want := "/download/" + update.ImagesTag(images.Version) + "/"
	for _, p := range fx.requests() {
		if !strings.HasPrefix(p, want) {
			t.Fatalf("request %s: want only %s*", p, want)
		}
	}
}

// TestPrepareReadsAppReleaseLayout: without an images release, a node reads
// the images of its app release (the layout up to 0.2.7).
func TestPrepareReadsAppReleaseLayout(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.appRelease = true
	r, f := releaseRunner(t, fx, testRelease)
	prepareImage(t, r, model.KindShell, "")
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady || !f.images[images.Tag("shell")] {
		t.Fatalf("row %+v", row)
	}
	if !slices.Contains(fx.requests(), "/download/v"+testRelease+"/"+tarballName("shell")) {
		t.Fatalf("requests %v: want the tarball of v%s", fx.requests(), testRelease)
	}
}

// TestImagesReleaseMissing: no images release and no images in the app
// release give a clear reason and offer build, never a silent build.
func TestImagesReleaseMissing(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.mu.Lock()
	delete(fx.files, "SHA256SUMS")
	fx.mu.Unlock()
	r, f := releaseRunner(t, fx, testRelease)
	want := "Release " + update.ImagesTag(images.Version) + " not found"
	_, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare})
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), want) {
		t.Fatalf("want 400 %q, got %v", want, err)
	}
	row := imageRow(t, r, model.KindShell)
	if row.ReleaseDetail != want || !slices.Equal(row.AvailableSources, []string{model.ImageSourceBuild}) || f.builds != 0 {
		t.Fatalf("row %+v builds %d", row, f.builds)
	}
	if !slices.Contains(fx.requests(), "/download/v"+testRelease+"/SHA256SUMS") {
		t.Fatalf("requests %v: want a look at the app release", fx.requests())
	}
}

func TestReleaseNotAvailableInDevBuild(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	_, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare})
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "Development build dev has no release images") {
		t.Fatalf("want 400 naming the dev build, got %v", err)
	}
	row := imageRow(t, r, model.KindShell)
	if row.Status != model.ImageMissing || row.ReleaseDetail != "Development build dev has no release images" ||
		!slices.Equal(row.AvailableSources, []string{model.ImageSourceBuild}) || f.builds != 0 {
		t.Fatalf("row %+v builds %d: no silent fallback to build", row, f.builds)
	}
	prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady || f.builds != 1 {
		t.Fatalf("build: row %+v builds %d", row, f.builds)
	}
}

func TestImageSourceSetting(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	if err := configfile.Set(r.cfg.Home, configImageSource, model.ImageSourceBuild); err != nil {
		t.Fatal(err)
	}
	prepareImage(t, r, model.KindShell, "")
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady || f.builds != 1 {
		t.Fatalf("an empty source uses image_source build: %+v builds %d", row, f.builds)
	}
	if info, _ := r.Info(context.Background()); info.ImageSource != model.ImageSourceBuild || info.ImageUpdateMode != imageUpdateAsk {
		t.Fatalf("info settings %q %q", info.ImageSource, info.ImageUpdateMode)
	}
}

func TestPrepareBuildProgress(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	f.buildLines = []string{"Step 1/4 : FROM debian:13-slim", "Step 3/4 : RUN apt-get install -y xvfb", "some output"}
	f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
	st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	if st.JobID == "" || (st.Status != model.ImageQueued && st.Status != model.ImageBuilding) {
		t.Fatalf("prepare answered %+v", st)
	}
	if got := <-f.imageWaiting; got != "build" {
		t.Fatalf("waiting %s", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	row := imageRow(t, r, model.KindShell)
	for row.Progress == nil || row.Progress.Step != "Step 3/4 · RUN apt-get install -y xvfb" {
		if time.Now().After(deadline) {
			t.Fatalf("row while building %+v progress %+v", row, row.Progress)
		}
		time.Sleep(10 * time.Millisecond)
		row = imageRow(t, r, model.KindShell)
	}
	if row.Status != model.ImageBuilding || row.Progress.Percent != 50 || len(row.Progress.Steps) != 4 || row.JobID != st.JobID ||
		!slices.Equal(row.Actions, []string{model.ImageActionCancel}) || row.Source != model.ImageSourceBuild {
		t.Fatalf("row while building %+v progress %+v", row, row.Progress)
	}
	if again := prepareImage(t, r, model.KindShell, model.ImageSourceBuild); again.JobID != st.JobID {
		t.Fatalf("a second prepare joins the running job: %+v", again)
	}
	close(f.imageBlock)
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady {
		t.Fatalf("row %+v", row)
	}
	all := map[string]buildTime{}
	if err := readJSONFile(filepath.Join(r.cfg.Home, buildTimesFile), &all); err != nil {
		t.Fatal(err)
	}
	if bt, ok := all[buildTimeKey(model.EngineDocker, model.KindShell)]; !ok || len(bt.Steps) != 4 {
		t.Fatalf("build times %+v", all)
	}
}

func TestBuildETAFromHistory(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	r.img.recordBuildTime(model.EngineDocker, model.KindDesktop, buildTime{Secs: 100, Steps: []float64{25, 25, 25, 25}})
	f.buildLines = []string{"Step 1/4 : FROM debian:13-slim", "Step 2/4 : RUN true", "Step 3/4 : RUN true"}
	f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
	if row := imageRow(t, r, model.KindDesktop); row.BuildSecs != 100 {
		t.Fatalf("build_secs %+v", row)
	}
	st := prepareImage(t, r, model.KindDesktop, model.ImageSourceBuild)
	<-f.imageWaiting
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, _ := r.Jobs().Get(st.JobID)
		if p := j.Progress; p != nil && p.Percent >= 50 && p.Percent < 75 && p.EtaSec > 25 && p.EtaSec <= 50 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress %+v", j.Progress)
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(f.imageBlock)
	waitIdle(t, r, model.KindDesktop)
}

func TestCancelMidDownload(t *testing.T) {
	fx := newReleaseFixture(t)
	fx.gate = make(chan struct{})
	r, f := releaseRunner(t, fx, testRelease)
	prepareImage(t, r, model.KindShell, "")
	part := filepath.Join(r.cfg.Home, "images", tarballName("shell")+".part")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fi, err := os.Stat(part); err == nil && fi.Size() > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the download did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline = time.Now().Add(5 * time.Second)
	for row := imageRow(t, r, model.KindShell); row.Status != model.ImageDownloading || row.Progress == nil || row.Progress.BytesDone == 0; row = imageRow(t, r, model.KindShell) {
		if time.Now().After(deadline) {
			t.Fatalf("row while downloading %+v", row)
		}
		time.Sleep(10 * time.Millisecond)
	}
	st := cancelImage(t, r, model.KindShell)
	if st.Status != model.ImageMissing || st.Error != "" || st.JobID != "" || f.loads != 0 || f.images[images.Tag("shell")] {
		t.Fatalf("after cancel %+v loads %d", st, f.loads)
	}
	if fileExists(part) {
		t.Fatal("a canceled download must leave nothing")
	}
	if dl, ld := lastJob(t, r, model.JobImageDownload, model.KindShell), lastJob(t, r, model.JobImageLoad, model.KindShell); dl.State != model.JobCanceled || ld.State != model.JobCanceled {
		t.Fatalf("jobs %+v %+v", dl, ld)
	}
	fx.mu.Lock()
	close(fx.gate)
	fx.gate = nil
	fx.mu.Unlock()
	prepareImage(t, r, model.KindShell, "")
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady {
		t.Fatalf("row %+v", row)
	}
}

func TestCancelMidLoad(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
	prepareImage(t, r, model.KindShell, "")
	if got := <-f.imageWaiting; got != "load" {
		t.Fatalf("waiting %s", got)
	}
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageLoading {
		t.Fatalf("row %+v", row)
	}
	st := cancelImage(t, r, model.KindShell)
	if st.Status != model.ImageMissing || st.Error != "" || f.images[images.Tag("shell")] {
		t.Fatalf("a canceled load must leave no image: %+v %v", st, f.images)
	}
	if fileExists(filepath.Join(r.cfg.Home, "images", tarballName("shell"))) {
		t.Fatal("a canceled load must leave no tarball")
	}
	if ld := lastJob(t, r, model.JobImageLoad, model.KindShell); ld.State != model.JobCanceled {
		t.Fatalf("load job %+v", ld)
	}
}

// The engine finishes an import after the upload ended, even when the
// client went away: a cancel then must wait for it and remove the image.
func TestCancelLoadAfterUpload(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	f.loadDelay, f.imageWaiting = 300*time.Millisecond, make(chan string, 1)
	prepareImage(t, r, model.KindShell, "")
	if got := <-f.imageWaiting; got != "loaded" {
		t.Fatalf("waiting %s", got)
	}
	ld := lastJob(t, r, model.JobImageLoad, model.KindShell)
	j, err := r.Jobs().Cancel(context.Background(), ld.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != model.JobCanceled {
		t.Fatalf("job %+v", j)
	}
	f.mu.Lock()
	tagged, layer := f.images[images.Tag("shell")], len(f.untagged)
	f.mu.Unlock()
	if tagged || layer != 0 {
		t.Fatalf("a canceled load left the tag (%v) or %d new images", tagged, layer)
	}
	if fileExists(filepath.Join(r.cfg.Home, "images", tarballName("shell"))) {
		t.Fatal("a canceled load must leave no tarball")
	}
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageMissing || row.Error != "" {
		t.Fatalf("row %+v", row)
	}
}

// Loads and builds are heavy: a load waits until the build on the same engine ends.
func TestLoadWaitsBehindBuild(t *testing.T) {
	fx := newReleaseFixture(t)
	r, f := releaseRunner(t, fx, testRelease)
	f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 2)
	prepareImage(t, r, model.KindDesktop, model.ImageSourceBuild)
	if got := <-f.imageWaiting; got != "build" {
		t.Fatalf("waiting %s", got)
	}
	prepareImage(t, r, model.KindShell, model.ImageSourceRelease)
	if j := waitJob(t, r, lastJob(t, r, model.JobImageDownload, model.KindShell).ID); j.State != model.JobDone {
		t.Fatalf("a download runs beside a build: %+v", j)
	}
	time.Sleep(100 * time.Millisecond)
	if ld := lastJob(t, r, model.JobImageLoad, model.KindShell); ld.State != model.JobQueued || f.loads != 0 {
		t.Fatalf("the load must wait for the build: %+v loads %d", ld, f.loads)
	}
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageQueued || row.JobID == "" {
		t.Fatalf("row of the waiting load %+v", row)
	}
	f.mu.Lock()
	close(f.imageBlock)
	f.imageBlock = nil
	f.mu.Unlock()
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady {
		t.Fatalf("shell %+v", row)
	}
	if row := waitIdle(t, r, model.KindDesktop); row.Status != model.ImageReady {
		t.Fatalf("desktop %+v", row)
	}
}

// Untagged images of a build.
const (
	baseImage = "sha256:ba5e00000000ba5e00000000"
	layer1    = "sha256:1a1a1a1a1a1a1a1a1a1a1a1a"
	layer2    = "sha256:2b2b2b2b2b2b2b2b2b2b2b2b"
	layer3    = "sha256:3c3c3c3c3c3c3c3c3c3c3c3c"
	stepCont  = "5e5e5e5e5e5e5e5e5e5e5e5e"
)

// buildLeftovers sets up a build that pulls a base image, makes layers and a
// build container, next to images and a container that were there before.
func buildLeftovers(f *fakeBackend) {
	f.images["alpine:pre"] = true
	f.untagged["sha256:oldlayer"] = time.Now().Add(-time.Hour)
	f.addContainer(backend.Container{ID: "userc", Image: "alpine:pre", ImageID: "sha256:alpine:pre", Labels: map[string]string{}})
	f.buildLines = []string{"Step 1/3 : FROM ubuntu:24.04@sha256:ba5e", "Status: Downloaded newer image for ubuntu:24.04@sha256:ba5e"}
	f.buildMakes = []string{baseImage, layer1, layer2, images.Tag("shell")}
	f.buildConts = []backend.Container{{ID: stepCont, Image: layer2, ImageID: layer2}}
}

func checkCleanedUp(t *testing.T, f *fakeBackend) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.images[images.Tag("shell")] || !f.images["alpine:pre"] {
		t.Errorf("images %v: want only the old one", f.images)
	}
	if _, ok := f.untagged["sha256:oldlayer"]; !ok || len(f.untagged) != 1 {
		t.Errorf("untagged %v: want only the old layer", f.untagged)
	}
	if _, ok := f.conts[stepCont]; ok {
		t.Error("the build container stays")
	}
	if _, ok := f.conts["userc"]; !ok {
		t.Error("a container that was there before was removed")
	}
}

func TestBuildCancelCleansUp(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	buildLeftovers(f)
	f.imageBlock, f.imageWaiting = make(chan struct{}), make(chan string, 1)
	st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	<-f.imageWaiting
	if _, err := r.Jobs().Cancel(context.Background(), st.JobID); err != nil {
		t.Fatal(err)
	}
	if j, _ := r.Jobs().Get(st.JobID); j.State != model.JobCanceled {
		t.Fatalf("job %+v", j)
	}
	checkCleanedUp(t, f)
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageMissing || row.Error != "" {
		t.Fatalf("a canceled build leaves the image missing, not failed: %+v", row)
	}
}

func TestBuildFailureCleansUp(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	buildLeftovers(f)
	f.buildErr = errors.New("RUN apt-get install: exit code 100")
	st := prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	if j := waitJob(t, r, st.JobID); j.State != model.JobFailed || !strings.Contains(j.Error, "exit code 100") {
		t.Fatalf("job %+v", j)
	}
	checkCleanedUp(t, f)
	row := imageRow(t, r, model.KindShell)
	if row.Status != model.ImageError || row.Source != model.ImageSourceBuild || !strings.Contains(row.Error, "exit code 100") ||
		!slices.Contains(row.Actions, model.ImageActionPrepare) {
		t.Fatalf("row %+v", row)
	}
	f.buildErr, f.buildMakes, f.buildConts = nil, nil, nil
	prepareImage(t, r, model.KindShell, model.ImageSourceBuild)
	if row := waitIdle(t, r, model.KindShell); row.Status != model.ImageReady || row.Error != "" {
		t.Fatalf("the next prepare clears the error: %+v", row)
	}
}

// imageReaders give the status of the shell image to a client.
var imageReaders = map[string]func(*testing.T, *Runner) string{
	"image list": func(t *testing.T, r *Runner) string { return imageRow(t, r, model.KindShell).Status },
	"node info":  shellInNodeInfo,
}

func shellInNodeInfo(t *testing.T, r *Runner) string {
	t.Helper()
	n, err := r.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, im := range n.Images {
		if im.Kind == model.KindShell {
			return im.Status
		}
	}
	t.Fatalf("no shell image in %+v", n.Images)
	return ""
}

func wantStatus(t *testing.T, r *Runner, when, reader, want string) {
	t.Helper()
	if st := imageReaders[reader](t, r); st != want {
		t.Errorf("%s: the %s shows %q, want %q", when, reader, st, want)
	}
}

// startBuild starts a build that waits. end lets it end with err, and waits for the end of its job.
func startBuild(t *testing.T, r *Runner, f *fakeBackend, err error) (end func()) {
	t.Helper()
	block, waiting := make(chan struct{}), make(chan string, 1)
	f.mu.Lock()
	f.imageBlock, f.imageWaiting, f.buildErr = block, waiting, err
	f.mu.Unlock()
	id := prepareImage(t, r, model.KindShell, model.ImageSourceBuild).JobID
	within(t, "the build", waiting)
	want := model.JobDone
	if err != nil {
		want = model.JobFailed
	}
	return func() {
		close(block)
		waitJobState(t, r, id, want)
	}
}

// duringNextList runs hook when the engine made its next list of shell images, before the caller has it.
func duringNextList(f *fakeBackend, hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imagesListed = map[string]func(){repository(model.KindShell): hook}
}

// makeLate makes the engine late for the node info, until the end of the test.
func makeLate(r *Runner) {
	r.img.mu.Lock()
	defer r.img.mu.Unlock()
	r.img.late[model.EngineDocker] = time.Now().Add(time.Hour)
}

func removeShell(t *testing.T, r *Runner) {
	t.Helper()
	if _, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionRemove}); err != nil {
		t.Fatal(err)
	}
}

// A job that ends while the engine answers never gives the state of another moment.
func TestImageStatusAtTheEndOfAJob(t *testing.T) {
	for reader := range imageReaders {
		t.Run(reader+", the job runs before the read", func(t *testing.T) {
			r, f := releaseRunner(t, nil, "dev")
			duringNextList(f, startBuild(t, r, f, nil))
			wantStatus(t, r, "a read over the end of the build", reader, model.ImageBuilding)
			wantStatus(t, r, "the next read", reader, model.ImageReady)
		})
		t.Run(reader+", the job starts and ends during the read", func(t *testing.T) {
			r, f := releaseRunner(t, nil, "dev")
			duringNextList(f, func() { startBuild(t, r, f, nil)() })
			wantStatus(t, r, "a read that began before the build", reader, model.ImageMissing)
			wantStatus(t, r, "the next read", reader, model.ImageReady)
		})
		t.Run(reader+", a prepare after a failure", func(t *testing.T) {
			r, f := releaseRunner(t, nil, "dev")
			startBuild(t, r, f, errors.New("exit code 100"))()
			duringNextList(f, func() { startBuild(t, r, f, nil)() })
			wantStatus(t, r, "a read that began after the failure", reader, model.ImageError)
			wantStatus(t, r, "the next read", reader, model.ImageReady)
		})
	}
}

// The node info of a late engine has the last known status. A job that worked sets it, and a removal forgets it.
func TestKnownImageStatus(t *testing.T) {
	const reader, notKnown = "node info", model.ImageError
	t.Run("a build and a removal", func(t *testing.T) {
		var later atomic.Int64 // makes the queue forget the jobs that ended
		q := jobs.New("n1", jobs.WithClock(func() time.Time { return time.Now().Add(time.Duration(later.Load())) }))
		t.Cleanup(q.Close)
		f := newFake()
		r := newTestRunner(t, tempHome(t), f, Config{Version: "dev", Jobs: q})
		wantStatus(t, r, "before the build", reader, model.ImageMissing)
		end := startBuild(t, r, f, nil)
		makeLate(r)
		wantStatus(t, r, "during the build", reader, model.ImageBuilding)
		end()
		wantStatus(t, r, "after the build", reader, model.ImageReady)
		later.Store(int64(2 * time.Hour))
		if js := q.List(); len(js) != 0 {
			t.Fatalf("the queue has %+v", js)
		}
		wantStatus(t, r, "after the queue forgot the build", reader, model.ImageReady)
		removeShell(t, r)
		wantStatus(t, r, "after the removal", reader, notKnown)
	})
	t.Run("a removal whose call is cut", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		f.images[images.Tag("shell")], f.cutRemoval = true, true
		wantStatus(t, r, "before the removal", reader, model.ImageReady)
		makeLate(r)
		if _, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionRemove}); err == nil {
			t.Fatal("the removal worked")
		}
		wantStatus(t, r, "after the removal", reader, notKnown)
	})
	t.Run("a removal over a build", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		f.images["knoll/shell:old"] = true
		wantStatus(t, r, "before the removal", reader, model.ImageOutdated)
		makeLate(r)
		duringNextList(f, func() { startBuild(t, r, f, nil)() })
		removeShell(t, r)
		wantStatus(t, r, "after the removal", "image list", model.ImageReady)
		wantStatus(t, r, "after the removal", reader, notKnown)
	})
	t.Run("a build that finds the image", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		block, waiting := make(chan struct{}), make(chan string, 1)
		f.imageBlock, f.imageWaiting = block, waiting
		prepareImage(t, r, model.KindDesktop, model.ImageSourceBuild)
		within(t, "the build of the other image", waiting)
		id := prepareImage(t, r, model.KindShell, model.ImageSourceBuild).JobID
		wantStatus(t, r, "before the image", reader, model.ImageQueued)
		f.mu.Lock()
		f.images[images.Tag("shell")] = true
		f.mu.Unlock()
		wantStatus(t, r, "while the build waits", reader, model.ImageQueued)
		makeLate(r)
		close(block)
		waitJobState(t, r, id, model.JobDone)
		wantStatus(t, r, "after the build", reader, model.ImageReady)
	})
	t.Run("a load that finds the image", func(t *testing.T) {
		fx := newReleaseFixture(t)
		gate := make(chan struct{})
		fx.gate = gate
		r, f := releaseRunner(t, fx, testRelease)
		wantStatus(t, r, "before the load", reader, model.ImageMissing)
		prepareImage(t, r, model.KindShell, model.ImageSourceRelease)
		waitFor(t, "the download", func() bool { return shellInNodeInfo(t, r) == model.ImageDownloading })
		f.mu.Lock()
		f.images[images.Tag("shell")] = true
		f.mu.Unlock()
		makeLate(r)
		close(gate)
		waitJobState(t, r, lastJob(t, r, model.JobImageLoad, model.KindShell).ID, model.JobDone)
		wantStatus(t, r, "after the load", reader, model.ImageReady)
	})
	t.Run("a look that began before a build", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		duringNextList(f, func() { startBuild(t, r, f, nil)() })
		wantStatus(t, r, "a read that began before the build", reader, model.ImageMissing)
		makeLate(r)
		wantStatus(t, r, "the next read", reader, model.ImageReady)
	})
	t.Run("a look that began before a removal", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		f.images[images.Tag("shell")] = true
		duringNextList(f, func() { removeShell(t, r) })
		wantStatus(t, r, "a read that began before the removal", reader, model.ImageReady)
		makeLate(r)
		wantStatus(t, r, "the next read", reader, notKnown)
	})
	t.Run("a load that is canceled after its tag", func(t *testing.T) {
		r, f := releaseRunner(t, newReleaseFixture(t), testRelease)
		wantStatus(t, r, "before the load", reader, model.ImageMissing)
		waiting := make(chan string, 1)
		f.mu.Lock()
		f.imageBlock, f.imageWaiting = make(chan struct{}), waiting
		f.mu.Unlock()
		prepareImage(t, r, model.KindShell, model.ImageSourceRelease)
		within(t, "the load", waiting)
		wantStatus(t, r, "during the load", reader, model.ImageLoading)
		makeLate(r)
		cancelImage(t, r, model.KindShell)
		wantStatus(t, r, "after the cancel", reader, model.ImageMissing)
	})
	t.Run("a build in the engine before", func(t *testing.T) {
		r, f := releaseRunner(t, nil, "dev")
		end := startBuild(t, r, f, nil)
		shellInNodeInfo(t, r)
		r.engineMu.Lock()
		info := *r.conns[model.EngineDocker].info
		info.Identity = "another engine"
		r.conns[model.EngineDocker].info = &info
		r.engineMu.Unlock()
		makeLate(r)
		end()
		wantStatus(t, r, "after the build", reader, notKnown)
	})
}

// With only older versions, the image is outdated, the node is ready and
// dens start from the newest older tag.
func TestCreateFromOutdatedImage(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	f.images["knoll/shell:0.1.0"] = true
	f.images["knoll/shell:0.2.0"] = true
	f.created["knoll/shell:0.1.0"] = time.Now().Add(-2 * time.Hour)
	f.created["knoll/shell:0.2.0"] = time.Now().Add(-time.Hour)
	f.images[images.Tag("desktop")] = true
	ctx := context.Background()
	if row := imageRow(t, r, model.KindShell); row.Status != model.ImageOutdated || !slices.Contains(row.Actions, model.ImageActionPrepare) {
		t.Fatalf("row %+v", row)
	}
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Ready || len(info.Images) != 2 {
		t.Fatalf("outdated images are usable: %+v", info)
	}
	for _, im := range info.Images {
		if im.Kind == model.KindShell && im.Status != model.ImageOutdated {
			t.Fatalf("node image %+v", im)
		}
	}
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	if b.Image != "knoll/shell:0.2.0" {
		t.Fatalf("create uses the newest older tag, got %s", b.Image)
	}
	waitState(t, r, b.ID, model.StateRunning)
}

func TestRemoveImageKeepsUsedVersions(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	ref := images.Tag("shell")
	f.images[ref] = true
	f.images["knoll/shell:old"] = true
	imageRow(t, r, model.KindShell) // connect the engine before the record exists
	insertDen(t, r, "busy", ref)
	st, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionRemove})
	if err != nil {
		t.Fatal(err)
	}
	if f.images["knoll/shell:old"] || !f.images[ref] || st.Status != model.ImageReady || slices.Contains(st.Actions, model.ImageActionRemove) {
		t.Fatalf("after remove %+v images %v", st, f.images)
	}
	_, err = r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionRemove})
	if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("remove of a used image: want 409 naming the den, got %v", err)
	}
	if !f.images[ref] {
		t.Fatal("a used image was removed")
	}
}

func TestRemoveImageNotUsed(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	f.images[images.Tag("desktop")] = true
	st, err := r.ImageAction(context.Background(), model.KindDesktop, model.ImageActionRequest{Action: model.ImageActionRemove})
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != model.ImageMissing || f.images[images.Tag("desktop")] || !slices.Equal(st.Actions, []string{model.ImageActionPrepare}) {
		t.Fatalf("after remove %+v", st)
	}
}

// endedImageJob queues an image job of kind on engine that ends in state (failed or canceled).
func endedImageJob(t *testing.T, r *Runner, engine, kind, target, state string) string {
	t.Helper()
	run := func(context.Context, func(*model.Progress)) error { return errors.New("network down") }
	if state == model.JobCanceled {
		run = func(ctx context.Context, _ func(*model.Progress)) error { <-ctx.Done(); return ctx.Err() }
	}
	j, _ := r.Jobs().Enqueue(jobs.Spec{Kind: kind, Engine: engine, Target: target, Run: run})
	if state == model.JobCanceled {
		waitJobState(t, r, j.ID, model.JobRunning)
		if _, err := r.Jobs().Cancel(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
	}
	waitJobState(t, r, j.ID, state)
	return j.ID
}

func TestRemoveImageDismissesEndedJobs(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	engine := imageRow(t, r, model.KindDesktop).Engine
	f.images[images.Tag("desktop")] = true
	canceled := endedImageJob(t, r, engine, model.JobImageDownload, "desktop", model.JobCanceled)
	failed := endedImageJob(t, r, engine, model.JobImageLoad, "desktop", model.JobFailed)
	shell := endedImageJob(t, r, engine, model.JobImageDownload, "shell", model.JobFailed)
	release := make(chan struct{})
	defer close(release)
	running, _ := r.Jobs().Enqueue(jobs.Spec{Kind: model.JobImageBuild, Engine: engine, Target: "shell", Run: func(context.Context, func(*model.Progress)) error {
		<-release
		return nil
	}})
	waitJobState(t, r, running.ID, model.JobRunning)
	if st := imageRow(t, r, model.KindDesktop); !slices.Contains(st.Actions, model.ImageActionDismiss) {
		t.Fatalf("a failed prepare offers dismiss: %v", st.Actions)
	}

	st, err := r.ImageAction(context.Background(), model.KindDesktop, model.ImageActionRequest{Action: model.ImageActionRemove})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(st.Actions, model.ImageActionDismiss) {
		t.Fatalf("after remove the image offers dismiss: %v", st.Actions)
	}
	for _, id := range []string{canceled, failed} {
		if _, ok := r.Jobs().Get(id); ok {
			t.Errorf("job %s of the removed image is still in the list", id)
		}
	}
	if j, ok := r.Jobs().Get(shell); !ok || j.State != model.JobFailed {
		t.Errorf("the failed job of another kind went: %+v", j)
	}
	if j, ok := r.Jobs().Get(running.ID); !ok || j.State != model.JobRunning {
		t.Errorf("a running job changed: %+v", j)
	}
}

func TestDismissImageJobs(t *testing.T) {
	r, _ := releaseRunner(t, nil, "dev")
	engine := imageRow(t, r, model.KindShell).Engine
	if st := imageRow(t, r, model.KindShell); slices.Contains(st.Actions, model.ImageActionDismiss) {
		t.Fatalf("nothing to dismiss, but actions %v", st.Actions)
	}
	failed := endedImageJob(t, r, engine, model.JobImageDownload, "shell", model.JobFailed)
	st, err := r.ImageAction(context.Background(), model.KindShell, model.ImageActionRequest{Action: model.ImageActionDismiss})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Jobs().Get(failed); ok || slices.Contains(st.Actions, model.ImageActionDismiss) {
		t.Fatalf("after dismiss: job kept %v, actions %v", ok, st.Actions)
	}
}

func TestImageActionErrors(t *testing.T) {
	r, _ := releaseRunner(t, nil, "dev")
	ctx := context.Background()
	if _, err := r.ImageAction(ctx, "gpu", model.ImageActionRequest{Action: model.ImageActionPrepare}); Code(err) != model.ErrNotFound {
		t.Errorf("unknown kind: %v", err)
	}
	if _, err := r.ImageAction(ctx, model.KindShell, model.ImageActionRequest{Action: "zap"}); Code(err) != model.ErrBadRequest {
		t.Errorf("unknown action: %v", err)
	}
	if _, err := r.ImageAction(ctx, model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare, Source: "ftp"}); Code(err) != model.ErrBadRequest {
		t.Errorf("unknown source: %v", err)
	}
	if _, err := r.ImageAction(ctx, model.KindShell, model.ImageActionRequest{Action: model.ImageActionPrepare, Engine: "nope"}); Code(err) != model.ErrNotFound {
		t.Errorf("unknown engine: %v", err)
	}
}

func TestPullProgress(t *testing.T) {
	ps := &pullState{ref: "alpine:3", layers: map[string]*layerBytes{}, started: time.Now().Add(-2 * time.Second)}
	for _, m := range []backend.ImageProgress{
		{ID: "3", Status: "Pulling from library/alpine"},
		{ID: "a", Status: "Pulling fs layer"},
		{ID: "b", Status: "Pulling fs layer"},
		{ID: "a", Status: "Downloading", Current: 100, Total: 400},
		{ID: "b", Status: "Downloading", Current: 50, Total: 100},
		{ID: "b", Status: "Download complete"},
		{ID: "b", Status: "Extracting", Current: 10, Total: 100},
		{Status: "Digest: sha256:abc"},
	} {
		ps.update(m)
	}
	p := ps.snapshot(ps.started.Add(2 * time.Second))
	if p.BytesDone != 200 || p.BytesTotal != 500 || p.Percent != 40 || p.BytesPerSec != 75 || p.EtaSec != 4 || p.Step != "Pull alpine:3" {
		t.Fatalf("progress %+v", p)
	}
}

func TestPullImageReportsProgress(t *testing.T) {
	r, f := releaseRunner(t, nil, "dev")
	if r.pullProgress("b1") != nil {
		t.Fatal("no pull runs")
	}
	if err := r.pullImage(context.Background(), f, "b1", "alpine:3"); err != nil {
		t.Fatal(err)
	}
	if r.pullProgress("b1") != nil || !f.images["alpine:3"] {
		t.Fatal("a finished pull must not report progress")
	}
}
