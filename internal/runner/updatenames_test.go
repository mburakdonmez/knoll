package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// managerUpdater gives the runner a real update manager, as internal/server does.
type managerUpdater struct{ m *update.Manager }

func (u managerUpdater) NodeUpdate() *model.UpdateStatus { st := u.m.Status(); return &st }

func (u managerUpdater) Upgrade(ctx context.Context, _ model.UpgradeRequest) (model.UpgradeResponse, error) {
	return u.m.Upgrade(ctx, update.Request{By: update.ByNode})
}

// updatingRunner is a runner whose update v0.2.91 is on a mirror. onDownload runs one time, when the update downloads.
func updatingRunner(t *testing.T, onDownload func()) (*Runner, *fakeBackend) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	home := tempHome(t)
	plan := update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Target: filepath.Join(t.TempDir(), "knoll")}
	if err := os.WriteFile(plan.Target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	script := []byte("#!/bin/sh\necho 'knoll version v0.2.91'\n")
	tw.WriteHeader(&tar.Header{Name: "knoll_0.2.91_test/knoll", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg})
	tw.Write(script)
	tw.Close()
	gz.Close()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	asset := plan.Asset(update.Version{Minor: 2, Patch: 91})
	sum := sha256.Sum256(b.Bytes())
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
	files := map[string][]byte{asset: b.Bytes(), "SHA256SUMS": sums, "SHA256SUMS.sig": []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)))}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if name == asset {
			onDownload()
		}
		if files[name] == nil {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(files[name]))
	}))
	t.Cleanup(srv.Close)
	q := jobs.New("node")
	t.Cleanup(q.Close)
	m := update.New(update.Config{Home: home, Version: "v0.2.90", Plan: plan, FirstCheck: time.Hour, Jobs: q,
		Restart:      func(update.Launch) { t.Error("the update restarts Knoll") },
		StartUpdater: func(string, string) error { return errors.New("no updater in this test") },
		NewSource: func(update.Settings) *update.Source {
			return &update.Source{Mirror: srv.URL, Keys: []ed25519.PublicKey{pub}}
		}})
	t.Cleanup(m.Close)
	f := cloneFake()
	return newTestRunner(t, home, f, Config{Jobs: q, Updater: managerUpdater{m}}), f
}

// An update that waits for a den clone tells every team of the node that a clone runs, but not the names of the dens: in
// the refusal, the update status of the node, the update job, and the activity log of the dens of the other team.
func TestUpdateHidesTheDensOfOtherTeams(t *testing.T) {
	a, b := WithLink(context.Background(), "linkA"), WithLink(context.Background(), "linkB")
	var r *Runner
	var f *fakeBackend
	var secret model.Den
	clone := func() (end func()) {
		block := make(chan struct{})
		f.mu.Lock()
		f.commitBlock = block
		f.mu.Unlock()
		release := sync.OnceFunc(func() { close(block) })
		t.Cleanup(release) // before the runner closes: it waits for the clone, also when the test fails
		res, err := r.Clone(a, secret.ID, model.CloneRequest{})
		if err != nil {
			t.Error(err)
			return func() {}
		}
		return func() { release(); waitJob(t, r, res.Job.ID) }
	}
	var end func()
	r, f = updatingRunner(t, func() { end = clone() })
	den := func(ctx context.Context, name string) model.Den {
		d, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return waitState(t, r, d.ID, model.StateRunning)
	}
	secret = den(a, "private-den")
	other := den(b, "other-den")
	check := func(where, text string) {
		t.Helper()
		if !strings.Contains(text, "A den clone runs") || strings.Contains(text, "private-den") {
			t.Errorf("%s: %q", where, text)
		}
	}

	endFirst := clone()
	_, err := r.Upgrade(b, model.UpgradeRequest{})
	if err == nil {
		t.Fatal("the upgrade does not wait for the clone")
	}
	check("the refusal", err.Error())
	var logged string
	for deadline := time.Now().Add(10 * time.Second); logged == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		page, err := r.Activity().Query(b, other.ID, activity.Query{})
		if err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(page.Events, func(e model.ActivityEvent) bool { return e.Action == "node.upgrade" }); i >= 0 {
			logged = page.Events[i].Error
		}
	}
	check("the activity log", logged)
	endFirst()

	res, err := r.Upgrade(b, model.UpgradeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitJob(t, r, res.Job.ID)
	info, err := r.Info(b)
	if err != nil {
		t.Fatal(err)
	}
	check("the update status", info.Update.Error)
	js := r.VisibleJobs(b)
	i := slices.IndexFunc(js, func(j model.Job) bool { return j.ID == res.Job.ID })
	if i < 0 {
		t.Fatalf("no update job in %+v", js)
	}
	check("the update job", js[i].Error)
	end()
}
