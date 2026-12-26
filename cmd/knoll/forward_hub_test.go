package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// hubBackend is a local hub backend whose local node is node n1 of a fake hub.
type hubBackend struct{ node *apiclienttest.Hub }

func (b hubBackend) Settings() model.Settings { return model.Settings{} }
func (b hubBackend) UpdateSettings(context.Context, model.Settings) (model.Settings, error) {
	return model.Settings{}, nil
}
func (b hubBackend) LocalNode() (string, http.Handler)                         { return "n1", b.node.NodeAPI("n1") }
func (b hubBackend) Links() []model.NodeLink                                   { return nil }
func (b hubBackend) HostLink(context.Context, profiles.Entry) (string, string) { return "", "" }
func (b hubBackend) HostTeam(context.Context) *model.HostTeam                  { return nil }
func (b hubBackend) LinkOn(context.Context, profiles.Entry, string) (string, hub.LinkProof) {
	return "", hub.NoProof
}
func (b hubBackend) CreateLink(context.Context, model.LinkRequest) (model.NodeLink, error) {
	return model.NodeLink{}, nil
}
func (b hubBackend) SetLinkURL(context.Context, string, string) (model.NodeLink, error) {
	return model.NodeLink{}, nil
}
func (b hubBackend) LostLinks(context.Context) ([]model.LostLink, error) { return nil, nil }
func (b hubBackend) MoveLinkDens(context.Context, string, model.MoveDensRequest) (int, error) {
	return 0, nil
}
func (b hubBackend) DeleteLink(context.Context, string, []string) error         { return nil }
func (b hubBackend) DeleteProfileLinks(context.Context, string, []string) error { return nil }
func (b hubBackend) Updater() hub.Updater                                       { return nil }
func (b hubBackend) Releases() hub.Releases                                     { return nil }
func (b hubBackend) OpenLocalPort(ctx context.Context, den string, port int) (forward.Conn, error) {
	return apiclient.New(b.node.URL(), b.node.Token).DialPort(ctx, "n1", den, port)
}
func (b hubBackend) OpenLocalUDP(ctx context.Context, den string, port, idleSec int) (forward.DatagramConn, error) {
	return apiclient.New(b.node.URL(), b.node.Token).DialUDP(ctx, "n1", den, port, idleSec)
}

// realHub starts a local hub with the forwards API in front of a fake node.
func realHub(t *testing.T) (*httptest.Server, *hub.Hub) {
	t.Helper()
	node := newHub(t)
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: tempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		h.Close()
	})
	return srv, h
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func hubForwardsList(t *testing.T, url string) []model.Forward {
	t.Helper()
	fs, err := apiclient.New(url, "x").Forwards(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestForwardThroughHub(t *testing.T) {
	srv, _ := realHub(t)
	port := freeTCPPort(t)
	out, errOut := &lineBuffer{}, &lineBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	old := forwardWatch
	forwardWatch = 20 * time.Millisecond
	t.Cleanup(func() { forwardWatch = old })
	done := make(chan error, 1)
	go func() {
		done <- portsRootURL(t, srv.URL, "x", out, errOut, "forward", "dev", "8000:"+strconv.Itoa(port)).ExecuteContext(ctx)
	}()
	addr := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:8000 \(ephemeral, id \w+\)\n`)[1]
	if addr != "127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("address %s", addr)
	}
	fs := hubForwardsList(t, srv.URL)
	if len(fs) != 1 || fs[0].CreatedBy != model.ForwardByCLI || fs[0].OwnerPID != os.Getpid() || fs[0].Mode != model.ForwardEphemeral {
		t.Fatalf("the hub must list the CLI forward: %+v", fs)
	}
	c := dialLocal(t, addr)
	if _, err := c.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != "abc" {
		t.Fatalf("echo %q, %v", got, err)
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Ctrl-C must exit 0: %v", err)
	}
	if fs := hubForwardsList(t, srv.URL); len(fs) != 0 {
		t.Fatalf("Ctrl-C must remove the forward: %+v", fs)
	}
	if strings.Contains(errOut.String(), forwardFallbackNote) {
		t.Fatal("a hub forward must not print the fallback note")
	}
}

func TestForwardStoppedInUIEndsCommand(t *testing.T) {
	srv, _ := realHub(t)
	out := &lineBuffer{}
	old := forwardWatch
	forwardWatch = 20 * time.Millisecond
	t.Cleanup(func() { forwardWatch = old })
	done := make(chan error, 1)
	go func() {
		done <- portsRootURL(t, srv.URL, "x", out, io.Discard, "forward", "dev", "8000:"+strconv.Itoa(freeTCPPort(t))).ExecuteContext(t.Context())
	}()
	id := out.waitMatch(t, `id (\w+)\)\n`)[1]
	if _, err := apiclient.New(srv.URL, "x").UpdateForward(t.Context(), id, model.ForwardPatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	out.waitMatch(t, `the forward `+id+` is gone`)
	if err := waitDone(t, done); err == nil || !strings.Contains(err.Error(), "no forwarded port is left") {
		t.Fatalf("want no forwarded port is left, got %v", err)
	}
}

func TestForwardPersistAndManage(t *testing.T) {
	srv, _ := realHub(t)
	port := freeTCPPort(t)
	var out bytes.Buffer
	if err := portsRootURL(t, srv.URL, "x", &out, io.Discard, "forward", "dev", "5432:"+strconv.Itoa(port), "--persist").Execute(); err != nil {
		t.Fatal(err)
	}
	fs := hubForwardsList(t, srv.URL)
	if len(fs) != 1 || fs[0].Mode != model.ForwardPersistent || fs[0].OwnerPID != 0 || fs[0].State != model.ForwardListening {
		t.Fatalf("persistent forward: %+v\n%s", fs, out.String())
	}
	id := fs[0].ID

	run := func(args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if err := portsRootURL(t, srv.URL, "x", &b, io.Discard, args...).Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return b.String()
	}
	ls := run("forwards")
	for _, want := range []string{"ID", "KIND", "REMOTE", "ADDRESS", "ACCESS", "BYTES IN/OUT", id, "machine", "/tcp", "persistent", "listening", "cli"} {
		if !strings.Contains(ls, want) {
			t.Fatalf("ls has no %q:\n%s", want, ls)
		}
	}
	if ls := run("forwards", "--protocol", "udp"); !strings.Contains(ls, "No forwards") {
		t.Fatalf("ls --protocol udp:\n%s", ls)
	}
	if s := run("forwards", "stop", "m:"+id); !strings.Contains(s, "stopped") {
		t.Fatalf("stop by ref: %s", s)
	}
	run("forwards", "start", id)
	if s := run("forwards", "stop", id[:4]); !strings.Contains(s, "stopped") {
		t.Fatalf("stop: %s", s)
	}
	next := freeTCPPort(t)
	run("forwards", "edit", id, "--local-port", strconv.Itoa(next))
	if s := run("forwards", "start", id); !strings.Contains(s, "127.0.0.1:"+strconv.Itoa(next)) || !strings.Contains(s, "listening") {
		t.Fatalf("start: %s", s)
	}
	run("forwards", "rm", id)
	if fs := hubForwardsList(t, srv.URL); len(fs) != 0 {
		t.Fatalf("rm: %+v", fs)
	}
}

func TestForwardPortInUseSuggests(t *testing.T) {
	srv, _ := realHub(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	err = portsRootURL(t, srv.URL, "x", io.Discard, io.Discard, "forward", "dev", "8000:"+strconv.Itoa(port)).Execute()
	if err == nil || !strings.Contains(err.Error(), "in use by another program") || !strings.Contains(err.Error(), "knoll den forward dev 8000:") {
		t.Fatalf("want a port-in-use error with a command, got %v", err)
	}
	if fs := hubForwardsList(t, srv.URL); len(fs) != 0 {
		t.Fatalf("a failed forward must leave nothing: %+v", fs)
	}
}

func TestForwardsNeedHub(t *testing.T) {
	hub := newHub(t)
	err := portsRoot(t, hub, io.Discard, io.Discard, "forwards").Execute()
	if err == nil || !strings.Contains(err.Error(), "local Knoll hub") {
		t.Fatalf("want a hub error, got %v", err)
	}
	err = portsRoot(t, hub, io.Discard, io.Discard, "forward", "dev", "8000", "--persist").Execute()
	if err == nil || !strings.Contains(err.Error(), "--persist needs the local Knoll hub") {
		t.Fatalf("want a --persist error, got %v", err)
	}
}

// Without a local hub, --url to a relay with entrances lists and removes its
// relay entrances, so the remove command that `den expose` prints works.
func TestForwardsRelayEntrancesWithoutHub(t *testing.T) {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddTeam("acme", "ann@example.com")
	hub.SetRelayFeatures(model.RelayFeatures())
	hub.AddConnectEntrance("acme", model.Entrance{ID: "re_1", Name: "db", Den: "b1", RemotePort: 5432, Protocol: "tcp", URL: "knoll connect acme/db"})
	tok := hub.Session("ann@example.com")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		root := portsRootURL(t, hub.URL(), tok, &out, io.Discard)
		addGlobalFlags(root)
		root.SetArgs(append([]string{"--team", "acme", "den", "--url", hub.URL(), "--token", tok}, args...))
		err := root.Execute()
		return out.String(), err
	}
	if out, err := run("forwards"); err != nil || !strings.Contains(out, "knoll connect acme/db") {
		t.Fatalf("forwards = %q %v", out, err)
	}
	if out, err := run("forwards", "rm", "r:re_1"); err != nil || !strings.Contains(out, "Removed knoll connect acme/db") {
		t.Fatalf("forwards rm = %q %v", out, err)
	}
	if out, err := run("forwards"); err != nil || !strings.Contains(out, "No forwards") {
		t.Fatalf("after rm: forwards = %q %v", out, err)
	}
}

func TestEntranceColumnsEveryKind(t *testing.T) {
	for _, tc := range []struct {
		e            model.Entrance
		addr, access string
	}{
		{model.Entrance{Kind: model.EntranceMachine, Bind: "127.0.0.1", Port: 8080}, "127.0.0.1:8080", "-"},
		{model.Entrance{Kind: model.EntranceDen, ListenDenName: "app", Port: 5432}, "app:5432", "-"},
		{model.Entrance{Kind: model.EntranceRoute, URL: "https://r.example/x/", Access: &model.EntranceAccess{Who: model.AccessTeam}}, "https://r.example/x/", "team"},
		{model.Entrance{Kind: model.EntranceRoute, URL: "https://r.example/y/", Access: &model.EntranceAccess{Who: model.AccessPublic}}, "https://r.example/y/", "PUBLIC"},
		{model.Entrance{Kind: model.EntranceRelayPort, URL: "tcp://relay.example:20001"}, "tcp://relay.example:20001", "PUBLIC"},
		{model.Entrance{Kind: model.EntranceConnect, URL: "knoll connect t/db", Access: &model.EntranceAccess{Who: model.AccessUsers}}, "knoll connect t/db", "users"},
	} {
		if got := entranceAddr(tc.e); got != tc.addr {
			t.Errorf("%s addr = %q, want %q", tc.e.Kind, got, tc.addr)
		}
		if got := entranceAccess(tc.e); got != tc.access {
			t.Errorf("%s access = %q, want %q", tc.e.Kind, got, tc.access)
		}
	}
	if got := entranceConns(model.Entrance{Protocol: model.PortProtocolUDP, Flows: 2}); got != "2 flows" {
		t.Errorf("udp conns = %q", got)
	}
}
