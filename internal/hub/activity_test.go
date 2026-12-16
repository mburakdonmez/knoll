package hub

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// reportNode is a local Node API double that records activity reports.
type reportNode struct {
	features []string
	mu       sync.Mutex
	reports  []model.ActivityReport
	clients  []string
	query    string // of the last activity export
}

func (n *reportNode) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.NodeInfo{ID: "local1", Name: "local1", Version: "0.2.15", APIFeatures: n.features})
	})
	mux.HandleFunc("GET /api/v1/dens/{id}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.Den{ID: r.PathValue("id"), Name: "box", State: model.StateRunning, Ports: []int{8000}})
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/files", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "data") })
	mux.HandleFunc("GET /api/v1/dens/{id}/screenshot", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "png") })
	mux.HandleFunc("GET /api/v1/dens/{id}/activity/export", func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.query = r.URL.RawQuery
		n.mu.Unlock()
		io.WriteString(w, `{"seq":1}`+"\n")
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/export", func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		n.query = r.URL.RawQuery
		n.mu.Unlock()
		io.WriteString(w, "archive")
		switch r.PathValue("id") {
		case "cut":
			panic(http.ErrAbortHandler) // as the node does when the archive breaks off
		case "bug":
			panic("a bug in a handler")
		}
	})
	mux.HandleFunc("POST /api/v1/dens/{id}/activity/events", func(w http.ResponseWriter, r *http.Request) {
		var rep model.ActivityReport
		json.NewDecoder(r.Body).Decode(&rep)
		n.mu.Lock()
		n.reports = append(n.reports, rep)
		n.clients = append(n.clients, r.Header.Get(model.HeaderClient))
		n.mu.Unlock()
		w.WriteHeader(204)
	})
	return mux
}

func (n *reportNode) got() ([]model.ActivityReport, []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.reports), slices.Clone(n.clients)
}

func activityEnv(t *testing.T, features []string) (*env, *reportNode) {
	t.Helper()
	n := &reportNode{features: features}
	home := tempHome(t)
	b := &fakeBackend{localID: "local1", local: n.handler()}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return &env{t: t, home: home, hub: testServer(t, h), h: h, b: b}, n
}

// call is env.do with an X-Knoll-Client header.
func (e *env) call(method, path, client string, body, out any) int {
	e.t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.hub.URL+path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer local-token")
	if client != "" {
		req.Header.Set(model.HeaderClient, client)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("decode %q: %v", raw, err)
		}
	}
	return resp.StatusCode
}

func waitReports(t *testing.T, n *reportNode, count int) ([]model.ActivityReport, []string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		reps, clients := n.got()
		if len(reps) >= count {
			return reps, clients
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %d reports, want %d: %+v", len(reps), count, reps)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHubActivityReports(t *testing.T) {
	e, n := activityEnv(t, []string{model.FeatureActivity})
	dir := t.TempDir()

	if code := e.call("POST", "/api/v1/port-urls", "cli", model.PortURLRequest{Node: "local1", Den: "b1", Port: 8000}, nil); code != 200 {
		t.Fatalf("port url = %d", code)
	}
	reps, clients := waitReports(t, n, 1)
	if reps[0].Action != "port_link.create" || reps[0].Details["port"] != float64(8000) || reps[0].Details["expires_at"] == nil || clients[0] != "cli" {
		t.Fatalf("port link report %+v client %q", reps[0], clients[0])
	}

	var saved model.SavedFile
	if code := e.call("POST", "/api/v1/local/file-downloads", "ui", model.LocalFileDownloadRequest{Node: "local1", Den: "b1", Paths: []string{"/x"}, Path: filepath.Join(dir, "x")}, &saved); code != 200 {
		t.Fatalf("file download = %d", code)
	}
	e.h.reports.Wait()
	if code := e.call("POST", "/api/v1/local/screenshot", "", model.LocalScreenshotRequest{Node: "local1", Den: "b1", Path: dir + "/"}, nil); code != 200 {
		t.Fatalf("screenshot = %d", code)
	}
	reps, clients = waitReports(t, n, 3)
	if reps[1].Action != "file.download.local" || reps[1].Details["bytes"] != float64(4) || clients[1] != "ui" {
		t.Fatalf("file download report %+v client %q", reps[1], clients[1])
	}
	if reps[2].Action != "screenshot.local" || clients[2] != "" {
		t.Fatalf("screenshot report %+v client %q", reps[2], clients[2])
	}

	// A forward: start, stop, then an error on a busy local port.
	port := freeLocalPort(t)
	var f model.Forward
	if code := e.call("POST", "/api/v1/local/forwards", "mcp", model.ForwardRequest{Node: "local1", Den: "b1", RemotePort: 8000, LocalPort: port}, &f); code != 201 {
		t.Fatalf("forward = %d", code)
	}
	e.h.reports.Wait()
	stop := false
	if code := e.call("PATCH", "/api/v1/local/forwards/"+f.ID, "mcp", model.ForwardPatch{Running: &stop}, nil); code != 200 {
		t.Fatalf("stop forward = %d", code)
	}
	e.h.reports.Wait()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port
	if code := e.call("POST", "/api/v1/local/forwards", "", model.ForwardRequest{Node: "local1", Den: "b1", RemotePort: 8000, LocalPort: busyPort}, nil); code != 409 {
		t.Fatalf("busy forward = %d", code)
	}
	reps, clients = waitReports(t, n, 6)
	start, end, fail := reps[3], reps[4], reps[5]
	if start.Action != "forward.start" || start.Target != "8000" || start.Details["local_port"] != float64(port) || start.Details["bind"] != model.DefaultForwardBind ||
		start.Details["mode"] != model.ForwardEphemeral || start.Details["node"] != "local1" || start.Details["remote_port"] != float64(8000) || clients[3] != "mcp" {
		t.Fatalf("forward start %+v client %q", start, clients[3])
	}
	if end.Action != "forward.stop" || end.Details["bytes_in"] == nil || end.Details["connections"] != float64(0) || clients[4] != "mcp" {
		t.Fatalf("forward stop %+v", end)
	}
	if fail.Action != "forward.error" || fail.Result != model.ActivityFailed || fail.Error == "" || fail.Details["local_port"] != float64(busyPort) {
		t.Fatalf("forward error %+v", fail)
	}
}

// A forward error that no request caused (a persistent forward whose port is
// busy when the hub starts again) names the hub as the client.
func TestHubActivityBackgroundForwardError(t *testing.T) {
	e, n := activityEnv(t, []string{model.FeatureActivity})
	port := freeLocalPort(t)
	persist := model.ForwardPersistent
	if code := e.call("POST", "/api/v1/local/forwards", "cli", model.ForwardRequest{Node: "local1", Den: "b1", RemotePort: 8000, LocalPort: port, Mode: persist}, nil); code != 201 {
		t.Fatalf("forward = %d", code)
	}
	waitReports(t, n, 1)
	e.h.Close()
	busy, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	h, err := New(Config{Backend: e.b, Home: e.home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	reps, clients := waitReports(t, n, 2)
	if reps[1].Action != "forward.error" || reps[1].Result != model.ActivityFailed || clients[1] != "hub" {
		t.Fatalf("background forward error %+v client %q", reps[1], clients[1])
	}
	if clients[0] != "cli" {
		t.Fatalf("forward start client %q", clients[0])
	}
}

func TestHubActivityReportsNeedFeature(t *testing.T) {
	e, n := activityEnv(t, []string{})
	if code := e.call("POST", "/api/v1/port-urls", "cli", model.PortURLRequest{Node: "local1", Den: "b1", Port: 8000}, nil); code != 200 {
		t.Fatalf("port url = %d", code)
	}
	e.h.reports.Wait()
	if reps, _ := n.got(); len(reps) != 0 {
		t.Fatalf("reports to a node without the feature: %+v", reps)
	}
}

func TestLocalActivityExport(t *testing.T) {
	e, n := activityEnv(t, []string{model.FeatureActivity})
	dst := filepath.Join(t.TempDir(), "sub", "box-activity.jsonl")
	var saved model.SavedFile
	if code := e.call("POST", "/api/v1/local/activity-exports", "", model.LocalActivityExportRequest{Node: "local1", Den: "b1", Detailed: true, Path: dst}, &saved); code != 200 {
		t.Fatalf("export = %d", code)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != `{"seq":1}`+"\n" || saved.Path != dst || saved.Bytes != int64(len(data)) {
		t.Fatalf("saved %+v %q %v", saved, data, err)
	}
	n.mu.Lock()
	q := n.query
	n.mu.Unlock()
	if q != "detailed=1&format=jsonl" {
		t.Fatalf("export query %q", q)
	}
	if code := e.call("POST", "/api/v1/local/activity-exports", "", model.LocalActivityExportRequest{Node: "local1", Den: "b1", Format: "csv", Path: dst}, nil); code != 200 {
		t.Fatalf("csv export = %d", code)
	}
	n.mu.Lock()
	q = n.query
	n.mu.Unlock()
	if q != "format=csv" {
		t.Fatalf("csv query %q", q)
	}
	for _, bad := range []model.LocalActivityExportRequest{
		{Node: "local1", Den: "b1", Path: "rel/x.jsonl"},
		{Node: "local1", Den: "b1", Path: filepath.Dir(dst)},
		{Node: "local1", Den: "b1", Format: "xml", Path: dst},
		{Node: "local1", Path: dst},
	} {
		if code := e.call("POST", "/api/v1/local/activity-exports", "", bad, nil); code != 400 {
			t.Errorf("export %+v = %d, want 400", bad, code)
		}
	}
}

func TestLocalDenExport(t *testing.T) {
	e, n := activityEnv(t, nil)
	dst := filepath.Join(t.TempDir(), "sub", "box.den.tar.zst")
	var saved model.SavedFile
	if code := e.call("POST", "/api/v1/local/den-exports", "", model.LocalDenExportRequest{Node: "local1", Den: "b1", Live: true, Path: dst}, &saved); code != 200 {
		t.Fatalf("export = %d", code)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "archive" || saved.Path != dst || saved.Bytes != int64(len(data)) {
		t.Fatalf("saved %+v %q %v", saved, data, err)
	}
	n.mu.Lock()
	q := n.query
	n.mu.Unlock()
	if q != "live=true" {
		t.Fatalf("export query %q", q)
	}

	// A cut archive leaves no file, also no part file.
	cut := filepath.Join(filepath.Dir(dst), "cut.den.tar.zst")
	if code := e.call("POST", "/api/v1/local/den-exports", "", model.LocalDenExportRequest{Node: "local1", Den: "cut", Path: cut}, nil); code != 502 {
		t.Fatalf("cut export = %d, want 502", code)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Fatalf("after a cut export the folder has %d entries, want only %s", len(entries), filepath.Base(dst))
	}
	// A bug that panics in a handler fails the request and leaves nothing; the process lives.
	bug := filepath.Join(filepath.Dir(dst), "bug.den.tar.zst")
	if code := e.call("POST", "/api/v1/local/den-exports", "", model.LocalDenExportRequest{Node: "local1", Den: "bug", Path: bug}, nil); code != 502 {
		t.Fatalf("export with a panic = %d, want 502", code)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Fatalf("after a failed export the folder has %d entries, want only %s", len(entries), filepath.Base(dst))
	}
	for _, bad := range []model.LocalDenExportRequest{
		{Node: "local1", Den: "b1", Path: "rel/x.den.tar.zst"},
		{Node: "local1", Den: "b1", Path: filepath.Dir(dst)},
		{Node: "local1", Path: dst},
	} {
		if code := e.call("POST", "/api/v1/local/den-exports", "", bad, nil); code != 400 {
			t.Errorf("export %+v = %d, want 400", bad, code)
		}
	}
}
