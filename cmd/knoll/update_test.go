package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// updateHost is a running Knoll with a job list, and a release mirror whose v9.9.9 has no signature: an update
// that passes the check of the jobs stops at the signature, before it installs anything.
type updateHost struct {
	home string
	jobs []model.Job // nil: a Knoll without a job list

	mu    sync.Mutex
	calls []string // the requests to the running Knoll
}

func newUpdateHost(t *testing.T, plan update.Plan, service bool) *updateHost {
	t.Helper()
	h := &updateHost{home: tempDir(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/mirror/") {
			if r.URL.Path == "/mirror/download/v9.9.9/SHA256SUMS" {
				w.Write([]byte(strings.Repeat("0", 64) + "  knoll_9.9.9_amd64.deb\n"))
				return
			}
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		h.calls = append(h.calls, r.URL.Path)
		h.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/settings":
			json.NewEncoder(w).Encode(model.Settings{})
		case "/api/v1/nodes":
			json.NewEncoder(w).Encode([]model.NodeSummary{{ID: "far", Ref: "me:t1:far", Via: "relay"}, {ID: "n1", Ref: "n1", Via: "local", Local: true}})
		case "/api/v1/nodes/n1/api/v1/jobs":
			if h.jobs == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(h.jobs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{"KNOLL_HOME": h.home, "KNOLL_LISTEN": strings.TrimPrefix(srv.URL, "http://"), "KNOLL_UPDATE_BASE": srv.URL + "/mirror", "KNOLL_RELEASE_TOKEN": ""} {
		t.Setenv(k, v)
	}
	if err := os.WriteFile(filepath.Join(h.home, "local-token"), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prevPlan, prevRun := cliPlan, cliRun
	t.Cleanup(func() { cliPlan, cliRun = prevPlan, prevRun })
	cliPlan = func() (update.Plan, error) { return plan, nil }
	cliRun = func(_ context.Context, c update.Command, _ func(string)) error {
		if c.String() != "/usr/bin/systemctl --user is-active --quiet knoll.service" {
			t.Errorf("ran %s", c)
		}
		if !service {
			return errors.New("inactive")
		}
		return nil
	}
	return h
}

func (h *updateHost) update(t *testing.T) (stderr string, err error) {
	t.Helper()
	cmd, _, err := rootCmd.Find([]string{"update"})
	if err != nil {
		t.Fatal(err)
	}
	c := &cobra.Command{RunE: runUpdate, SilenceErrors: true, SilenceUsage: true}
	c.Flags().AddFlagSet(cmd.Flags())
	var out, errOut bytes.Buffer
	c.SetOut(&out)
	c.SetErr(&errOut)
	c.SetIn(strings.NewReader(""))
	c.SetArgs([]string{"--version", "9.9.9", "--yes"})
	err = c.ExecuteContext(context.Background())
	return errOut.String(), err
}

var debPlan = update.Plan{Method: model.UpdateMethodDeb, Kind: update.KindDeb, Target: "/usr/bin/knoll", GOOS: "linux", GOARCH: "amd64"}

// `knoll update` of a .deb restarts knoll.service: it refuses while the running Knoll has a job that the restart
// cancels, also with --yes. Without such a job, or when it cannot know, it goes on.
func TestUpdateWaitsForTheJobsOfTheRunningKnoll(t *testing.T) {
	now := time.Now()
	old := now.Add(-7 * time.Hour)
	build := model.Job{ID: "job_1", Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: now, StartedAt: &now}
	stuck := build
	stuck.CreatedAt, stuck.StartedAt = old, &old
	queued := build
	queued.State, queued.StartedAt = model.JobQueued, nil
	record := build
	record.Kind = model.JobRecording
	done := build
	done.State = model.JobDone
	for _, tt := range []struct {
		name    string
		service bool
		jobs    []model.Job
		refuses bool
	}{
		{"build", true, []model.Job{record, build}, true},
		{"queued build", true, []model.Job{queued}, true},
		{"build past the limit", true, []model.Job{stuck}, false},
		{"recording", true, []model.Job{record}, false},
		{"done", true, []model.Job{done}, false},
		{"no job", true, []model.Job{}, false},
		{"no service", false, []model.Job{build}, false},
		{"old Knoll without jobs", true, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newUpdateHost(t, debPlan, tt.service)
			h.jobs = tt.jobs
			stderr, err := h.update(t)
			if err == nil {
				t.Fatal("the update has no signature and must fail")
			}
			if got := strings.Contains(err.Error(), "Build Desktop image"); got != tt.refuses {
				t.Fatalf("refuses %v, want %v: %v", got, tt.refuses, err)
			}
			if !tt.refuses && !strings.Contains(err.Error(), "SHA256SUMS.sig") {
				t.Fatalf("it stopped before the release files: %v", err)
			}
			if tt.jobs == nil && !strings.Contains(stderr, "cannot read the jobs") {
				t.Fatalf("no note about the jobs: %q", stderr)
			}
			if !tt.service && len(h.calls) != 0 {
				t.Fatalf("an update without a restart asked the running Knoll: %v", h.calls)
			}
		})
	}
}

// A Knoll that does not answer has no job to wait for.
func TestUpdateWithoutARunningKnoll(t *testing.T) {
	h := newUpdateHost(t, debPlan, true)
	t.Setenv("KNOLL_LISTEN", "127.0.0.1:1")
	if _, err := h.update(t); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") {
		t.Fatalf("update: %v", err)
	}
}

// A system install waits when it restarts a service, and a plain binary never does.
func TestUpdateWaitsOnlyForARestart(t *testing.T) {
	now := time.Now()
	h := newUpdateHost(t, debPlan, true)
	h.jobs = []model.Job{{Kind: model.JobDenClone, Title: "Clone dev to dev-copy", State: model.JobRunning, CreatedAt: now}}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	system := update.Plan{Method: model.UpdateMethodSystem}
	if err := waitsForJob(cmd, h.home, system, &update.RootStep{Units: []update.SystemUnit{{Name: "knoll.service"}}}); err == nil || !strings.Contains(err.Error(), "Clone dev to dev-copy") {
		t.Fatalf("a system install that restarts a service: %v", err)
	}
	if err := waitsForJob(cmd, h.home, system, &update.RootStep{}); err != nil {
		t.Fatalf("a system install without a service: %v", err)
	}
	if err := waitsForJob(cmd, h.home, update.Plan{Method: model.UpdateMethodSelf}, nil); err != nil {
		t.Fatalf("a plain binary: %v", err)
	}
}
