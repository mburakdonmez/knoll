package relay

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/mailer"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

func TestMain(m *testing.M) {
	bcryptCost = 4
	os.Exit(m.Run())
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// mailbox is a mailer.Sender that keeps every message.
type mailbox struct {
	mu   sync.Mutex
	mail []mailer.Mail
}

func (m *mailbox) Send(_ context.Context, msg mailer.Mail) error {
	m.mu.Lock()
	m.mail = append(m.mail, msg)
	m.mu.Unlock()
	return nil
}

func (m *mailbox) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.mail)
}

// waitLink waits for the n-th mail and returns the first URL in it.
func (m *mailbox) waitLink(t *testing.T, n int) string {
	t.Helper()
	waitFor(t, fmt.Sprintf("mail %d", n), func() bool { return m.count() >= n })
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range strings.Fields(m.mail[n-1].Text) {
		if strings.HasPrefix(f, "http") {
			return f
		}
	}
	t.Fatalf("no link in %q", m.mail[n-1].Text)
	return ""
}

type testRelay struct {
	t     *testing.T
	rl    *Relay
	srv   *httptest.Server
	clock *clock
}

func newTestRelay(t *testing.T, cfg Config) *testRelay {
	t.Helper()
	if cfg.Home == "" {
		cfg.Home = t.TempDir()
	}
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if cfg.Now == nil {
		cfg.Now = c.now
	}
	if cfg.Logger == nil {
		cfg.Logger = quietLogger()
	}
	if cfg.SecretsStore == "" {
		cfg.SecretsStore = "file:plain" // never a real keychain in tests
	}
	if cfg.Sleep == nil {
		cfg.Sleep = func(_ context.Context, d time.Duration) error { c.add(d); return nil }
	}
	if cfg.ClockSource == nil { // never the network in tests
		cfg.ClockSource = func(context.Context) (string, time.Time, error) {
			return "test", time.Time{}, errors.New("no clock source in tests")
		}
	}
	rl, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, rl.Handler())
	t.Cleanup(func() {
		rl.Close()
		srv.Close()
	})
	return &testRelay{t: t, rl: rl, srv: srv, clock: c}
}

// req is one API call.
type req struct {
	method, path, token string
	team                string // X-Knoll-Team
	hdr                 http.Header
	in                  any
}

func (tr *testRelay) do(rq req, out any) int {
	tr.t.Helper()
	var body io.Reader
	if rq.in != nil {
		b, _ := json.Marshal(rq.in)
		body = bytes.NewReader(b)
	}
	r, _ := http.NewRequest(rq.method, tr.srv.URL+rq.path, body)
	for k, v := range rq.hdr {
		r.Header[k] = v
	}
	if h := rq.hdr.Get("Host"); h != "" {
		r.Host = h
	}
	if rq.token != "" {
		r.Header.Set("Authorization", "Bearer "+rq.token)
	}
	if rq.team != "" {
		r.Header.Set("X-Knoll-Team", rq.team)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		tr.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil {
		if eb, ok := out.(*model.ErrorBody); ok {
			if resp.StatusCode >= 300 {
				json.Unmarshal(b, eb)
			}
		} else if resp.StatusCode < 300 {
			if err := json.Unmarshal(b, out); err != nil {
				tr.t.Fatalf("%s %s: decode %q: %v", rq.method, rq.path, b, err)
			}
		}
	}
	return resp.StatusCode
}

// call does a JSON request and decodes the answer into out (if non-nil).
func (tr *testRelay) call(method, path, token string, in, out any) int {
	tr.t.Helper()
	return tr.do(req{method: method, path: path, token: token, in: in}, out)
}

// want fails the test unless the call answers status (and code, if set).
func (tr *testRelay) want(status int, code string, rq req) {
	tr.t.Helper()
	var eb model.ErrorBody
	got := tr.do(rq, &eb)
	if got != status || code != "" && eb.Error.Code != code {
		tr.t.Fatalf("%s %s = %d %q, want %d %q", rq.method, rq.path, got, eb.Error.Code, status, code)
	}
}

// signup creates an account; the first one on a relay without owner gives the owner setup code.
func (tr *testRelay) signup(email string) model.Session {
	tr.t.Helper()
	var s model.Session
	in := model.Credentials{Email: email, Password: "password123", SetupCode: tr.rl.SetupCode()}
	if code := tr.call("POST", "/api/v1/auth/signup", "", in, &s); code != 200 {
		tr.t.Fatalf("signup %s: %d", email, code)
	}
	return s
}

func (tr *testRelay) me(token string) model.Me {
	tr.t.Helper()
	var me model.Me
	if code := tr.call("GET", "/api/v1/me", token, nil, &me); code != 200 {
		tr.t.Fatalf("me = %d", code)
	}
	return me
}

// firstTeam is the team a new user gets at signup.
func (tr *testRelay) firstTeam(token string) model.Team {
	tr.t.Helper()
	me := tr.me(token)
	if me.Team == nil {
		tr.t.Fatalf("no team: %+v", me)
	}
	return *me.Team
}

// join invites email into team as role and signs the new user up with it.
func (tr *testRelay) join(ownerToken, teamID, email string, role model.Role) model.Session {
	tr.t.Helper()
	var iv model.Invite
	if code := tr.call("POST", "/api/v1/teams/"+teamID+"/invites", ownerToken, model.InviteRequest{Email: email, Role: role}, &iv); code != 201 {
		tr.t.Fatalf("invite %s = %d", email, code)
	}
	tok := strings.TrimPrefix(iv.Link[strings.Index(iv.Link, "token="):], "token=")
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/signup", "", model.Credentials{Email: email, Password: "password123", Invite: tok}, &s); code != 200 {
		tr.t.Fatalf("signup with invite %s = %d", email, code)
	}
	return s
}

func (tr *testRelay) register(token, teamID string, rq model.RegisterNodeRequest) (model.RegisterNodeResponse, int) {
	tr.t.Helper()
	var r model.RegisterNodeResponse
	rq.TeamID = teamID
	code := tr.call("POST", "/api/v1/nodes/register", token, rq, &r)
	return r, code
}

func (tr *testRelay) nodes(token, team string) []model.NodeSummary {
	tr.t.Helper()
	var nodes []model.NodeSummary
	if code := tr.do(req{method: "GET", path: "/api/v1/nodes", token: token, team: team}, &nodes); code != 200 {
		tr.t.Fatalf("nodes = %d", code)
	}
	return nodes
}

func (tr *testRelay) waitOnline(token, team, nodeID string, online bool) {
	tr.t.Helper()
	waitFor(tr.t, fmt.Sprintf("node %s online=%v", nodeID, online), func() bool {
		for _, n := range tr.nodes(token, team) {
			if n.ID == nodeID {
				return n.Online == online && (!online || len(n.Engines) > 0)
			}
		}
		return false
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// fakeNode is a Node API double with dens and an RFB server.
type fakeNode struct {
	id       string
	delay    time.Duration
	features []string // api_features of GET /api/v1/node; nil: not reported

	mu      sync.Mutex
	dens    map[string]model.Den
	next    int
	lastHdr http.Header
	calls   []string // "METHOD path" of den sub-resource calls
	deletes []string // request URIs of the deletes of a den
	reports []activityCall
	rfb     []*rfbSession
	app     string                          // TCP address the port tunnels reach; "": echo
	tunnels []string                        // request URI and user of each tunnel
	clones  map[string][]model.CloneSection // sections received per incoming clone

	keepClones bool // an abort answers 409: the removal still runs
}

func newFakeNode(id string) *fakeNode {
	return &fakeNode{id: id, dens: map[string]model.Den{}}
}

func (f *fakeNode) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.dens)
}

func (f *fakeNode) add(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range n {
		f.next++
		id := fmt.Sprintf("%012x", f.next+0xb00000)
		f.dens[id] = model.Den{ID: id, NodeID: f.id, Name: "pre-" + id, Kind: model.KindDesktop, State: model.StateRunning}
	}
}

func (f *fakeNode) handler() http.Handler {
	mux := http.NewServeMux()
	j := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	note := func(r *http.Request) {
		f.mu.Lock()
		f.lastHdr = r.Header.Clone()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
	}
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, r *http.Request) {
		n := f.count()
		j(w, 200, model.NodeInfo{
			ID: f.id, Name: "fake-" + f.id, OS: "linux", Arch: "amd64",
			Engines: []model.NodeEngine{{ID: "builtin", Name: "x", Default: true, Ready: true, Isolations: []string{"runc"}, Kinds: []model.DenKind{model.KindShell, model.KindDesktop}}}, DefaultEngine: "builtin", Ready: true,
			Dens: model.DenCounts{Running: n, Total: n}, APIFeatures: f.features,
		})
	})
	mux.HandleFunc("GET /api/v1/metrics/current", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		out := model.MetricsCurrent{Node: model.NodeUsage{NodeID: f.id, CPUs: 4}, Dens: []model.DenUsage{}}
		for _, b := range f.dens {
			out.Dens = append(out.Dens, model.DenUsage{DenID: b.ID, Name: b.Name, State: b.State, CPU: 0.5})
		}
		f.mu.Unlock()
		j(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/metrics/node", func(w http.ResponseWriter, r *http.Request) {
		j(w, 200, model.MetricHistory{NodeID: f.id, Points: []model.MetricPoint{}})
	})
	mux.HandleFunc("GET /api/v1/metrics/dens/{id}", func(w http.ResponseWriter, r *http.Request) {
		j(w, 200, model.MetricHistory{DenID: r.PathValue("id"), NodeID: f.id, Points: []model.MetricPoint{}})
	})
	mux.HandleFunc("GET /api/v1/metrics/dens/{id}/processes", func(w http.ResponseWriter, r *http.Request) {
		j(w, 200, model.ProcessList{Processes: []model.ProcessUsage{}})
	})
	mux.HandleFunc("GET /api/v1/engines", func(w http.ResponseWriter, r *http.Request) { j(w, 200, []model.Engine{}) })
	mux.HandleFunc("POST /api/v1/engines/{id}", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, http.StatusAccepted, model.Engine{ID: r.PathValue("id")})
	})
	mux.HandleFunc("GET /api/v1/jobs", func(w http.ResponseWriter, r *http.Request) { j(w, 200, []model.Job{}) })
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, 200, model.Job{ID: r.PathValue("id"), State: model.JobCanceled})
	})
	mux.HandleFunc("POST /api/v1/jobs/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, 200, model.Job{ID: r.PathValue("id"), State: model.JobQueued})
	})
	mux.HandleFunc("POST /api/v1/upgrade", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, http.StatusAccepted, model.UpgradeResponse{Job: &model.Job{ID: "job_up", Kind: model.JobAppUpdate}})
	})
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		out := []model.Den{}
		for _, b := range f.dens {
			out = append(out, b)
		}
		f.mu.Unlock()
		j(w, 200, out)
	})
	mux.HandleFunc("POST /api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		time.Sleep(f.delay)
		var in model.CreateDenRequest
		json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.next++
		b := model.Den{ID: fmt.Sprintf("%012x", f.next), NodeID: f.id, Name: in.Name, Kind: in.Kind, State: model.StateRunning,
			Tags: []string{"forged"}, Allowed: []string{"everything"}, DeleteOnStop: in.DeleteOnStop}
		if b.Name == "" { // as the runner
			b.Name = "den-" + b.ID
		}
		f.dens[b.ID] = b
		f.mu.Unlock()
		j(w, http.StatusCreated, b)
	})
	den := func(w http.ResponseWriter, r *http.Request) (model.Den, bool) {
		note(r)
		f.mu.Lock()
		b, ok := f.dens[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			j(w, 404, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrNotFound, Message: "no such den"}})
		}
		return b, ok
	}
	mux.HandleFunc("GET /api/v1/dens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if b, ok := den(w, r); ok {
			j(w, 200, b)
		}
	})
	mux.HandleFunc("DELETE /api/v1/dens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); ok {
			f.mu.Lock()
			delete(f.dens, r.PathValue("id"))
			f.deletes = append(f.deletes, r.URL.RequestURI())
			f.mu.Unlock()
			w.WriteHeader(204)
		}
	})
	for _, p := range []string{"POST /api/v1/dens/{id}/start", "POST /api/v1/dens/{id}/stop", "POST /api/v1/dens/{id}/restart"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if b, ok := den(w, r); ok {
				if b.DeleteOnStop && strings.HasSuffix(r.URL.Path, "/stop") {
					f.mu.Lock()
					delete(f.dens, b.ID)
					f.mu.Unlock()
					b.Deleted = true
				}
				j(w, 200, b)
			}
		})
	}
	mux.HandleFunc("PATCH /api/v1/dens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if b, ok := den(w, r); ok {
			var in model.UpdateDenRequest
			json.NewDecoder(r.Body).Decode(&in)
			if in.DeleteOnStop != nil {
				b.DeleteOnStop = *in.DeleteOnStop
			}
			f.mu.Lock()
			f.dens[b.ID] = b
			f.mu.Unlock()
			j(w, 200, b)
		}
	})
	mux.HandleFunc("POST /api/v1/dens/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); ok {
			j(w, 200, model.ExecResult{Stdout: "ran"})
		}
	})
	for _, p := range []string{"POST /api/v1/dens/{id}/input", "PUT /api/v1/dens/{id}/files"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := den(w, r); ok {
				w.WriteHeader(204)
			}
		})
	}
	for _, p := range []string{"GET /api/v1/dens/{id}/files", "GET /api/v1/dens/{id}/screenshot", "GET /api/v1/dens/{id}/logs"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := den(w, r); ok {
				io.WriteString(w, "bytes")
			}
		})
	}
	mux.HandleFunc("GET /api/v1/dens/{id}/terminal", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); !ok {
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, append([]byte("echo:"), b...)); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/vnc", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); !ok {
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}})
		if err != nil {
			return
		}
		defer c.CloseNow()
		s := &rfbSession{}
		f.mu.Lock()
		f.rfb = append(f.rfb, s)
		f.mu.Unlock()
		s.serve(websocket.NetConn(r.Context(), c, websocket.MessageBinary))
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/audio/speaker", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); !ok {
			return
		}
		note(r)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if c.Write(r.Context(), websocket.MessageText, []byte(`{"codec":"`+r.URL.Query().Get("codec")+`"}`)) != nil {
			return
		}
		c.Read(r.Context()) // an ack
		c.Close(4012, "the sound server ended")
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/audio/microphone", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := den(w, r); !ok {
			return
		}
		note(r)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if c.Write(r.Context(), websocket.MessageText, []byte(`{"codec":"`+r.URL.Query().Get("codec")+`"}`)) != nil {
			return
		}
		_, sound, _ := c.Read(r.Context())
		c.Write(r.Context(), websocket.MessageBinary, append([]byte{3}, sound...))
		c.Close(4003, "den stopped")
	})
	mux.HandleFunc("/api/v1/echo/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		fmt.Fprintf(w, "%s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
	})
	mux.HandleFunc("POST /api/v1/dens/{id}/activity/events", func(w http.ResponseWriter, r *http.Request) {
		var rep model.ActivityReport
		json.NewDecoder(r.Body).Decode(&rep)
		f.mu.Lock()
		f.reports = append(f.reports, activityCall{den: r.PathValue("id"), header: r.Header.Clone(), report: rep})
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	for _, p := range []string{"GET /api/v1/dens/{id}/activity", "GET /api/v1/dens/{id}/activity/status",
		"PUT /api/v1/dens/{id}/activity/settings", "POST /api/v1/dens/{id}/activity/delete"} {
		mux.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			note(r)
			j(w, 200, model.ActivityStatus{})
		})
	}
	f.portRoutes(mux)
	f.cloneRoutes(mux)
	links := func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, http.StatusOK, model.NodeLinks{Scope: model.LinksNone})
	}
	mux.HandleFunc("/api/v1/links", links)
	mux.HandleFunc("/api/v1/links/{id}", links)
	return mux
}

func (f *fakeNode) header() http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastHdr
}

// activityCall is one POST activity/events that the fake node received.
type activityCall struct {
	den    string
	header http.Header
	report model.ActivityReport
}

func (f *fakeNode) activityReports() []activityCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reports)
}

// rfbSession is a VNC server (RFB 3.8, VNC authentication) that records the
// client messages it receives.
type rfbSession struct {
	mu     sync.Mutex
	shared byte
	types  []byte
}

func (s *rfbSession) got() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.types...)
}

func (s *rfbSession) serve(c net.Conn) {
	defer c.Close()
	io.WriteString(c, "RFB 003.008\n")
	buf := make([]byte, 64)
	if _, err := io.ReadFull(c, buf[:12]); err != nil {
		return
	}
	c.Write([]byte{1, 2}) // one security type: VNC authentication
	if _, err := io.ReadFull(c, buf[:1]); err != nil || buf[0] != 2 {
		return
	}
	c.Write(bytes.Repeat([]byte{7}, 16))
	if _, err := io.ReadFull(c, buf[:16]); err != nil {
		return
	}
	c.Write([]byte{0, 0, 0, 0})
	if _, err := io.ReadFull(c, buf[:1]); err != nil {
		return
	}
	s.mu.Lock()
	s.shared = buf[0]
	s.mu.Unlock()
	init := []byte{0, 64, 0, 48} // 64x48
	init = append(init, make([]byte, 16)...)
	init = append(init, 0, 0, 0, 4)
	init = append(init, "test"...)
	c.Write(init)
	for {
		if _, err := io.ReadFull(c, buf[:1]); err != nil {
			return
		}
		t := buf[0]
		var n int
		switch t {
		case 0:
			n = 19
		case 2:
			if _, err := io.ReadFull(c, buf[:3]); err != nil {
				return
			}
			n = 4 * int(binary.BigEndian.Uint16(buf[1:3]))
		case 3:
			n = 9
		case 4:
			n = 7
		case 5:
			n = 5
		case 6:
			if _, err := io.ReadFull(c, buf[:7]); err != nil {
				return
			}
			n = int(binary.BigEndian.Uint32(buf[3:7]))
		default:
			return
		}
		if _, err := io.CopyN(io.Discard, c, int64(n)); err != nil {
			return
		}
		s.mu.Lock()
		s.types = append(s.types, t)
		s.mu.Unlock()
	}
}

// connectNode runs a real tunnel client from a fake node to the relay.
func connectNode(t *testing.T, relayURL, nodeToken string, h http.Handler) *tunnel.Client {
	t.Helper()
	c, err := tunnel.New(tunnel.Config{RelayURL: relayURL, NodeToken: nodeToken, Handler: h, Logger: quietLogger(),
		MinBackoff: 50 * time.Millisecond, MaxBackoff: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return c
}

// onlineNode registers a fake node in team and connects it.
func (tr *testRelay) onlineNode(token, teamID, nodeID string) *fakeNode {
	tr.t.Helper()
	return tr.onlineNodeWith(token, teamID, nodeID, nil)
}

// onlineNodeWith connects a fake node that reports these api_features.
func (tr *testRelay) onlineNodeWith(token, teamID, nodeID string, features []string) *fakeNode {
	tr.t.Helper()
	reg, code := tr.register(token, teamID, model.RegisterNodeRequest{NodeID: nodeID, Name: nodeID})
	if code != 200 {
		tr.t.Fatalf("register %s = %d", nodeID, code)
	}
	fn := newFakeNode(nodeID)
	fn.features = features
	connectNode(tr.t, tr.srv.URL, reg.NodeToken, fn.handler())
	tr.waitOnline(token, teamID, nodeID, true)
	return fn
}
