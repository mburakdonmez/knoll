package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/store"
)

func TestMain(m *testing.M) {
	os.Setenv("KNOLL_SUDO", "/nonexistent/knoll-test-sudo") // no test may run the real sudo
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	code := m.Run()
	if shared.rl != nil {
		shared.rl.Close()
		os.RemoveAll(shared.home)
	}
	os.Exit(code)
}

func tempHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// anyPort lets the server bind a port that the kernel picks: no other test takes it before the bind.
const anyPort = "127.0.0.1:0"

// fakeNode is a Node API double that honors the runner's link scope the
// way the real runner does: a scoped caller sees only its link's dens.
type fakeNode struct {
	id     string
	jobs   *jobs.Queue // NodeConfig.Jobs
	back   func()      // NodeConfig.EngineBack
	open   *runner.Sessions
	mu     sync.Mutex
	dens   map[string]string // den id -> link id
	seq    int
	closed bool
	home   string // its knoll.db has the dens that the API made
	down   bool   // the engine does not answer: a delete fails
	other  bool   // another engine is in use: a delete fails
	// A delete and a move of a den hold its lock, as in the runner.
	locks map[string]*sync.Mutex
	// moveErr fails a move. beforeDelete runs in each delete of a den before it has the lock of the den, and
	// onDelete as the work of the engine.
	moveErr                error
	beforeDelete, onDelete func()
	gate                   *runner.LinkGate // NodeConfig.LinkGate
	// onCreate runs in each create before the gate, as the work of an engine, and onInsert while the gate is held.
	onCreate, onInsert func()
}

// create stores a new den, as the runner does for a create, a clone and an import.
func (f *fakeNode) create(w http.ResponseWriter, r *http.Request, link string) {
	f.mu.Lock()
	f.seq++
	id, onCreate, onInsert := fmt.Sprintf("%012x", f.seq), f.onCreate, f.onInsert
	f.mu.Unlock()
	if onCreate != nil {
		onCreate()
	}
	err := f.gate.Insert(link, func() error {
		if onInsert != nil {
			onInsert()
		}
		f.mu.Lock()
		f.dens[id] = link
		f.mu.Unlock()
		return withStore(f.home, func(st *store.Store) error {
			return st.Insert(r.Context(), store.Record{Den: model.Den{ID: id, Name: id, Kind: model.KindShell, State: model.StateRunning, CreatedAt: time.Now()}, LinkID: link})
		})
	})
	if err != nil {
		code := runner.Code(err)
		writeNodeErr(w, nodeapi.Status(code), code, err.Error())
		return
	}
	w.WriteHeader(201)
	b := model.Den{ID: id, Name: "den-" + id, NodeID: f.id, State: model.StateRunning}
	if link != "" {
		b.Labels = map[string]string{backend.LabelLink: link}
	}
	json.NewEncoder(w).Encode(b)
}

func (f *fakeNode) lock(id string) *sync.Mutex {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locks == nil {
		f.locks = map[string]*sync.Mutex{}
	}
	if f.locks[id] == nil {
		f.locks[id] = &sync.Mutex{}
	}
	return f.locks[id]
}

// MoveLinkDens moves the dens as the runner does, without its other checks.
func (f *fakeNode) MoveLinkDens(ctx context.Context, from, to string) (int, error) {
	f.mu.Lock()
	err := f.moveErr
	var ids []string
	for id, l := range f.dens {
		if l == from {
			ids = append(ids, id)
		}
	}
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		l := f.lock(id)
		if !l.TryLock() {
			return 0, &runner.Error{Code: model.ErrConflict, Message: "den " + id + " is busy"}
		}
		defer l.Unlock()
	}
	f.mu.Lock()
	for _, id := range ids {
		f.dens[id] = to
	}
	f.mu.Unlock()
	return len(ids), withStore(f.home, func(st *store.Store) error { return st.MoveLink(ctx, from, to, ids) })
}

// delete deletes a den as the runner does for a removed link.
func (f *fakeNode) delete(w http.ResponseWriter, r *http.Request, id string, visible func(link string) bool) {
	f.mu.Lock()
	before := f.beforeDelete
	f.mu.Unlock()
	if before != nil {
		before()
	}
	l := f.lock(id)
	l.Lock()
	defer l.Unlock()
	f.mu.Lock()
	link, ok := f.dens[id]
	down, other, onDelete := f.down, f.other, f.onDelete
	f.mu.Unlock()
	if !ok || !visible(link) {
		http.Error(w, `{"error":{"code":"not_found"}}`, 404)
		return
	}
	if down {
		w.WriteHeader(409)
		json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailEngineNotReady}})
		return
	}
	if err := runner.DeleteCheck(r.Context()); err != nil {
		writeNodeErr(w, 409, model.ErrConflict, err.Error())
		return
	}
	if other {
		w.WriteHeader(409)
		json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailEngineOther}})
		return
	}
	if onDelete != nil {
		onDelete()
	}
	if err := r.Context().Err(); err != nil {
		writeNodeErr(w, 500, model.ErrInternal, err.Error())
		return
	}
	f.mu.Lock()
	delete(f.dens, id)
	f.mu.Unlock()
	_ = withStore(f.home, func(st *store.Store) error { return st.Delete(r.Context(), id) }) // no row: a den of the test
	w.WriteHeader(204)
}

func (f *fakeNode) Close() error { f.mu.Lock(); f.closed = true; f.mu.Unlock(); return nil }

func (f *fakeNode) isClosed() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.closed }

// bytesPath and a number is a path of a fakeNode whose answer has a body of that many bytes.
const bytesPath = "/api/v1/bytes/"

func (f *fakeNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	link, scoped := runner.LinkFromContext(r.Context())
	visible := func(l string) bool { return !scoped || l == link }
	if r.Method == "POST" {
		switch src, clone := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/dens/"), "/clone"); {
		case clone: // the clone gets the link of its source, also without a scope
			f.mu.Lock()
			link = f.dens[src]
			f.mu.Unlock()
			f.create(w, r, link)
			return
		case r.URL.Path == "/api/v1/dens" || r.URL.Path == "/api/v1/clones" || r.URL.Path == "/api/v1/imports":
			f.create(w, r, link)
			return
		}
	}
	if id, ok := strings.CutPrefix(r.URL.Path, "/api/v1/dens/"); ok && r.Method == "DELETE" {
		f.delete(w, r, id, visible)
		return
	}
	if size, ok := strings.CutPrefix(r.URL.Path, bytesPath); ok {
		n, _ := strconv.Atoi(size)
		w.Header().Set("Content-Length", size)
		w.Write(make([]byte, n))
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	den := func(id string) model.Den {
		b := model.Den{ID: id, Name: "den-" + id, NodeID: f.id, State: model.StateRunning}
		if l := f.dens[id]; l != "" {
			b.Labels = map[string]string{backend.LabelLink: l}
		}
		return b
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/api/v1/node":
		n := 0
		for _, l := range f.dens {
			if visible(l) {
				n++
			}
		}
		json.NewEncoder(w).Encode(model.NodeInfo{ID: f.id, Name: "fake", OS: "linux", Arch: "amd64",
			Engines: []model.NodeEngine{{ID: "docker", Name: "x", Default: true, Ready: true, Isolations: []string{"runc"}, Kinds: []model.DenKind{model.KindShell}}}, DefaultEngine: "docker", Ready: true, Dens: model.DenCounts{Total: n, Running: n}})
	case r.Method == "GET" && r.URL.Path == "/api/v1/dens":
		out := []model.Den{}
		for id, l := range f.dens {
			if visible(l) {
				out = append(out, den(id))
			}
		}
		json.NewEncoder(w).Encode(out)
	default:
		http.NotFound(w, r)
	}
}

type fakeNodeList struct {
	mu    sync.Mutex
	nodes []*fakeNode
}

func (l *fakeNodeList) last() *fakeNode {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nodes[len(l.nodes)-1]
}

func (l *fakeNodeList) count() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.nodes) }

// fakeNodes makes startNode return fake nodes and records them. A runner
// restart keeps the dens (they live in the engine).
func fakeNodes(t *testing.T) *fakeNodeList {
	t.Helper()
	list := &fakeNodeList{}
	prevStart, prevWeb := startNode, webHandler
	startNode = func(_ context.Context, cfg NodeConfig) (http.Handler, io.Closer, error) {
		list.mu.Lock()
		defer list.mu.Unlock()
		n := &fakeNode{id: cfg.NodeID, jobs: cfg.Jobs, back: cfg.EngineBack, open: cfg.Sessions, home: cfg.Home, gate: cfg.LinkGate, dens: map[string]string{}}
		if len(list.nodes) > 0 {
			prev := list.nodes[len(list.nodes)-1]
			prev.mu.Lock()
			for k, v := range prev.dens {
				n.dens[k] = v
			}
			n.seq, n.onDelete = prev.seq, prev.onDelete
			prev.mu.Unlock()
		}
		list.nodes = append(list.nodes, n)
		return n, n, nil
	}
	webHandler = func() http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>ui</html>") })
	}
	t.Cleanup(func() { startNode, webHandler = prevStart, prevWeb })
	return list
}

func testConfig(t *testing.T) Config {
	c := Defaults(tempHome(t))
	c.Listen = anyPort
	c.NodeName = "test-node"
	c.Relay.SecretsStore = "file:plain" // never a real keychain in tests
	return c
}

func start(t *testing.T, cfg Config) *Server {
	t.Helper()
	s, err := Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// do sends a JSON request; token "" means no Authorization header.
func do(t *testing.T, method, url, token string, in, out any) int {
	t.Helper()
	code, _ := doHdr(t, method, url, token, nil, in, out)
	return code
}

func doHdr(t *testing.T, method, url, token string, hdr map[string]string, in, out any) (int, string) {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, url, b, err)
		}
	}
	return resp.StatusCode, string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestLocalTokenAuth(t *testing.T) {
	fakeNodes(t)
	s := start(t, testConfig(t))
	u := s.LocalURL()
	if len(s.LocalToken()) != 64 {
		t.Fatalf("token %q", s.LocalToken())
	}
	if fi, _ := os.Stat(filepath.Join(s.home, "local-token")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("token mode %v", fi.Mode())
	}
	if code := do(t, "GET", u+"/api/v1/nodes", "", nil, nil); code != 401 {
		t.Fatalf("no token = %d", code)
	}
	if code := do(t, "GET", u+"/api/v1/nodes", "wrong", nil, nil); code != 401 {
		t.Fatalf("wrong token = %d", code)
	}
	if code := do(t, "GET", u+"/api/v1/nodes?token="+s.LocalToken(), "", nil, nil); code != 401 {
		t.Fatalf("query token on plain request = %d", code)
	}
	var nodes []model.NodeSummary
	if code := do(t, "GET", u+"/api/v1/nodes", s.LocalToken(), nil, &nodes); code != 200 || len(nodes) != 1 || !nodes[0].Local || nodes[0].Ref != s.nodeID {
		t.Fatalf("nodes = %d %+v", code, nodes)
	}
	if code := do(t, "GET", u+"/healthz", "", nil, nil); code != 200 {
		t.Fatalf("healthz = %d", code)
	}
	tok, id := s.LocalToken(), s.nodeID
	s.Close()
	cfg := Defaults(s.home)
	cfg.Listen = anyPort
	s2 := start(t, cfg)
	if s2.LocalToken() != tok || s2.nodeID != id {
		t.Fatal("token or node id changed across restarts")
	}
}

func TestStartReportsAddressInUse(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cfg.Listen = ln.Addr().String()
	// The error names the busy address and the flag that picks another one.
	if _, err = Start(context.Background(), cfg); !errors.Is(err, syscall.EADDRINUSE) ||
		!strings.Contains(err.Error(), cfg.Listen) || !strings.Contains(err.Error(), "--listen") {
		t.Fatalf("err = %v", err)
	}
}

func TestExtraHandlersNeedTheLocalToken(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.ExtraHandlers = map[string]http.Handler{
		"GET /api/v1/desktop/cli": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "cli") }),
	}
	s := start(t, cfg)
	if code := do(t, "GET", s.LocalURL()+"/api/v1/desktop/cli", "", nil, nil); code != 401 {
		t.Fatalf("without token = %d", code)
	}
	if code, body := doHdr(t, "GET", s.LocalURL()+"/api/v1/desktop/cli", s.LocalToken(), nil, nil, nil); code != 200 || body != "cli" {
		t.Fatalf("with token = %d %q", code, body)
	}
}

// A PUT with only some fields keeps every other one (null = keep).
func TestSettingsNullKeep(t *testing.T) {
	nodes := fakeNodes(t)
	cfg := testConfig(t)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()

	var st model.Settings
	do(t, "GET", u+"/api/v1/settings", tok, nil, &st)
	if *st.Onboarded || *st.NotchView || !*st.InstallCLI || !*st.RunnerEnabled || *st.RelayHost || st.Links == nil {
		t.Fatalf("fresh settings = %+v", st)
	}
	on, off := true, false
	if code := do(t, "PUT", u+"/api/v1/settings", tok, model.Settings{Onboarded: &on, NotchView: &on, InstallCLI: &off, DefaultRuntime: "runc"}, nil); code != 200 {
		t.Fatalf("put = %d", code)
	}
	st = model.Settings{}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"node_name": "other", "onboarded": nil}, &st); code != 200 {
		t.Fatalf("partial put = %d", code)
	}
	if !*st.Onboarded || !*st.NotchView || *st.InstallCLI || st.NodeName != "other" || !*st.RunnerEnabled || st.DefaultRuntime != "runc" {
		t.Fatalf("after partial put = %+v", st)
	}
	if nodes.count() != 3 {
		t.Fatalf("runner restarts = %d, want 3 (start, runtime, name)", nodes.count())
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"default_runtime": "kata"}, nil); code != 400 {
		t.Fatalf("bad runtime = %d", code)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, model.Settings{RunnerEnabled: &off}, &st); code != 200 || *st.RunnerEnabled {
		t.Fatalf("runner off = %d %+v", code, st)
	}
	if !nodes.last().isClosed() {
		t.Fatal("runner still running")
	}
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil || !fc.Onboarded || !*fc.NotchView || *fc.InstallCLI || fc.NodeName != "other" || !fc.NoRunner || fc.Runtime != "runc" {
		t.Fatalf("config.json = %+v %v", fc, err)
	}
	s.Close()
	cfg2, err := configFromHome(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.Listen = anyPort
	s2 := start(t, cfg2)
	st = s2.Settings()
	if !*st.Onboarded || !*st.NotchView || *st.InstallCLI || *st.RunnerEnabled || st.NodeName != "other" {
		t.Fatalf("after restart = %+v", st)
	}
}

type flagCloser struct{ closed atomic.Bool }

func (c *flagCloser) Close() error { c.closed.Store(true); return nil }

// A terminal goes on when the runner starts again for a new node name, and closes when the process stops.
func TestTerminalsOutliveARunnerRestart(t *testing.T) {
	nodes := fakeNodes(t)
	s := start(t, testConfig(t))
	term := &flagCloser{}
	if _, ok := nodes.last().open.Add("0123456789ab", term); !ok {
		t.Fatal("no terminal")
	}
	if code := do(t, "PUT", s.LocalURL()+"/api/v1/settings", s.LocalToken(), map[string]any{"node_name": "other"}, nil); code != 200 {
		t.Fatalf("put = %d", code)
	}
	if nodes.count() != 2 || term.closed.Load() {
		t.Fatalf("%d runners, terminal closed: %v", nodes.count(), term.closed.Load())
	}
	if s.Close(); !term.closed.Load() {
		t.Fatal("the terminal is open after the stop")
	}
}

// notch_max_items (1-10, default 5) and notch_previews (default on) keep
// their value on a PUT without them and survive a restart.
func TestNotchListSettings(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	changed := make(chan struct{}, 10)
	cfg.SettingsChanged = func() { changed <- struct{}{} }
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()
	var st model.Settings
	do(t, "GET", u+"/api/v1/settings", tok, nil, &st)
	if *st.NotchMaxItems != model.NotchMaxItemsDefault || !*st.NotchPreviews {
		t.Fatalf("defaults: max %d previews %v", *st.NotchMaxItems, *st.NotchPreviews)
	}
	for _, bad := range []int{0, 11, -1} {
		if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"notch_max_items": bad}, nil); code != 400 {
			t.Fatalf("notch_max_items %d = %d, want 400", bad, code)
		}
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"notch_max_items": 3, "notch_previews": false}, &st); code != 200 {
		t.Fatalf("put = %d", code)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"notch_view": true, "notch_max_items": nil}, &st); code != 200 {
		t.Fatalf("null-keep put = %d", code)
	}
	if *st.NotchMaxItems != 3 || *st.NotchPreviews || !*st.NotchView {
		t.Fatalf("after null-keep put: max %d previews %v notch %v", *st.NotchMaxItems, *st.NotchPreviews, *st.NotchView)
	}
	if len(changed) != 2 {
		t.Fatalf("SettingsChanged ran %d times, want 2 (once per successful PUT)", len(changed))
	}
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil || fc.NotchMaxItems == nil || *fc.NotchMaxItems != 3 || fc.NotchPreviews == nil || *fc.NotchPreviews {
		t.Fatalf("config.json = %+v %v", fc, err)
	}
	s.Close()
	cfg2, err := configFromHome(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.Listen = anyPort
	if st = start(t, cfg2).Settings(); *st.NotchMaxItems != 3 || *st.NotchPreviews {
		t.Fatalf("after restart: max %d previews %v", *st.NotchMaxItems, *st.NotchPreviews)
	}
}

// start_at_login is off by default, keeps its value on a PUT without it and survives a restart.
func TestStartAtLoginSetting(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	s := start(t, cfg)
	u, tok := s.LocalURL(), s.LocalToken()
	var st model.Settings
	do(t, "GET", u+"/api/v1/settings", tok, nil, &st)
	if st.StartAtLogin == nil || *st.StartAtLogin {
		t.Fatalf("default: %v", st.StartAtLogin)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"start_at_login": true}, &st); code != 200 || !*st.StartAtLogin {
		t.Fatalf("put on = %d %v", code, *st.StartAtLogin)
	}
	if code := do(t, "PUT", u+"/api/v1/settings", tok, map[string]any{"notch_view": true}, &st); code != 200 || !*st.StartAtLogin {
		t.Fatalf("a PUT without the key changed it: %d %v", code, *st.StartAtLogin)
	}
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil || !fc.StartAtLoginOn() {
		t.Fatalf("config.json = %+v %v", fc, err)
	}
	s.Close()
	cfg2, err := configFromHome(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	cfg2.Listen = anyPort
	s2 := start(t, cfg2)
	if st = s2.Settings(); !*st.StartAtLogin {
		t.Fatal("after restart: start_at_login is off")
	}
	if code := do(t, "PUT", s2.LocalURL()+"/api/v1/settings", s2.LocalToken(), map[string]any{"start_at_login": false}, &st); code != 200 || *st.StartAtLogin {
		t.Fatalf("put off = %d %v", code, *st.StartAtLogin)
	}
}

// configFromHome is ConfigFromEnv for a given home.
func configFromHome(home string) (Config, error) {
	os.Setenv("KNOLL_HOME", home)
	defer os.Unsetenv("KNOLL_HOME")
	return ConfigFromEnv()
}

func TestConfigPrecedence(t *testing.T) {
	home := tempHome(t)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"listen":"127.0.0.1:17001","relay_host":true,"runtime":"runc","signup":"invite","desktop_window":{"w":3}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KNOLL_HOME", home)
	t.Setenv("KNOLL_RUNTIME", "runsc")
	t.Setenv("KNOLL_SIGNUP", "")
	t.Setenv("KNOLL_NO_RUNNER", "true")
	t.Setenv("KNOLL_PLANS", "on")
	t.Setenv("KNOLL_SEAT_NODES", "20")
	t.Setenv("KNOLL_SMTP_URL", "smtp://u:p@mail.example:25")
	t.Setenv("KNOLL_PUBLIC_URL", "https://relay.example")
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Relay
	if cfg.Listen != "127.0.0.1:17001" || !cfg.RelayHost || cfg.Runtime != "runsc" || !cfg.NoRunner || r.Signup != "invite" ||
		!r.Plans || r.SeatNodes != 20 || r.FreeDens != DefaultFreeDens || r.SMTPURL == "" || cfg.RelayListen != "" || !r.VerifyEmail() {
		t.Fatalf("cfg = %+v", cfg)
	}
	t.Setenv("KNOLL_NO_RUNNER", "maybe")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("bad boolean accepted")
	}
	t.Setenv("KNOLL_NO_RUNNER", "")
	t.Setenv("KNOLL_SIGNUP", "sometimes")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("bad signup accepted")
	}

	if err := UpdateFileConfig(home, func(f *FileConfig) error { f.Runtime = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(home, "config.json"))
	var raw map[string]any
	json.Unmarshal(b, &raw)
	if raw["desktop_window"] == nil || raw["runtime"] != nil || raw["relay_host"] != true {
		t.Fatalf("config.json = %s", b)
	}
}

// B2, B3, F1: the relay settings that keep a relay safe by default.
func TestRelaySecurityConfig(t *testing.T) {
	home := tempHome(t)
	t.Setenv("KNOLL_HOME", home)
	t.Setenv("KNOLL_SMTP_URL", "smtp://u:p@mail.example:25")
	if _, err := ConfigFromEnv(); err == nil || !strings.Contains(err.Error(), "public URL") {
		t.Fatalf("SMTP without a public URL: %v", err)
	}
	t.Setenv("KNOLL_PUBLIC_URL", "https://relay.example")
	t.Setenv("KNOLL_REQUIRE_EMAIL_VERIFICATION", "off")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.Relay.VerifyEmail() {
		t.Fatalf("verification off: %v, %+v", err, cfg.Relay)
	}
	t.Setenv("KNOLL_REQUIRE_EMAIL_VERIFICATION", "")
	t.Setenv("KNOLL_SMTP_URL", "")
	if cfg, err = ConfigFromEnv(); err != nil || cfg.Relay.VerifyEmail() {
		t.Fatalf("no SMTP: %v, verify %v", err, cfg.Relay.VerifyEmail())
	}
	t.Setenv("KNOLL_TRUSTED_PROXY", "127.0.0.1, 10.0.0.0/8")
	if cfg, err = ConfigFromEnv(); err != nil || cfg.Relay.TrustedProxy == "" {
		t.Fatalf("trusted proxy: %v", err)
	}
	t.Setenv("KNOLL_TRUSTED_PROXY", "proxy.example")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("a trusted proxy that is no IP is accepted")
	}
}
