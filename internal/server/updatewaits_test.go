package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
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
		Restart:      func(update.Launch) { t.Error("the update restarts Knoll") },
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

// soonNode is a node that notes the order of its close.
type soonNode struct {
	io.Closer
	soon chan struct{}
}

func (n *soonNode) CloseSoon() { close(n.soon) }

// A stop tells the runner first: a job that waits for an engine without an answer can end then.
func TestCloseTellsTheRunnerBeforeTheJobsEnd(t *testing.T) {
	fakeNodes(t)
	start0, soon := startNode, make(chan struct{})
	startNode = func(ctx context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
		h, c, err := start0(ctx, cfg)
		return h, &soonNode{Closer: c, soon: soon}, err
	}
	s := start(t, testConfig(t))
	told := make(chan bool, 1)
	running := make(chan struct{})
	if _, err := s.jobs.Enqueue(jobs.Spec{Kind: model.JobImageLoad, Title: "Load", Engine: "docker", Run: func(ctx context.Context, _ func(*model.Progress)) error {
		close(running)
		<-ctx.Done()
		select {
		case <-soon:
			told <- true
		default:
			told <- false
		}
		return ctx.Err()
	}}); err != nil {
		t.Fatal(err)
	}
	<-running
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !<-told {
		t.Error("the job queue ended before the runner knew it")
	}
}
