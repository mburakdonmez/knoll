package hub

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// openerBackend is a fakeBackend whose local node opens ports through the
// tunnel of a fake hub.
type openerBackend struct {
	*fakeBackend
	node *apiclienttest.Hub
}

func (o *openerBackend) OpenLocalPort(ctx context.Context, den string, port int) (forward.Conn, error) {
	return apiclient.New(o.node.URL(), o.node.Token).DialPort(ctx, "n1", den, port)
}

func (o *openerBackend) OpenLocalUDP(ctx context.Context, den string, port, idleSec int) (forward.DatagramConn, error) {
	return apiclient.New(o.node.URL(), o.node.Token).DialUDP(ctx, "n1", den, port, idleSec)
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func echoThrough(t *testing.T, port int) {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = c.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "ping" {
		t.Fatalf("echo %q, %v", got, err)
	}
}

// A client tells a restarted hub from a removed forward: each hub has its own
// instance, and a hub that stops does not say that a forward is gone.
func TestHubInstanceAndStop(t *testing.T) {
	seen := map[string]bool{}
	for range 2 {
		h, err := New(Config{Backend: &fakeBackend{}, Home: tempHome(t), Logger: quiet()})
		if err != nil {
			t.Fatal(err)
		}
		e := &env{t: t, hub: testServer(t, h), h: h}
		for range 2 {
			var me model.Me
			if code, body := e.do("GET", "/api/v1/me", nil, &me); code != 200 || me.Instance == "" || me.PID != os.Getpid() {
				t.Fatalf("me: %d %s", code, body)
			}
			seen[me.Instance] = true
		}
		if code, body := e.do("GET", "/api/v1/local/forwards/abc", nil, nil); code != http.StatusNotFound {
			t.Fatalf("a hub that runs: %d %s", code, body)
		}
		h.Close()
		if code, body := e.do("GET", "/api/v1/local/forwards/abc", nil, nil); code != http.StatusServiceUnavailable {
			t.Fatalf("a hub that stops: %d %s", code, body)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("want one instance for each hub, got %v", seen)
	}
}

func TestForwardsAPI(t *testing.T) {
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	relay := apiclienttest.New(t, "s9")
	relay.AddNode(model.NodeSummary{ID: "n9", Name: "remote", Online: true})
	relay.AddDen("n9", model.Den{ID: "bbbbbbbbbbbb", Name: "far", Kind: model.KindShell, State: model.StateRunning})

	home := tempHome(t)
	b := &openerBackend{fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1")}, node: node}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := &env{t: t, home: home, hub: testServer(t, h), h: h}
	e.addProfile("p9", &fakeRelay{srv: relay.Server, user: model.User{ID: "u9"}}, "s9")

	var me model.Me
	if code, body := e.do("GET", "/api/v1/me", nil, &me); code != 200 || !slices.Contains(me.APIFeatures, model.HubFeatureForwards) {
		t.Fatalf("me: %d %s", code, body)
	}

	local := freeLocalPort(t)
	var f model.Forward
	code, body := e.do("POST", "/api/v1/local/forwards", model.ForwardRequest{Node: "n1", Den: "aaaaaaaaaaaa", RemotePort: 8000, LocalPort: local, Mode: model.ForwardPersistent}, &f)
	if code != http.StatusCreated || f.State != model.ForwardListening || f.DenName != "dev" {
		t.Fatalf("create: %d %s", code, body)
	}
	if ps := node.Ports("aaaaaaaaaaaa"); len(ps) != 1 || !ps[0].Enabled {
		t.Fatalf("the hub must enable the port: %+v", ps)
	}
	echoThrough(t, local)

	var eb model.ErrorBody
	code, body = e.do("POST", "/api/v1/local/forwards", model.ForwardRequest{Node: "n1", Den: "aaaaaaaaaaaa", RemotePort: 8001, LocalPort: local}, nil)
	_ = json.Unmarshal([]byte(body), &eb)
	if code != http.StatusConflict || eb.Error.Detail != model.DetailPortInUse || eb.Error.SuggestedPort == 0 {
		t.Fatalf("in use: %d %s", code, body)
	}

	remote := freeLocalPort(t)
	var rf model.Forward
	code, body = e.do("POST", "/api/v1/local/forwards", model.ForwardRequest{Node: "p9:t9:n9", Den: "bbbbbbbbbbbb", RemotePort: 5432, LocalPort: remote, CreatedBy: model.ForwardByCLI}, &rf)
	if code != http.StatusCreated || rf.State != model.ForwardListening {
		t.Fatalf("create through the relay: %d %s", code, body)
	}
	echoThrough(t, remote)

	var list []model.Forward
	if code, body := e.do("GET", "/api/v1/local/forwards?node=n1", nil, &list); code != 200 || len(list) != 1 || list[0].ID != f.ID {
		t.Fatalf("list: %d %s", code, body)
	}

	var stopped model.Forward
	if code, body := e.do("PATCH", "/api/v1/local/forwards/"+f.ID, model.ForwardPatch{Running: new(false)}, &stopped); code != 200 || stopped.State != model.ForwardStopped {
		t.Fatalf("stop: %d %s", code, body)
	}
	if code, _ := e.do("DELETE", "/api/v1/local/forwards/"+rf.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := e.do("GET", "/api/v1/local/forwards/"+rf.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("get after delete: %d", code)
	}
}

func udpEchoThrough(t *testing.T, port int, msg string) {
	t.Helper()
	c, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != msg {
		t.Fatalf("udp echo %q, %v", buf[:n], err)
	}
}

func freeUDPLocalPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

func TestUDPForwardsAPI(t *testing.T) {
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	relay := apiclienttest.New(t, "s9")
	relay.AddNode(model.NodeSummary{ID: "n9", Name: "remote", Online: true})
	relay.AddDen("n9", model.Den{ID: "bbbbbbbbbbbb", Name: "far", Kind: model.KindShell, State: model.StateRunning})
	relay.AddNode(model.NodeSummary{ID: "n8", Name: "old", Online: true})
	relay.AddDen("n8", model.Den{ID: "cccccccccccc", Name: "aged", Kind: model.KindShell, State: model.StateRunning})
	relay.SetNodeVersion("n8", "0.2.20")

	home := tempHome(t)
	b := &openerBackend{fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1")}, node: node}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	e := &env{t: t, home: home, hub: testServer(t, h), h: h}
	e.addProfile("p9", &fakeRelay{srv: relay.Server, user: model.User{ID: "u9"}}, "s9")

	var me model.Me
	if code, body := e.do("GET", "/api/v1/me", nil, &me); code != 200 || !slices.Contains(me.APIFeatures, model.HubFeatureUDP) {
		t.Fatalf("me: %d %s", code, body)
	}
	for _, tc := range []struct{ node, den string }{{"n1", "aaaaaaaaaaaa"}, {"p9:t9:n9", "bbbbbbbbbbbb"}} {
		local := freeUDPLocalPort(t)
		var f model.Forward
		code, body := e.do("POST", "/api/v1/local/forwards", model.ForwardRequest{Node: tc.node, Den: tc.den, RemotePort: 53,
			LocalPort: local, Protocol: model.PortProtocolUDP}, &f)
		if code != http.StatusCreated || f.Protocol != model.PortProtocolUDP || f.State != model.ForwardListening {
			t.Fatalf("%s create: %d %s", tc.node, code, body)
		}
		udpEchoThrough(t, local, "q-"+tc.node)
	}
	if ps := node.Ports("aaaaaaaaaaaa"); len(ps) != 1 || ps[0].Protocol != model.PortProtocolUDP || !ps[0].Enabled {
		t.Fatalf("the hub must enable UDP 53: %+v", ps)
	}
	var en model.EntranceList
	if code, body := e.do("GET", "/api/v1/entrances?protocol=udp", nil, &en); code != 200 || len(en.Entrances) != 2 {
		t.Fatalf("entrances: %d %s", code, body)
	}

	// An old node would take ?protocol=udp as TCP: 409 needs_upgrade first.
	var eb model.ErrorBody
	code, body := e.do("POST", "/api/v1/local/forwards", model.ForwardRequest{Node: "p9:t9:n8", Den: "cccccccccccc", RemotePort: 53,
		LocalPort: freeUDPLocalPort(t), Protocol: model.PortProtocolUDP}, nil)
	_ = json.Unmarshal([]byte(body), &eb)
	if code != http.StatusConflict || eb.Error.Detail != model.DetailNeedsUpgrade || !strings.Contains(eb.Error.Message, "needs Knoll v0.2.21 for UDP") {
		t.Fatalf("old node: %d %s", code, body)
	}
	if ps := relay.Ports("cccccccccccc"); len(ps) != 0 {
		t.Fatalf("the old node got a port: %+v", ps)
	}
}
