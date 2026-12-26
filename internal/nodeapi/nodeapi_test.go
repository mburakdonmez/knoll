package nodeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/update"
)

func TestStatus(t *testing.T) {
	want := map[string]int{
		model.ErrNotFound:      404,
		model.ErrBadRequest:    400,
		model.ErrConflict:      409,
		model.ErrQuotaExceeded: 403,
		model.ErrUnauthorized:  401,
		model.ErrForbidden:     403,
		model.ErrUnavailable:   503,
		model.ErrInternal:      500,
		"something-new":        500,
	}
	for code, status := range want {
		if got := Status(code); got != status {
			t.Errorf("Status(%s) = %d, want %d", code, got, status)
		}
	}
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) model.ErrorDetail {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	var body model.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

// Routing errors are answered before the runner is used, so a nil runner works.
func TestRoutingErrors(t *testing.T) {
	h := New(nil)
	tests := []struct {
		method, path string
		status       int
		code         string
	}{
		{"GET", "/api/v1/nope", 404, model.ErrNotFound},
		{"GET", "/", 404, model.ErrNotFound},
		{"PUT", "/api/v1/dens", 405, model.ErrBadRequest},
		{"POST", "/api/v1/dens/0123456789ab", 405, model.ErrBadRequest},
		{"DELETE", "/api/v1/dens/0123456789ab/exec", 405, model.ErrBadRequest},
		{"POST", "/api/v1/node", 405, model.ErrBadRequest},
		{"GET", "/api/v1/prepare", 405, model.ErrBadRequest},
		{"DELETE", "/api/v1/prepare", 405, model.ErrBadRequest},
		{"POST", "/api/v1/jobs", 405, model.ErrBadRequest},
		{"GET", "/api/v1/jobs/job_1", 405, model.ErrBadRequest},
		{"GET", "/api/v1/jobs/job_1/retry", 405, model.ErrBadRequest},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
		if rec.Code != tt.status {
			t.Errorf("%s %s: status %d, want %d", tt.method, tt.path, rec.Code, tt.status)
			continue
		}
		if e := errorBody(t, rec); e.Code != tt.code || e.Message == "" {
			t.Errorf("%s %s: error %+v", tt.method, tt.path, e)
		}
		if tt.status == 405 && rec.Header().Get("Allow") == "" {
			t.Errorf("%s %s: no Allow header", tt.method, tt.path)
		}
	}
}

func TestBadBodies(t *testing.T) {
	h := New(nil)
	for _, body := range []string{"", "{", "[1,2]"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/dens", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: status %d", body, rec.Code)
			continue
		}
		if e := errorBody(t, rec); e.Code != model.ErrBadRequest {
			t.Errorf("body %q: %+v", body, e)
		}
	}
	// D1: data after the JSON value is refused, as the relay check refuses it.
	for _, body := range []string{`{"delete_on_stop":true} {}`, `{"delete_on_stop":true}}`, `{"delete_on_stop":true} x`} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("PATCH", "/api/v1/dens/0123456789ab", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest || errorBody(t, rec).Code != model.ErrBadRequest {
			t.Errorf("PATCH %q: status %d", body, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("DELETE", "/api/v1/dens/0123456789ab?forget=maybe", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("forget=maybe: status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	big := strings.NewReader(`{"shell":"` + strings.Repeat("a", maxJSONBody) + `"}`)
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/dens/0123456789ab/exec", big))
	if rec.Code != http.StatusRequestEntityTooLarge || errorBody(t, rec).Code != model.ErrBadRequest {
		t.Errorf("oversized JSON: status %d body %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/api/v1/dens/0123456789ab/files?path=/x", strings.NewReader(""))
	req.ContentLength = maxFileBody + 1
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized file: status %d", rec.Code)
	}
	for _, q := range []string{"cols=0", "rows=abc", "cols=1001"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/dens/0123456789ab/terminal?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("terminal %s: status %d", q, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/dens/0123456789ab/logs?tail=x", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("logs tail=x: status %d", rec.Code)
	}
}

// A node without an engine lists no dens, answers creates with 503 and lists engines.
func TestNoRuntimeIs503(t *testing.T) {
	if _, err := os.Stat("/var/run/docker.sock"); err == nil {
		t.Skip("a Docker socket exists on this machine")
	}
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	// BuiltinOff: no test may reach the built-in engine of this machine (on Linux /run/knoll-engine.sock).
	r, err := runner.New(context.Background(), runner.Config{Home: home, BuiltinOff: true})
	if err != nil {
		t.Fatalf("the runner must start without an engine: %v", err)
	}
	defer r.Close()
	h := New(r)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/dens", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("dens without engine: status %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/dens", strings.NewReader(`{"kind":"shell"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create without engine: status %d %s", rec.Code, rec.Body.String())
	}
	if e := errorBody(t, rec); e.Code != model.ErrUnavailable || e.Message != "No runtime on this node. Set one up in Runtimes." {
		t.Fatalf("error %+v", e)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/node", nil))
	var info model.NodeInfo
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.Ready || info.DefaultEngine != "" || len(info.Engines) != 2 {
		t.Fatalf("node: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/engines", nil))
	var engines []model.Engine
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &engines) != nil || len(engines) != 2 {
		t.Fatalf("engines: %d %s", rec.Code, rec.Body.String())
	}
	if engines[0].ID != model.EngineDocker || engines[0].Status != model.EngineNotFound || !strings.Contains(engines[0].Detail, "no-docker.sock") {
		t.Fatalf("docker engine %+v", engines[0])
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/engines/docker", strings.NewReader(`{"action":"set_default"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("set_default docker without docker: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/engines/nope", strings.NewReader(`{"action":"set_default"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown engine: %d", rec.Code)
	}
}

// A call that comes after the close of the runner gets the reason, not the error of the closed store.
func TestCallAfterClose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	r, err := runner.New(context.Background(), runner.Config{Home: home, BuiltinOff: true})
	if err != nil {
		t.Fatal(err)
	}
	h := New(r)
	r.Close()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/dens/aaaaaaaaaaaa/clone", strings.NewReader(`{"live":true}`)))
	if e := errorBody(t, rec); rec.Code != http.StatusServiceUnavailable || e.Code != model.ErrUnavailable || e.Message != runner.ErrClosed.Error() {
		t.Fatalf("status %d, error %+v", rec.Code, e)
	}
}

// The job routes list, cancel and retry the jobs of the runner's queue.
func TestJobRoutes(t *testing.T) {
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	q := jobs.New("n1")
	defer q.Close()
	// BuiltinOff: the built-in engine of this machine would add its auto gVisor update to q.
	r, err := runner.New(context.Background(), runner.Config{Home: home, Jobs: q, BuiltinOff: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r)
	do := func(method, path string, status int, out any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != status {
			t.Fatalf("%s %s: status %d, want %d: %s", method, path, rec.Code, status, rec.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}

	block := make(chan struct{})
	defer close(block)
	run, _ := q.Enqueue(jobs.Spec{Kind: model.JobImageBuild, Title: "Build Desktop image", Engine: "e", Heavy: true,
		Run: func(ctx context.Context, _ func(*model.Progress)) error {
			select {
			case <-block:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
	queued, _ := q.Enqueue(jobs.Spec{Kind: model.JobImageBuild, Title: "Build Shell image", Engine: "e", Heavy: true,
		Run: func(context.Context, func(*model.Progress)) error { return nil }})

	var list []model.Job
	do("GET", "/api/v1/jobs", 200, &list)
	if len(list) != 2 || list[0].ID != run.ID || list[1].ID != queued.ID || list[1].State != model.JobQueued {
		t.Fatalf("jobs %+v", list)
	}
	var j model.Job
	do("DELETE", "/api/v1/jobs/"+queued.ID, 200, &j)
	if j.State != model.JobCanceled || len(j.Actions) != 1 || j.Actions[0] != model.JobActionRetry {
		t.Fatalf("canceled %+v", j)
	}
	do("DELETE", "/api/v1/jobs/"+queued.ID, 409, nil)
	do("DELETE", "/api/v1/jobs/nope", 404, nil)
	do("POST", "/api/v1/jobs/nope/retry", 404, nil)
	do("POST", "/api/v1/jobs/"+run.ID+"/retry", 409, nil)
	do("POST", "/api/v1/jobs/"+queued.ID+"/retry", 200, &j)
	if j.ID != queued.ID || j.State != model.JobQueued {
		t.Fatalf("retried %+v", j)
	}
	do("DELETE", "/api/v1/jobs/"+run.ID, 200, &j)
	if j.State != model.JobCanceled {
		t.Fatalf("canceled running %+v", j)
	}
}

// fakeUpdater answers upgrades like an installation of a given plan.
type fakeUpdater struct{ plan update.Plan }

func (f fakeUpdater) NodeUpdate() *model.UpdateStatus {
	return &model.UpdateStatus{Current: "0.2.90", Latest: "0.2.91", Method: f.plan.Method, Command: f.plan.Command("")}
}

func (f fakeUpdater) Upgrade(ctx context.Context, _ model.UpgradeRequest) (model.UpgradeResponse, error) {
	m := update.New(update.Config{Home: os.TempDir(), Version: "v0.2.90", Plan: f.plan, DebSystem: func() update.DebSystem { return update.DebSystem{} }})
	defer m.Close()
	return m.Upgrade(ctx, update.Request{By: update.ByNode})
}

// A Homebrew cask, and a .deb without the root helper, answer manual_update (the .deb with root_setup);
// the node info shows the version, the features and the update.
func TestUpgradeRouteNamesTheCommand(t *testing.T) {
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	for _, tt := range []struct {
		plan update.Plan
		cmd  string
	}{
		{update.Plan{Method: model.UpdateMethodHomebrew, Kind: update.KindBrewCask}, "brew upgrade --cask " + update.DefaultTap + "/knoll"},
		{update.Plan{Method: model.UpdateMethodDeb, Kind: update.KindDeb}, update.ManualCommand},
	} {
		r, err := runner.New(context.Background(), runner.Config{Home: home, Version: "v0.2.90", Updater: fakeUpdater{tt.plan}, BuiltinOff: true})
		if err != nil {
			t.Fatal(err)
		}
		h := New(r)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/upgrade", strings.NewReader("{}")))
		if d := errorBody(t, rec); rec.Code != 409 || d.Detail != model.DetailManualUpdate || d.Command != tt.cmd || d.RootSetup != (tt.plan.Method == model.UpdateMethodDeb) {
			t.Fatalf("%s: %d %+v", tt.plan.Method, rec.Code, d)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/node", nil))
		var info model.NodeInfo
		json.Unmarshal(rec.Body.Bytes(), &info)
		if info.Version != "v0.2.90" || len(info.APIFeatures) != len(model.NodeFeatures()) || info.Update == nil || info.Update.Latest != "0.2.91" {
			t.Fatalf("info %+v", info)
		}
		r.Close()
	}
}
