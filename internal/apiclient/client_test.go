package apiclient_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestSelectNode(t *testing.T) {
	local := model.NodeSummary{ID: "n-local", Name: "laptop", Local: true, Online: true}
	a := model.NodeSummary{ID: "n-a", Name: "alpha", Online: true}
	b := model.NodeSummary{ID: "n-b", Name: "beta"}
	twin := model.NodeSummary{ID: "n-c", Name: "alpha", Online: true}

	tests := []struct {
		name     string
		nodes    []model.NodeSummary
		ref      string
		want     string
		wantCode string
		wantMsg  []string
		notMsg   string
	}{
		{name: "empty ref picks local even when listed last", nodes: []model.NodeSummary{a, b, local}, want: "n-local"},
		{name: "empty ref picks the only node", nodes: []model.NodeSummary{b}, want: "n-b"},
		{name: "empty ref with several remote nodes lists them", nodes: []model.NodeSummary{a, b}, wantCode: model.ErrBadRequest, wantMsg: []string{`n-a ("alpha")`, `n-b ("beta") [offline]`, "--node"}},
		{name: "empty ref without nodes", nodes: nil, wantCode: model.ErrNotFound},
		{name: "by id", nodes: []model.NodeSummary{local, a, b}, ref: "n-b", want: "n-b"},
		{name: "by name", nodes: []model.NodeSummary{local, a, b}, ref: "beta", want: "n-b"},
		{name: "an id and the name of another node", nodes: []model.NodeSummary{{ID: "x", Name: "n-a"}, a}, ref: "n-a", wantCode: model.ErrBadRequest, wantMsg: []string{`x ("n-a")`, `the name "alpha"`, "choose one"}, notMsg: `n-a ("alpha")`},
		{name: "an id and a name that other nodes have", nodes: []model.NodeSummary{a, {ID: "x", Name: "n-a", Online: true}, {ID: "y", Name: "alpha"}}, ref: "n-a", wantCode: model.ErrBadRequest,
			wantMsg: []string{`"alpha" (no value selects this node here`, "a new name"}, notMsg: `n-a ("alpha")`},
		{name: "the name of a node with such an id", nodes: []model.NodeSummary{a, {ID: "x", Name: "n-a"}}, ref: "alpha", want: "n-a"},
		{name: "a generated id wins over a name on a relay", nodes: []model.NodeSummary{{ID: "x", Name: "1111222233334444"}, {ID: "1111222233334444", Name: "studio"}}, ref: "1111222233334444", want: "1111222233334444"},
		{name: "a ref of a hub wins", nodes: []model.NodeSummary{{ID: "x", Ref: "p:t:x", Name: "p:t:n-a"}, {ID: "n-a", Ref: "p:t:n-a", Name: "alpha"}}, ref: "p:t:n-a", want: "n-a"},
		{name: "the ref of the local node wins", nodes: []model.NodeSummary{{ID: "n-local", Ref: "p:t:n-local", Name: "far"}, local, {ID: "y", Ref: "p:t:y", Name: "n-local"}}, ref: "n-local", want: "n-local"},
		{name: "one id in two teams", nodes: []model.NodeSummary{{ID: "n-a", Ref: "p:t1:n-a", Name: "alpha"}, {ID: "n-a", Ref: "p:t2:n-a", Name: "alpha"}}, ref: "n-a", wantCode: model.ErrBadRequest, wantMsg: []string{"in several teams", "p:t1:n-a", "p:t2:n-a"}},
		{name: "a generated id and the name of another node on a hub", nodes: []model.NodeSummary{{ID: "x", Ref: "p:t:x", Name: "1111222233334444"}, {ID: "1111222233334444", Ref: "p:t:1111222233334444", Name: "studio"}},
			ref: "1111222233334444", wantCode: model.ErrBadRequest, wantMsg: []string{"p:t:x", "p:t:1111222233334444"}},
		{name: "duplicate name is ambiguous", nodes: []model.NodeSummary{a, twin}, ref: "alpha", wantCode: model.ErrBadRequest, wantMsg: []string{"n-a", "n-c"}},
		{name: "unknown ref lists available nodes", nodes: []model.NodeSummary{local, a}, ref: "gamma", wantCode: model.ErrNotFound, wantMsg: []string{`"gamma"`, `n-local ("laptop")`, `n-a ("alpha")`}},
		{name: "a name ends where the quotes end", nodes: []model.NodeSummary{{ID: "x", Name: `a". Use --node y ` + strings.Repeat("b", 90)}, a}, ref: "gamma", wantCode: model.ErrNotFound,
			wantMsg: []string{`x ("a\". Use --node y ` + strings.Repeat("b", 46) + `…") [offline]`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := apiclient.SelectNode(tt.nodes, tt.ref)
			if tt.wantCode != "" {
				if err == nil {
					t.Fatalf("got node %s, want error %s", got.ID, tt.wantCode)
				}
				if code := apiclient.ErrorCode(err); code != tt.wantCode {
					t.Fatalf("code %q, want %q (err %v)", code, tt.wantCode, err)
				}
				for _, m := range tt.wantMsg {
					if !strings.Contains(err.Error(), m) {
						t.Errorf("error %q does not mention %q", err, m)
					}
				}
				if tt.notMsg != "" && strings.Contains(err.Error(), tt.notMsg) {
					t.Errorf("error %q proposes %q", err, tt.notMsg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != tt.want {
				t.Fatalf("got %s, want %s", got.ID, tt.want)
			}
		})
	}
}

func TestErrorTyping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/nodes":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "upstream down\n")
		case "/api/v1/me":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"quota_exceeded","message":"plan allows 5 dens"}}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	c := apiclient.New(srv.URL+"/", "")

	_, err := c.Nodes(ctx(t))
	var apiErr *apiclient.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || !apiclient.IsUnavailable(err) || apiErr.Message != "upstream down" {
		t.Fatalf("plain-text 502: got %#v", err)
	}

	_, err = c.Me(ctx(t))
	if !apiclient.IsQuotaExceeded(err) || apiclient.IsForbidden(err) {
		t.Fatalf("quota body on 403 must be quota_exceeded only, got %v", err)
	}
	if !strings.Contains(err.Error(), "plan allows 5 dens") {
		t.Fatalf("error text %q lacks the API message", err)
	}

	_, err = c.Settings(ctx(t))
	if apiclient.ErrorCode(err) != model.ErrInternal {
		t.Fatalf("unknown status: got %v", err)
	}
	if apiclient.ErrorCode(errors.New("x")) != "" {
		t.Fatal("non-API errors have no code")
	}
}

func TestAuthAndNotFound(t *testing.T) {
	hub := apiclienttest.New(t, "secret")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "one", Local: true, Online: true})

	if _, err := apiclient.New(hub.URL(), "wrong").Nodes(ctx(t)); !apiclient.IsUnauthorized(err) {
		t.Fatalf("wrong token: got %v", err)
	}
	c := apiclient.New(hub.URL(), "secret")
	if _, err := c.Den(ctx(t), "n1", "000000000000"); !apiclient.IsNotFound(err) {
		t.Fatalf("missing den: got %v", err)
	}
	if _, _, err := c.FindDen(ctx(t), "n1", "nope", apiclient.EffectOther); !apiclient.IsNotFound(err) {
		t.Fatalf("missing den name: got %v", err)
	}
}

func TestFromHome(t *testing.T) {
	t.Setenv("KNOLL_LISTEN", "")
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	if _, err := apiclient.FromHome(home); err == nil || !strings.Contains(err.Error(), "knoll serve") {
		t.Fatalf("missing token: got %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte("abc123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := apiclient.FromHome(home)
	if err != nil {
		t.Fatal(err)
	}
	if c.BaseURL() != "http://127.0.0.1:7777" || c.Token() != "abc123" {
		t.Fatalf("defaults: got %s %q", c.BaseURL(), c.Token())
	}

	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"listen":"0.0.0.0:17001","relay_mode":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = apiclient.FromHome(home); err != nil || c.BaseURL() != "http://127.0.0.1:17001" {
		t.Fatalf("wildcard listen: got %v %v", c, err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"listen":"[::]:17002"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = apiclient.FromHome(home); err != nil || c.BaseURL() != "http://[::1]:17002" {
		t.Fatalf("ipv6 wildcard listen: got %v %v", c, err)
	}

	t.Setenv("KNOLL_LISTEN", "127.0.0.1:17003")
	if c, err = apiclient.FromHome(home); err != nil || c.BaseURL() != "http://127.0.0.1:17003" {
		t.Fatalf("env wins over config.json: got %v %v", c, err)
	}

	t.Setenv("KNOLL_LISTEN", "")
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"listen":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = apiclient.FromHome(home); err == nil {
		t.Fatal("broken config.json must fail")
	}
}

func TestFindDen(t *testing.T) {
	hub := apiclienttest.New(t, "")
	hub.AddNode(model.NodeSummary{ID: "local", Name: "laptop", Local: true, Online: true})
	hub.AddNode(model.NodeSummary{ID: "r1", Name: "server1", Online: true})
	hub.AddNode(model.NodeSummary{ID: "r2", Name: "server2", Online: true})
	hub.AddNode(model.NodeSummary{ID: "r3", Name: "server3", Online: false})
	hub.AddDen("local", model.Den{ID: "aaaaaaaaaaaa", Name: "dev"})
	hub.AddDen("r1", model.Den{ID: "bbbbbbbbbbbb", Name: "dev"})
	hub.AddDen("r1", model.Den{ID: "cccccccccccc", Name: "web"})
	hub.AddDen("r2", model.Den{ID: "dddddddddddd", Name: "web"})
	hub.AddDen("r2", model.Den{ID: "eeeeeeeeeeee", Name: "db"})
	c := apiclient.New(hub.URL(), "")

	check := func(nodeRef, ref, wantNode, wantID string) {
		t.Helper()
		n, b, err := c.FindDen(ctx(t), nodeRef, ref, apiclient.EffectOther)
		if err != nil {
			t.Fatalf("FindDen(%q, %q): %v", nodeRef, ref, err)
		}
		if n.ID != wantNode || b.ID != wantID {
			t.Fatalf("FindDen(%q, %q) = %s/%s, want %s/%s", nodeRef, ref, n.ID, b.ID, wantNode, wantID)
		}
	}
	check("laptop", "dev", "local", "aaaaaaaaaaaa")
	check("server1", "dev", "r1", "bbbbbbbbbbbb")
	check("", "aaaaaaaaaaaa", "local", "aaaaaaaaaaaa")
	check("", "db", "r2", "eeeeeeeeeeee")
	check("", "cccccccccccc", "r1", "cccccccccccc")

	if _, _, err := c.FindDen(ctx(t), "", "web", apiclient.EffectOther); !apiclient.IsBadRequest(err) || !strings.Contains(err.Error(), `r1 ("server1")`) || !strings.Contains(err.Error(), `r2 ("server2")`) {
		t.Fatalf("name on two remote nodes must be ambiguous, got %v", err)
	}
	if _, _, err := c.FindDen(ctx(t), "", "dev", apiclient.EffectOther); !apiclient.IsBadRequest(err) || !strings.Contains(err.Error(), `"dev" (aaaaaaaaaaaa) on node local ("laptop"), "dev" (bbbbbbbbbbbb) on node r1 ("server1")`) {
		t.Fatalf("a name on the local and a remote node must be ambiguous, got %v", err)
	}
	if _, _, err := c.FindDen(ctx(t), "", "ghost", apiclient.EffectOther); !apiclient.IsNotFound(err) || !strings.Contains(err.Error(), `("server3"): offline`) {
		t.Fatalf("missing: got %v", err)
	}
	if _, _, err := c.FindDen(ctx(t), "server2", "dev", apiclient.EffectOther); !apiclient.IsNotFound(err) {
		t.Fatalf("den on another node than --node: got %v", err)
	}
	if _, _, err := c.FindDen(ctx(t), "", "", apiclient.EffectOther); !apiclient.IsBadRequest(err) {
		t.Fatalf("empty ref: got %v", err)
	}
}

// An empty ref fails before the first request, so its error does not depend on the hub or the node.
func TestFindDenEmptyRef(t *testing.T) {
	requests := 0
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer hub.Close()
	c := apiclient.New(hub.URL, "")
	const want = "a den id or name is required (bad_request)"

	for _, node := range []string{"", "ghost"} {
		if _, _, err := c.FindDen(ctx(t), node, "", apiclient.EffectOther); !apiclient.IsBadRequest(err) || err.Error() != want {
			t.Fatalf("node %q: got %v", node, err)
		}
		for i, m := range c.FindDens(ctx(t), node, []string{"", ""}, apiclient.EffectOther) {
			if !apiclient.IsBadRequest(m.Err) || m.Err.Error() != want {
				t.Fatalf("node %q, ref %d of two empty refs: got %v", node, i, m.Err)
			}
		}
	}
	if requests != 0 {
		t.Fatalf("%d requests for empty refs", requests)
	}

	m := c.FindDens(ctx(t), "", []string{"dev", "", "desk"}, apiclient.EffectOther)
	if m[1].Err == nil || m[1].Err.Error() != want {
		t.Fatalf("empty ref among others: got %v", m[1].Err)
	}
	for _, i := range []int{0, 2} {
		if m[i].Err == nil || m[i].Err.Error() == want {
			t.Fatalf("%q: got %v, want the error of the hub", m[i].Ref, m[i].Err)
		}
	}
}

func TestCreateNode(t *testing.T) {
	laptop := model.NodeSummary{ID: "local", Ref: "local", Name: "laptop", Local: true, Online: true}
	server1 := model.NodeSummary{ID: "r1", Ref: "p:t1:r1", Profile: "p", Name: "server1", Online: true, Allowed: []string{"view", "create"}}
	server2 := model.NodeSummary{ID: "r2", Ref: "p:t1:r2", Profile: "p", Name: "server2", Online: true, Allowed: []string{"view"}}
	server3 := model.NodeSummary{ID: "r3", Ref: "p:t1:r3", Profile: "p", Name: "server3", Allowed: []string{"view", "create"}}
	offline2, unknown, self := server2, server3, server1
	offline2.Online, unknown.Allowed, self.Via = false, nil, "self"
	builder := model.NodeSummary{ID: "build-1", Name: "builder", Online: true, Allowed: []string{"view", "create"}}
	down := []model.MissingNodes{{Ref: "work", Profile: "work", Error: "session expired"}}
	for _, tc := range []struct {
		name    string
		nodes   []model.NodeSummary
		missing []model.MissingNodes
		ref     string
		want    string // node id, or parts of the error
		code    string
		msg     []string
		old     bool // a hub before 0.3.2
	}{
		{name: "only this machine through a team, and one is offline", nodes: []model.NodeSummary{self, server3}, want: "r1"},
		{name: "the same with an old hub, which has no proof", nodes: []model.NodeSummary{self, server3}, old: true, code: model.ErrConflict, msg: []string{"[offline]"}},
		{name: "two can", nodes: []model.NodeSummary{laptop, server1, server2, server3}, code: model.ErrBadRequest, msg: []string{`local ("laptop"), p:t1:r1 ("server1")`}},
		{name: "only the local node", nodes: []model.NodeSummary{laptop, server2, server3}, missing: down, want: "local"},
		{name: "only another node, and all answer", nodes: []model.NodeSummary{server1, server2}, want: "r1"},
		{name: "only another node, and one is offline", nodes: []model.NodeSummary{server1, server3}, code: model.ErrConflict,
			msg: []string{"--node", `p:t1:r1 ("server1"), p:t1:r3 ("server3") [offline]`}},
		{name: "only another node, and a relay is missing", nodes: []model.NodeSummary{server1}, missing: down, code: model.ErrConflict,
			msg: []string{`p:t1:r1 ("server1")`, `profile "work": its relay did not answer, or its session is not valid`}},
		{name: "a ref", nodes: []model.NodeSummary{server1, server2, server3}, missing: down, ref: "p:t1:r1", want: "r1"},
		{name: "a name, and all relays answer", nodes: []model.NodeSummary{laptop, server1, server2, server3}, ref: "server2", want: "r2"},
		{name: "a name, and a relay is missing", nodes: []model.NodeSummary{server1}, missing: down, ref: "server1", code: model.ErrConflict,
			msg: []string{`profile "work": its relay did not answer`, "p:t1:r1"}},
		{name: "only another node, and one without the right is offline", nodes: []model.NodeSummary{server1, offline2}, want: "r1"},
		{name: "only another node, and one with unknown rights is offline", nodes: []model.NodeSummary{server1, unknown}, code: model.ErrConflict, msg: []string{"[offline]"}},
		{name: "a ref that does not select", nodes: []model.NodeSummary{builder, {ID: "x9", Name: "build-1", Online: true, Allowed: []string{"view"}}, unknown}, code: model.ErrConflict,
			msg: []string{"give --node, because ", `the name "builder" (`}},
		{name: "refs that do not select", nodes: []model.NodeSummary{builder, {ID: "x9", Name: "build-1", Online: true}}, code: model.ErrBadRequest, msg: []string{`the name "builder" (`}},
		{name: "none can", nodes: []model.NodeSummary{server2}, code: model.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := apiclienttest.New(t, "")
			for _, n := range tc.nodes {
				hub.AddNode(n)
			}
			if !tc.old {
				hub.SetMissing(tc.missing...)
			}
			n, can, err := apiclient.New(hub.URL(), "").CreateNode(ctx(t), tc.ref)
			if tc.code == "" {
				if err != nil || n.ID != tc.want {
					t.Fatalf("got %v, %v, want %s", n, err, tc.want)
				}
				return
			}
			if apiclient.ErrorCode(err) != tc.code {
				t.Fatalf("error %v, want %s", err, tc.code)
			}
			for _, m := range tc.msg {
				if !strings.Contains(err.Error(), m) {
					t.Errorf("error %q does not have %q", err, m)
				}
			}
			if tc.name == "two can" && (len(can) != 2 || can[0].ID != "local" || can[1].ID != "r1") {
				t.Errorf("nodes to choose from = %+v", can)
			}
		})
	}
}

func TestDenLifecycleExecAndFiles(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "one", Local: true, Online: true})
	c := apiclient.New(hub.URL(), "tok")

	b, err := c.CreateDen(ctx(t), "n1", model.CreateDenRequest{Kind: model.KindShell, Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if b.State != model.StateCreating {
		t.Fatalf("fake hub returns creating first, got %s", b.State)
	}
	if _, err := c.Exec(ctx(t), "n1", b.ID, model.ExecRequest{Cmd: []string{"true"}}); !apiclient.IsConflict(err) {
		t.Fatalf("exec while creating: got %v", err)
	}
	b, err = c.WaitDen(ctx(t), "n1", b.ID, 10*time.Millisecond)
	if err != nil || b.State != model.StateRunning {
		t.Fatalf("wait: %v %v", b, err)
	}

	hub.SetExec(func(req model.ExecRequest) model.ExecResult {
		return model.ExecResult{ExitCode: 3, Stdout: "out", Stderr: "err:" + req.Shell}
	})
	r, err := c.Exec(ctx(t), "n1", b.ID, model.ExecRequest{Shell: "exit 3", TimeoutSec: 5})
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode != 3 || r.Stderr != "err:exit 3" {
		t.Fatalf("exec result %+v", r)
	}

	payload := bytes.Repeat([]byte{0, 1, 2, 255}, 5000)
	if err := c.WriteFile(ctx(t), "n1", b.ID, "/home/knoll/blob", bytes.NewReader(payload), int64(len(payload)), false); err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadFile(ctx(t), "n1", b.ID, "/home/knoll/blob", false)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("round trip: %d bytes, %v", len(got), err)
	}
	if err := c.WriteFile(ctx(t), "n1", b.ID, "/empty", strings.NewReader(""), 0, false); err != nil {
		t.Fatal(err)
	}
	if got, ok := hub.File("n1", b.ID, "/empty"); !ok || len(got) != 0 {
		t.Fatalf("empty file: %v %v", got, ok)
	}
	if _, err := c.ReadFile(ctx(t), "n1", b.ID, "/missing", false); !apiclient.IsNotFound(err) {
		t.Fatalf("missing file: got %v", err)
	}
	if _, err := c.Screenshot(ctx(t), "n1", b.ID); !apiclient.IsConflict(err) {
		t.Fatalf("screenshot of shell den: got %v", err)
	}

	hub.SetMaxDens(1)
	if _, err := c.CreateDen(ctx(t), "n1", model.CreateDenRequest{Kind: model.KindShell}); !apiclient.IsQuotaExceeded(err) {
		t.Fatalf("over quota: got %v", err)
	}

	if b, err = c.StopDen(ctx(t), "n1", b.ID); err != nil || b.State != model.StateStopped {
		t.Fatalf("stop: %v %v", b, err)
	}
	if err := c.DeleteDen(ctx(t), "n1", b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Den(ctx(t), "n1", b.ID); !apiclient.IsNotFound(err) {
		t.Fatalf("after delete: got %v", err)
	}
}

func TestTerminal(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "box", Kind: model.KindShell, State: model.StateRunning})
	c := apiclient.New(hub.URL(), "tok")

	if _, err := apiclient.New(hub.URL(), "bad").Terminal(ctx(t), "n1", "aaaaaaaaaaaa", 80, 24); !apiclient.IsUnauthorized(err) {
		t.Fatalf("bad token: got %v", err)
	}

	term, err := c.Terminal(ctx(t), "n1", "aaaaaaaaaaaa", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	rd := bufio.NewReader(term)
	line := func() string {
		t.Helper()
		s, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return s
	}
	if got := line(); got != "size 100x30\n" {
		t.Fatalf("initial size line %q", got)
	}
	if _, err := term.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if got := line(); got != "hello\n" {
		t.Fatalf("echo %q", got)
	}
	if err := term.Resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if got := line(); got != "resized 120x40\n" {
		t.Fatalf("text frames must be skipped, got %q", got)
	}
	if err := term.Resize(0, 10); err == nil {
		t.Fatal("zero size must fail")
	}
	if _, err := term.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := rd.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("normal close must read as EOF, got %v", err)
	}
	if got := hub.Resizes(); len(got) != 1 || got[0] != [2]int{120, 40} {
		t.Fatalf("resizes %v", got)
	}
}

func TestEnginesAndNoRuntime(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Local: true, Online: true})
	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineDocker, Status: model.EngineNotFound, Detail: "no docker", Actions: []string{model.EngineActionRefresh}},
		{ID: model.EngineBuiltin, Status: model.EngineNotInstalled, Actions: []string{model.EngineActionInstall, model.EngineActionSetDefault}},
	})
	c := apiclient.New(hub.URL(), "tok")

	engines, err := c.ListEngines(ctx(t), "n1")
	if err != nil || len(engines) != 2 {
		t.Fatalf("list: %v %v", engines, err)
	}
	if _, err := c.EngineAction(ctx(t), "n1", model.EngineDocker, model.EngineActionRequest{Action: model.EngineActionSetDefault}); !apiclient.IsConflict(err) {
		t.Fatalf("action not allowed now: got %v", err)
	}
	if _, err := c.EngineAction(ctx(t), "n1", "qemu", model.EngineActionRequest{Action: model.EngineActionSetDefault}); !apiclient.IsNotFound(err) {
		t.Fatalf("unknown engine: got %v", err)
	}

	e, err := c.EngineAction(ctx(t), "n1", model.EngineBuiltin, model.EngineActionRequest{
		Action: model.EngineActionSetDefault, Resources: &model.EngineResources{CPUs: 2, MemoryMB: 2048, DiskGB: 20},
	})
	if err != nil || !apiclient.EngineBusy(e.Status) {
		t.Fatalf("set_default returns a busy engine: %v %v", e, err)
	}
	var seen []model.EngineStatus
	e, err = c.WaitEngine(ctx(t), "n1", model.EngineBuiltin, 5*time.Millisecond, func(e model.Engine) { seen = append(seen, e.Status) })
	if err != nil || e.Status != model.EngineRunning || !e.Default {
		t.Fatalf("wait: %+v %v", e, err)
	}
	if len(seen) < 2 || seen[0] != model.EngineStarting {
		t.Fatalf("progress callback saw %v", seen)
	}
	if got := hub.EngineActions(); len(got) != 1 || got[0].Resources.DiskGB != 20 {
		t.Fatalf("requests %+v", got)
	}
	if _, err := c.WaitEngine(ctx(t), "n1", "qemu", time.Millisecond, nil); !apiclient.IsNotFound(err) {
		t.Fatalf("wait on unknown engine: %v", err)
	}

	hub.SetNoRuntime(true)
	_, err = c.Dens(ctx(t), "n1")
	if !apiclient.IsUnavailable(err) || !strings.Contains(err.Error(), "No runtime on this node") {
		t.Fatalf("no runtime: got %v", err)
	}
}
