package nodeapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
)

func TestMetricsRouting(t *testing.T) {
	h := New(nil)
	for _, tt := range []struct{ method, path string }{
		{"POST", "/api/v1/metrics/current"},
		{"DELETE", "/api/v1/metrics/node"},
		{"PUT", "/api/v1/metrics/dens/0123456789ab"},
		{"POST", "/api/v1/metrics/dens/0123456789ab/processes"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
		if rec.Code != http.StatusMethodNotAllowed || errorBody(t, rec).Code != model.ErrBadRequest {
			t.Errorf("%s %s: status %d", tt.method, tt.path, rec.Code)
		}
	}
}

// The metrics routes of a node without an engine: ranges, steps, errors and
// the link scope of dens, deleted ones included.
func TestMetricsRoutes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", home)
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("XDG_RUNTIME_DIR", home)
	t.Setenv("DOCKER_HOST", "unix://"+home+"/no-docker.sock")
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, b := range []struct{ id, name string }{{"aaaaaaaaaaaa", "kept"}, {"bbbbbbbbbbbb", "gone"}} {
		rec := store.Record{Den: model.Den{ID: b.id, Name: b.name, Kind: model.KindShell, Isolation: model.RuntimeRunc,
			Image: "img", State: model.StateRunning, Engine: model.EngineDocker, CreatedAt: time.Now(),
			Resources: model.Resources{CPUs: 1, MemoryMB: 1024}}, ContainerID: "c" + b.id, LinkID: "link-a"}
		if err := st.Insert(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Delete(ctx, "bbbbbbbbbbbb"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	r, err := runner.New(ctx, runner.Config{Home: home, BuiltinOff: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	h := New(r)
	do := func(link, path string, status int, out any) model.ErrorDetail {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		if link != "" {
			req = req.WithContext(runner.WithLink(req.Context(), link))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("GET %s (link %q): status %d, want %d: %s", path, link, rec.Code, status, rec.Body.String())
		}
		if status >= 400 {
			return errorBody(t, rec)
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		return model.ErrorDetail{}
	}

	var cur model.MetricsCurrent
	do("", "/api/v1/metrics/current", 200, &cur)
	if cur.Node.NodeID != r.NodeID() || len(cur.Dens) != 1 || cur.Dens[0].Name != "kept" || !cur.Dens[0].At.IsZero() {
		t.Fatalf("current %+v", cur)
	}
	do("link-b", "/api/v1/metrics/current", 200, &cur)
	if len(cur.Dens) != 0 {
		t.Fatalf("current of another link %+v", cur.Dens)
	}

	now := time.Now().Unix()
	var h1 model.MetricHistory
	do("", fmt.Sprintf("/api/v1/metrics/node?from=%d&to=%d&step=60", now-86400, now), 200, &h1)
	if h1.Step != 60 || h1.NodeID != r.NodeID() || h1.Points == nil || h1.CPULimit <= 0 || h1.To.Unix() != now {
		t.Fatalf("node history %+v", h1)
	}
	old := time.Now().UTC().Add(-40 * 24 * time.Hour).Truncate(time.Second)
	do("", "/api/v1/metrics/node?from="+old.Format(time.RFC3339)+"&to="+old.Add(6*time.Hour).Format(time.RFC3339), 200, &h1)
	if h1.Step != 3600 || !h1.From.Equal(old) {
		t.Fatalf("an old range takes the hourly points: %+v", h1)
	}
	for _, q := range []string{
		"from=yesterday", "to=-5", "step=0", "step=x",
		"from=2026-11-02T10:00:00Z&to=2026-11-02T09:00:00Z",
		"from=" + strconv.FormatInt(now-401*86400, 10),
		"from=" + strconv.FormatInt(now-30*86400, 10) + "&step=900",
	} {
		if e := do("", "/api/v1/metrics/node?"+q, 400, nil); e.Code != model.ErrBadRequest || e.Message == "" {
			t.Errorf("%s: %+v", q, e)
		}
	}

	var hb model.MetricHistory
	do("link-a", "/api/v1/metrics/dens/aaaaaaaaaaaa", 200, &hb)
	if hb.DenID != "aaaaaaaaaaaa" || hb.CPULimit != 1 || hb.MemoryLimit != 1<<30 || hb.Step != 10 {
		t.Fatalf("den history %+v", hb)
	}
	do("link-a", "/api/v1/metrics/dens/bbbbbbbbbbbb", 200, &hb)
	for _, p := range []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb", "cccccccccccc", "not-an-id"} {
		if e := do("link-b", "/api/v1/metrics/dens/"+p, 404, nil); e.Code != model.ErrNotFound {
			t.Errorf("%s of another link: %+v", p, e)
		}
	}

	do("", "/api/v1/metrics/dens/cccccccccccc/processes", 404, nil)
	do("link-b", "/api/v1/metrics/dens/aaaaaaaaaaaa/processes", 404, nil)
	do("", "/api/v1/metrics/dens/aaaaaaaaaaaa/processes?limit=x", 400, nil)
	do("", "/api/v1/metrics/dens/aaaaaaaaaaaa/processes?limit=500", 400, nil)
	// Without its engine the den does not run.
	do("", "/api/v1/metrics/dens/aaaaaaaaaaaa/processes", 409, nil)
}
