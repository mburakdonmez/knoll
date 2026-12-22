package server

import (
	"context"
	"encoding/json"
	"io"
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

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// runUntilCanceled is a job that ends only with its context.
func runUntilCanceled(ctx context.Context, _ func(*model.Progress)) error {
	<-ctx.Done()
	return ctx.Err()
}

func enqueue(t *testing.T, q *jobs.Queue, kind, title string) model.Job {
	t.Helper()
	j, err := q.Enqueue(jobs.Spec{Kind: kind, Title: title, Engine: "docker", Target: "desktop", Run: runUntilCanceled})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// The quit of the desktop app looks at the jobs before it closes the server: the close cancels them. With a job,
// the update waits for the next quit. Without one, it installs after the close.
func TestQuitChecksJobsBeforeTheClose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake knoll is a shell script")
	}
	for _, busy := range []bool{true, false} {
		fakeNodes(t)
		plan := update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
			Target: filepath.Join(t.TempDir(), "knoll")}
		if err := os.WriteFile(plan.Target, []byte("#!/bin/sh\necho 'knoll version v0.2.90'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		repo := newPrivateRepo(t, "0.2.91", plan.Asset(update.Version{Minor: 2, Patch: 91}), cliArchive(t, "0.2.91"))
		cfg := testConfig(t)
		if err := update.SaveSettings(cfg.Home, model.UpdateModeAuto, "", &repo.token); err != nil {
			t.Fatal(err)
		}
		var s *Server
		var closedAtStart []bool
		cfg.Updates = &update.Config{Version: "v0.2.90", Plan: plan, Desktop: true, Quit: func() {}, FirstCheck: time.Millisecond, NewSource: repo.source,
			StartUpdater: func(_, id string) error {
				closedAtStart = append(closedAtStart, s.jobs.Closed())
				f, err := update.ReadRun(cfg.Home, id)
				if err != nil {
					return err
				}
				f.UpdaterPID = os.Getpid()
				return update.WriteRun(cfg.Home, f)
			}}
		s = start(t, cfg)
		waitFor(t, "the download", func() bool { return s.updates.Status().State == model.UpdateReady })
		var j model.Job
		if busy {
			j = enqueue(t, s.jobs, model.JobImageBuild, "Build Desktop image")
		}
		if err := s.Quit(); err != nil {
			t.Fatal(err)
		}
		if busy {
			if got, _ := s.jobs.Get(j.ID); len(closedAtStart) != 0 || got.State != model.JobCanceled {
				t.Fatalf("the update installs although a job ran at the quit: %v, %+v", closedAtStart, got)
			}
		} else if !slices.Equal(closedAtStart, []bool{true}) {
			t.Fatalf("the updater must start one time, after the close: %v", closedAtStart)
		}
	}
}

// Update now of the local hub answers 409 conflict with the title of the job.
func TestApplyRefusesDuringAnImageJob(t *testing.T) {
	fakeNodes(t)
	plan := update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Target: filepath.Join(t.TempDir(), "knoll")}
	repo := newPrivateRepo(t, "0.2.91", plan.Asset(update.Version{Minor: 2, Patch: 91}), cliArchive(t, "0.2.91"))
	cfg := testConfig(t)
	if err := update.SaveSettings(cfg.Home, "", "", &repo.token); err != nil {
		t.Fatal(err)
	}
	cfg.Updates = &update.Config{Version: "v0.2.90", Plan: plan, FirstCheck: time.Hour, NewSource: repo.source,
		StartUpdater: func(string, string) error { t.Error("the updater started"); return nil }}
	s := start(t, cfg)
	enqueue(t, s.jobs, model.JobImageDownload, "Download Desktop image")
	var eb model.ErrorBody
	code, body := doHdr(t, "POST", s.LocalURL()+"/api/v1/updates/apply", s.LocalToken(), nil, nil, nil)
	json.Unmarshal([]byte(body), &eb)
	if code != 409 || eb.Error.Code != model.ErrConflict || !strings.Contains(eb.Error.Message, `"Download Desktop image" runs`) {
		t.Fatalf("apply = %d %s", code, body)
	}
}

// A runtime that starts without a job makes an update wait. One with a job waits by the rule of the jobs, so a
// stuck job does not block for ever through the state of its runtime.
func TestEngineBusyLeavesJobsToTheQueue(t *testing.T) {
	fakeNodes(t)
	prev := startNode
	var mu sync.Mutex
	eng := model.Engine{ID: "builtin", Name: "Built-in", Status: model.EngineStarting}
	startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
		h, c, err := prev(ctx, cfg)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/engines" {
				mu.Lock()
				defer mu.Unlock()
				writeNodeJSON(w, http.StatusOK, []model.Engine{eng})
				return
			}
			h.ServeHTTP(w, r)
		}), c, err
	}
	t.Cleanup(func() { startNode = prev })
	s := start(t, testConfig(t))
	if why := s.engineBusy(context.Background()); !strings.Contains(why, "Built-in") {
		t.Fatalf("a runtime that starts: %q", why)
	}
	mu.Lock()
	eng.JobID = "job_1"
	mu.Unlock()
	if why := s.engineBusy(context.Background()); why != "" {
		t.Fatalf("a runtime with a job: %q", why)
	}
}

// oldNode is a node behind a relay that answers like version v: it upgrades at once, whatever runs there.
type oldNode struct {
	mu       sync.Mutex
	version  string
	features []string
	reads    int // GET /api/v1/jobs
	upgrades int
}

func (n *oldNode) wrap(t *testing.T) {
	prev := startNode
	startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
		h, c, err := prev(ctx, cfg)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.mu.Lock()
			defer n.mu.Unlock()
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/node":
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				var info model.NodeInfo
				json.Unmarshal(rec.Body.Bytes(), &info)
				info.Version, info.APIFeatures = n.version, n.features
				info.Update = &model.UpdateStatus{Current: n.version, Latest: "9.9.9", State: model.UpdateAvailable}
				writeNodeJSON(w, http.StatusOK, info)
			case "GET /api/v1/jobs":
				n.reads++
				writeNodeJSON(w, http.StatusOK, cfg.Jobs.List())
			case "POST /api/v1/upgrade":
				n.upgrades++
				writeNodeJSON(w, http.StatusAccepted, model.UpgradeResponse{})
			default:
				h.ServeHTTP(w, r)
			}
		}), c, err
	}
	t.Cleanup(func() { startNode = prev })
}

func (n *oldNode) count() (reads, upgrades int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reads, n.upgrades
}

// A v0.3.1 node restarts during an image job. The hub refuses its upgrade in place of the node, for every
// client. Without a job the upgrade goes on, and a node with update_waits gets no more request.
func TestHubRefusesUpgradeOfOldNodeWithJob(t *testing.T) {
	fakeNodes(t)
	old := &oldNode{version: "0.3.1", features: slices.DeleteFunc(model.NodeFeatures(), func(f string) bool { return f == model.FeatureUpdateWaits })}
	old.wrap(t)

	relayCfg := testConfig(t)
	relayCfg.RelayHost, relayCfg.RelayListen, relayCfg.NoRunner = true, anyPort, true
	relay := start(t, relayCfg)
	relayURL := "http://" + relay.RelayAddr()
	if code, body := doHdr(t, "POST", relayURL+"/api/v1/auth/signup", "", nil, model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: relay.RelaySetupCode()}, nil); code != 200 {
		t.Fatalf("signup = %d %s", code, body)
	}
	hubCfg := testConfig(t)
	hubCfg.NoRunner = true
	hubCfg.Updates = &update.Config{Version: "v0.3.2", Plan: update.Plan{Method: model.UpdateMethodSelf, Kind: update.KindCLI}, FirstCheck: time.Hour,
		NewSource: func(update.Settings) *update.Source { return &update.Source{Mirror: "http://127.0.0.1:1"} }}
	hub := start(t, hubCfg)
	loginProfile(t, hub, relayURL)
	node := start(t, testConfig(t))
	if code, body := doHdr(t, "POST", node.LocalURL()+"/api/v1/links", node.LocalToken(), nil, model.LinkRequest{Profile: loginProfile(t, node, relayURL)}, nil); code != 200 {
		t.Fatalf("link = %d %s", code, body)
	}
	var ref string
	waitFor(t, "the node online at the hub", func() bool {
		var ns []model.NodeSummary
		do(t, "GET", hub.LocalURL()+"/api/v1/nodes", hub.LocalToken(), nil, &ns)
		for _, n := range ns {
			if n.ID == node.nodeID && n.Online {
				ref = n.Ref
				return true
			}
		}
		return false
	})
	upgrade := func() (int, string) {
		return doHdr(t, "POST", hub.LocalURL()+"/api/v1/nodes/"+ref+"/api/v1/upgrade", hub.LocalToken(), nil, nil, nil)
	}

	j := enqueue(t, node.jobs, model.JobImageBuild, "Build Desktop image")
	var eb model.ErrorBody
	code, body := upgrade()
	json.Unmarshal([]byte(body), &eb)
	if _, ups := old.count(); code != 409 || eb.Error.Code != model.ErrConflict || !strings.Contains(eb.Error.Message, "Build Desktop image") || ups != 0 {
		t.Fatalf("upgrade of a v0.3.1 node with a build = %d %s, %d upgrades", code, body, ups)
	}
	if _, err := node.jobs.Cancel(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := upgrade(); code != 202 {
		t.Fatalf("upgrade of a v0.3.1 node = %d %s", code, body)
	}
	reads, _ := old.count()
	old.mu.Lock()
	old.features = model.NodeFeatures()
	old.mu.Unlock()
	if code, body := upgrade(); code != 202 {
		t.Fatalf("upgrade of a new node = %d %s", code, body)
	}
	if r, ups := old.count(); r != reads || ups != 2 {
		t.Fatalf("%d job reads (before: %d), %d upgrades", r, reads, ups)
	}
}
