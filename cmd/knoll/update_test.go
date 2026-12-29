package main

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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
	"github.com/mburakdonmez/knoll/internal/update"
)

// updateHost is a running Knoll with a job list, and a release mirror whose v9.9.9 has no signature: an update
// that passes the check of the jobs stops at the signature, before it installs anything.
type updateHost struct {
	home string
	jobs []model.Job // nil: a Knoll without a job list
	// files are the files of the release v9.9.9 (default: SHA256SUMS without a signature), and onDownload runs before the
	// download of its package.
	files      map[string][]byte
	onDownload func()
	hangs      func(path string) bool // the running Knoll does not answer these requests
	noRunner   bool                   // the running Knoll has no node

	mu    sync.Mutex
	calls []string // the requests to the running Knoll
}

func newUpdateHost(t *testing.T, plan update.Plan, service bool) *updateHost {
	t.Helper()
	h := &updateHost{home: tempDir(t), files: map[string][]byte{"SHA256SUMS": []byte(strings.Repeat("0", 64) + "  knoll_9.9.9_amd64.deb\n")}}
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/mirror/") {
			name := path.Base(r.URL.Path)
			if strings.HasSuffix(name, ".deb") && h.onDownload != nil {
				h.onDownload()
			}
			if b, ok := h.files[name]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		h.calls = append(h.calls, r.URL.Path)
		h.mu.Unlock()
		if h.hangs != nil && h.hangs(r.URL.Path) {
			<-done
			return
		}
		if h.noRunner && strings.HasPrefix(r.URL.Path, "/api/v1/nodes/") {
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrNotFound, Message: "no such node"}})
			return
		}
		switch r.URL.Path {
		case "/api/v1/settings":
			json.NewEncoder(w).Encode(model.Settings{})
		case "/api/v1/nodes":
			json.NewEncoder(w).Encode([]model.NodeSummary{{ID: "far", Ref: "me:t1:far", Via: "relay"}, {ID: "n1", Ref: "n1", Via: "local", Local: true}})
		case "/api/v1/nodes/n1/api/v1/node":
			json.NewEncoder(w).Encode(model.NodeInfo{ID: "n1"})
		case "/api/v1/nodes/n1/api/v1/jobs":
			h.mu.Lock()
			js := h.jobs
			h.mu.Unlock()
			if js == nil {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(js)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	for k, v := range map[string]string{"KNOLL_HOME": h.home, "KNOLL_LISTEN": strings.TrimPrefix(srv.URL, "http://"), "KNOLL_UPDATE_BASE": srv.URL + "/mirror", "KNOLL_RELEASE_TOKEN": ""} {
		t.Setenv(k, v)
	}
	for name, text := range map[string]string{"local-token": "tok\n", "node-id": "n1\n"} {
		if err := os.WriteFile(filepath.Join(h.home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prevPlan, prevRun := cliPlan, cliRun
	t.Cleanup(func() { cliPlan, cliRun = prevPlan, prevRun })
	cliPlan = func() (update.Plan, error) { return plan, nil }
	cliRun = func(_ context.Context, c update.Command, _ func(string)) error {
		if c.String() != "/usr/bin/systemctl --user is-active --quiet knoll.service" {
			t.Errorf("ran %s", c)
		}
		if !service {
			return exitStatus(3)
		}
		return nil
	}
	return h
}

// exitStatus is the end of a program with this exit code: systemctl is-active ends with 3 for a service that does not run.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

func (h *updateHost) update(t *testing.T) (stderr string, err error) {
	t.Helper()
	return h.updateIn(t, context.Background())
}

func (h *updateHost) updateIn(t *testing.T, ctx context.Context) (stderr string, err error) {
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
	err = c.ExecuteContext(ctx)
	return errOut.String(), err
}

// signDeb gives the release a package and a signature, so that an update gets to its install.
func (h *updateHost) signDeb(t *testing.T) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const deb = "knoll_9.9.9_amd64.deb"
	sum := sha256.Sum256([]byte("package"))
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + deb + "\n")
	h.files = map[string][]byte{deb: []byte("package"), "SHA256SUMS": sums, "SHA256SUMS.sig": []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sums)))}
	prev := cliSource
	t.Cleanup(func() { cliSource = prev })
	cliSource = func(s update.Settings) *update.Source {
		src := update.NewSource(s)
		src.Keys = []ed25519.PublicKey{pub}
		return src
	}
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
			if got := strings.Contains(stderr, `The restart cancels "Build Desktop image".`); got != (tt.name == "build past the limit") {
				t.Fatalf("the note about the job that the restart cancels: %q", stderr)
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
	if stderr, err := h.update(t); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") || strings.Contains(stderr, "jobs") {
		t.Fatalf("update: %v, %q", err, stderr)
	}
}

// A running Knoll without a node, for example only a relay, has no jobs, and nothing to tell.
func TestUpdateOfAKnollWithoutANode(t *testing.T) {
	h := newUpdateHost(t, debPlan, true)
	h.noRunner = true
	if stderr, err := h.update(t); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") || strings.Contains(stderr, "jobs") {
		t.Fatalf("update: %v, %q", err, stderr)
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
	if err := waitsForJob(cmd, h.home, "0.0.0", system, &update.RootStep{Units: []update.SystemUnit{{Name: "knoll.service"}}}); err == nil || !strings.Contains(err.Error(), "A den clone runs") {
		t.Fatalf("a system install that restarts a service: %v", err)
	}
	if err := waitsForJob(cmd, h.home, "0.0.0", system, &update.RootStep{}); err != nil {
		t.Fatalf("a system install without a service: %v", err)
	}
	if err := waitsForJob(cmd, h.home, "0.0.0", update.Plan{Method: model.UpdateMethodSelf}, nil); err != nil {
		t.Fatalf("a plain binary: %v", err)
	}
}

// The limit of the wait counts for `knoll update` too: the first refusal starts it, and after 6 hours the update goes on
// with a new job and tells what the restart cancels.
func TestUpdateWaitsAtMostTheLimit(t *testing.T) {
	h := newUpdateHost(t, debPlan, true)
	now := time.Now()
	h.jobs = []model.Job{{Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: now}}
	if _, err := h.update(t); err == nil || !strings.Contains(err.Error(), "at most 6 hours") {
		t.Fatalf("first try: %v", err)
	}
	w := update.ReadWait(h.home)
	if _, ok := w.End(w.From, now.Add(time.Minute)); !ok {
		t.Fatalf("the refusal is not noted: %+v", w)
	}
	w.First = now.Add(-7 * time.Hour)
	b, _ := json.Marshal(w)
	if err := os.WriteFile(filepath.Join(h.home, "updates", "wait.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	stderr, err := h.update(t)
	if err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") || !strings.Contains(stderr, jobs.WaitOver+".\nThe restart cancels \"Build Desktop image\".\n") {
		t.Fatalf("after the limit: %v, %q", err, stderr)
	}
}

// A job that starts while `knoll update` downloads stops the install. The updater lock belongs to this test, so nothing
// installs also when the check is missing.
func TestUpdateLooksForJobsAfterTheDownload(t *testing.T) {
	h := newUpdateHost(t, debPlan, true)
	release, err := update.LockUpdater(h.home, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h.signDeb(t)
	h.jobs = []model.Job{}
	h.onDownload = func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.jobs = []model.Job{{Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: time.Now()}}
	}
	prevAccess := cliDebAccess
	t.Cleanup(func() { cliDebAccess = prevAccess })
	cliDebAccess = func(*cobra.Command) update.DebAccess { return update.DebAccess{Way: update.DebRootHelper} }
	stderr, err := h.update(t)
	if err == nil || !strings.Contains(err.Error(), "Build Desktop image") || !strings.Contains(stderr, "checksum OK") {
		t.Fatalf("update: %v\n%s", err, stderr)
	}
}

// A signal while sudo sets up the root helper ends `knoll update` as at a question: before the install, with the exit
// code of the signal.
func TestSignalDuringTheRootSetupOfAnUpdate(t *testing.T) {
	catchInterrupts(t)
	target := filepath.Join(tempDir(t), "knoll")
	if err := os.WriteFile(target, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	prevRoot, prevAccess := cliRoot, cliDebAccess
	t.Cleanup(func() { cliRoot, cliDebAccess = prevRoot, prevAccess })
	cliDebAccess = func(*cobra.Command) update.DebAccess { return update.DebAccess{Way: update.DebSetup} }
	for _, plan := range []update.Plan{debPlan, {Method: model.UpdateMethodSystem, Target: target, GOOS: "linux", GOARCH: "amd64"}} {
		for setupErr, text := range map[error]string{
			roothelper.ErrQuestionEnded:   "knoll root-helper status",
			roothelper.ErrEndedAfterSetup: "the root helper is set up",
		} {
			t.Run(plan.Method+"/"+setupErr.Error(), func(t *testing.T) {
				h := newUpdateHost(t, plan, false)
				h.signDeb(t)
				ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
				defer stop()
				setups := 0
				cliRoot = &update.Root{
					Client: &roothelper.Client{Path: filepath.Join(h.home, "no-helper")},
					System: func(context.Context) roothelper.SetupSystem { return roothelper.SetupSystem{Root: true} },
					Setup: func(ctx context.Context, _ roothelper.SetupOptions) (string, error) {
						setups++
						interruptSelf(t)
						<-ctx.Done()
						return "", setupErr
					},
				}
				stderr, err := h.updateIn(t, ctx)
				ee, ok := errors.AsType[*exitError](err)
				if !ok || ee.code != exitInterrupted || !strings.Contains(err.Error(), text) {
					t.Errorf("got %v, want the exit code %d and %q", err, exitInterrupted, text)
				}
				if setups != 1 || strings.Contains(stderr, "Installing") {
					t.Errorf("%d setups, output %q", setups, stderr)
				}
			})
		}
	}
}

func shortJobCheck(t *testing.T) {
	prev := jobCheckTimeout
	jobCheckTimeout = 200 * time.Millisecond
	t.Cleanup(func() { jobCheckTimeout = prev })
}

// A running Knoll that takes the connection and does not answer does not stop its update, and the user learns it.
func TestUpdateDoesNotWaitForAKnollThatHangs(t *testing.T) {
	shortJobCheck(t)
	h := newUpdateHost(t, debPlan, true)
	h.hangs = func(string) bool { return true }
	begun := time.Now()
	stderr, err := h.update(t)
	if err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") || !strings.Contains(stderr, "cannot read the jobs") {
		t.Fatalf("update: %v, %q", err, stderr)
	}
	if took := time.Since(begun); took > 20*time.Second {
		t.Fatalf("the check took %s", took)
	}
}

// The node list waits for the relay of each profile. A relay that does not answer must not hide the jobs of this machine.
func TestUpdateFindsTheJobsWithoutTheNodeList(t *testing.T) {
	h := newUpdateHost(t, debPlan, true)
	h.jobs = []model.Job{{Kind: model.JobImageBuild, Title: "Build Desktop image", State: model.JobRunning, CreatedAt: time.Now()}}
	h.hangs = func(path string) bool { return path == "/api/v1/nodes" }
	if stderr, err := h.update(t); err == nil || !strings.Contains(err.Error(), "Build Desktop image") {
		t.Fatalf("update: %v, %q", err, stderr)
	}
}

// Before the question, the user learns which jobs the restart cancels. A job that blocks gives a refusal, not a note.
func TestNoteLostJobs(t *testing.T) {
	old := time.Now().Add(-7 * time.Hour)
	job := func(title string, created time.Time) model.Job {
		return model.Job{Kind: model.JobImageBuild, Title: title, State: model.JobRunning, CreatedAt: created}
	}
	record := model.Job{Kind: model.JobRecording, Title: "Record dev", State: model.JobRunning, CreatedAt: old}
	for _, tt := range []struct {
		jobs []model.Job
		over bool
		want string
	}{
		{nil, true, ""},
		{[]model.Job{record}, false, ""},
		{[]model.Job{job("A", old), job("B", time.Now())}, false, ""},
		{[]model.Job{job("A", old), record}, false, "Knoll does not wait for a job that runs, or waits in the queue, for more than 6 hours.\nThe restart cancels \"A\".\n"},
		{[]model.Job{job("A", old), job("B", time.Now()), job("C", old)}, true, "The restart cancels \"A\", \"B\" and \"C\".\n"},
	} {
		var b bytes.Buffer
		if noteLostJobs(&b, tt.jobs, tt.over); b.String() != tt.want {
			t.Errorf("over %v: %q, want %q", tt.over, b.String(), tt.want)
		}
	}
}

// The follow of `knoll relay upgrade` ends with the new version, and at once with the reason of a relay host whose install
// waits for a job.
func TestWaitRelayEnds(t *testing.T) {
	reason := jobs.WaitReason(`The job "Build Desktop image" runs`, time.Hour)
	for _, tt := range []struct {
		name string
		last model.UpdateStatus
		want string // in the error; "": the new version runs
	}{
		{"new version", model.UpdateStatus{Current: "0.3.3", State: model.UpdateIdle}, ""},
		{"a job stops the install", model.UpdateStatus{Current: "0.3.2", Latest: "0.3.3", State: model.UpdateError, Error: reason}, reason},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if asked++; asked == 1 {
					json.NewEncoder(w).Encode(model.UpdateStatus{Current: "0.3.2", Latest: "0.3.3", State: model.UpdateDownloading})
					return
				}
				json.NewEncoder(w).Encode(tt.last)
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			got, err := waitRelay(ctx, apiclient.New(srv.URL, "tok"), "", "0.3.3", io.Discard)
			if tt.want == "" && (err != nil || got != "0.3.3") || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) || ctx.Err() != nil {
				t.Fatalf("%q, %v", got, err)
			}
		})
	}
}

// The user learns before the question that the upgrade does not wait for jobs any more.
func TestNoteWaitOver(t *testing.T) {
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for _, tt := range []struct {
		st   *model.UpdateStatus
		note bool
	}{{nil, false}, {&model.UpdateStatus{}, false}, {&model.UpdateStatus{WaitsUntil: &future}, false}, {&model.UpdateStatus{WaitsUntil: &past}, true}, {&model.UpdateStatus{WaitsUntil: &past, NoRestart: true}, false}} {
		var b bytes.Buffer
		noteWaitOver(&b, tt.st)
		if (b.String() == jobs.WaitOver+".\n") != tt.note || !tt.note && b.Len() != 0 {
			t.Errorf("%+v: %q", tt.st, b.String())
		}
	}
}
