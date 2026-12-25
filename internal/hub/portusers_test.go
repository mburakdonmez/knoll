package hub

import (
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	devDen  = "aaaaaaaaaaaa" // on this machine, without a link
	appDen  = "bbbbbbbbbbbb" // on this machine
	farDen  = "cccccccccccc" // on node nA of the relay
	teamDen = "dddddddddddd" // on this machine, of the link l1
)

// portEnv is a hub with the local node n1, and the relay p1 with team t1: node nA, and n1 through the link l1.
type portEnv struct {
	*env
	node  *apiclienttest.Hub
	relay *fakeRelay
	bk    *openerBackend
}

func newPortEnv(t *testing.T) *portEnv {
	t.Helper()
	poll, retry := forwardPoll, forwardPortRetry
	forwardPoll, forwardPortRetry = 10*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { forwardPoll, forwardPortRetry = poll, retry })
	node := apiclienttest.New(t, "tok")
	node.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	node.AddNode(model.NodeSummary{ID: "nA", Name: "a"})
	for id, on := range map[string]string{devDen: "n1", appDen: "n1", teamDen: "n1", farDen: "nA"} {
		b := model.Den{ID: id, Name: "den-" + id[:1], Kind: model.KindShell, State: model.StateRunning}
		if id == teamDen {
			b.Labels = map[string]string{backend.LabelLink: "l1"}
		}
		node.AddDen(on, b)
	}
	fr := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1", "nA"}})
	fr.api, fr.denEntrances = node.NodeAPI, node.Entrances
	b := &openerBackend{node: node, fakeBackend: &fakeBackend{localID: "n1", local: node.NodeAPI("n1"),
		links: []model.NodeLink{{ID: "l1", RelayURL: fr.srv.URL, TeamID: "t1", NodeID: "n1", Connected: true}}}}
	e := &portEnv{env: &env{t: t, home: tempHome(t)}, node: node, relay: fr, bk: b}
	e.addProfile("p1", fr, "s1")
	e.start()
	return e
}

// start starts the hub, or the next one after a restart.
func (e *portEnv) start() {
	e.t.Helper()
	if e.h != nil {
		e.hub.Close()
		e.h.Close()
	}
	h, err := New(Config{Backend: e.bk, Home: e.home, Logger: quiet()})
	if err != nil {
		e.t.Fatal(err)
	}
	e.h, e.hub = h, testServer(e.t, h)
	e.t.Cleanup(h.Close)
}

func (e *portEnv) entrance(req model.EntranceRequest) model.Entrance {
	e.t.Helper()
	req.RemotePort = 8000
	if req.Kind == model.EntranceMachine {
		req.Port = freeLocalPort(e.t)
	}
	var en model.Entrance
	if code, body := e.do("POST", "/api/v1/entrances", req, &en); code != http.StatusCreated {
		e.t.Fatalf("create %s: %d %s", req.Kind, code, body)
	}
	return en
}

func (e *portEnv) remove(en model.Entrance) {
	e.t.Helper()
	if code, body := e.do("DELETE", "/api/v1/entrances/"+url.PathEscape(en.Ref), nil, nil); code != http.StatusNoContent {
		e.t.Fatalf("remove %s: %d %s", en.Ref, code, body)
	}
}

func (e *portEnv) has(den string) bool { return len(e.node.Ports(den)) > 0 }

func (e *portEnv) wantPort(den, why string) {
	e.t.Helper()
	// Some passes of the poll loop: a wrong removal would come in one of them.
	for deadline := time.Now().Add(100 * time.Millisecond); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if !e.has(den) {
			e.t.Fatal("the port is gone: " + why)
		}
	}
}

func (e *portEnv) wantGone(den string) {
	e.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); e.has(den); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			e.t.Fatalf("the port stays: %+v", e.node.Ports(den))
		}
	}
}

// The port that a forward of this machine enabled stays while another entrance uses it, and goes with the last one.
func TestForwardPortWithOtherEntrance(t *testing.T) {
	machine := func(node, den string) model.EntranceRequest {
		return model.EntranceRequest{Kind: model.EntranceMachine, Node: node, Den: den}
	}
	into := func(mode string) model.EntranceRequest {
		return model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: devDen, ListenDen: appDen, Mode: mode}
	}
	route := func(den, node string) model.EntranceRequest {
		return model.EntranceRequest{Kind: model.EntranceRoute, Node: "p1:t1:" + node, Den: den, Name: "app", Mode: model.ForwardPersistent}
	}
	for name, tc := range map[string]struct{ first, other model.EntranceRequest }{
		"den entrance":                               {machine("n1", devDen), into(model.ForwardPersistent)},
		"ephemeral den entrance":                     {machine("n1", devDen), into(model.ForwardEphemeral)},
		"relay entrance":                             {machine("p1:t1:nA", farDen), route(farDen, "nA")},
		"relay entrance of a den of this machine":    {machine("n1", teamDen), route(teamDen, "n1")},
		"relay entrance, forward through the relay":  {machine("p1:t1:n1", teamDen), route(teamDen, "n1")},
		"den entrance from another node of the team": {machine("n1", teamDen), model.EntranceRequest{Kind: model.EntranceDen, Node: "p1:t1:n1", Den: teamDen, ListenNode: "p1:t1:nA", ListenDen: farDen}},
	} {
		den := tc.first.Den
		t.Run(name, func(t *testing.T) {
			e := newPortEnv(t)
			fw, other := e.entrance(tc.first), e.entrance(tc.other)
			client := e.connect(tc.first.Node, den)
			e.remove(fw)
			e.wantPort(den, "the other entrance uses it")
			client.echo()
			e.remove(other)
			e.wantGone(den)
		})
		t.Run(name+" ends first", func(t *testing.T) {
			e := newPortEnv(t)
			fw, other := e.entrance(tc.first), e.entrance(tc.other)
			e.remove(other)
			e.wantPort(den, "the forward uses it")
			echoThrough(t, fw.Port)
			e.remove(fw)
			if e.has(den) {
				t.Fatal("the end of the forward must remove the port at once")
			}
		})
	}
}

// denConn is an open connection to a den port, as an entrance has it.
type denConn struct {
	t *testing.T
	c io.ReadWriteCloser
}

func (e *portEnv) connect(node, den string) denConn {
	e.t.Helper()
	if _, _, id, ok := ParseRef(node); ok {
		node = id
	}
	c, err := apiclient.New(e.node.URL(), e.node.Token).DialPort(e.t.Context(), node, den, 8000)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return denConn{e.t, c}
}

func (c denConn) echo() {
	c.t.Helper()
	buf := make([]byte, 4)
	if _, err := c.c.Write([]byte("ping")); err != nil {
		c.t.Fatalf("the connection of the other entrance: %v", err)
	}
	if _, err := io.ReadFull(c.c, buf); err != nil || string(buf) != "ping" {
		c.t.Fatalf("the connection of the other entrance: %q %v", buf, err)
	}
}

// Only a place that can have an entrance to the den keeps its port when it does not answer.
func TestForwardPortPlaceDoesNotAnswer(t *testing.T) {
	failRelay := func(e *portEnv, on bool) { e.relay.failEntrances.Store(on) }
	otherRelay := func(e *portEnv, on bool) {
		if on {
			dead := newFakeRelay(e.t, "s2", map[string][]string{"t1": {"n1", "nA"}})
			e.addProfile("p2", dead, "s2")
			dead.srv.Close()
		}
	}
	for name, tc := range map[string]struct {
		node, den string
		fail      func(e *portEnv, on bool)
		stays     bool
	}{
		"another relay, den of a relay node": {"p1:t1:nA", farDen, otherRelay, false},
		"another relay, den of a link":       {"n1", teamDen, otherRelay, false},
		"relay, den without a link":          {"n1", devDen, failRelay, false},
		"relay, den of a relay node":         {"p1:t1:nA", farDen, failRelay, true},
		"relay, den of its link":             {"n1", teamDen, failRelay, true},
		"node of the team is offline": {"p1:t1:nA", farDen, func(e *portEnv, on bool) {
			e.relay.mu.Lock()
			defer e.relay.mu.Unlock()
			e.relay.listErrors = nil
			if on {
				e.relay.listErrors = []model.EntranceListError{{Where: "nB", Name: "b", Error: "node is offline"}}
			}
		}, true},
		"relay with another URL, link not connected": {"n1", teamDen, func(e *portEnv, on bool) {
			e.bk.mu.Lock()
			e.bk.links = []model.NodeLink{{ID: "l1", RelayURL: "https://relay.example.com", TeamID: "t1", NodeID: "n1"}}
			e.bk.mu.Unlock()
			failRelay(e, on)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPortEnv(t)
			fw := e.entrance(model.EntranceRequest{Kind: model.EntranceMachine, Node: tc.node, Den: tc.den})
			tc.fail(e, true)
			e.remove(fw)
			if !tc.stays {
				if e.has(tc.den) {
					t.Fatal("a place that cannot matter must not keep the port")
				}
				return
			}
			e.wantPort(tc.den, "a place that can have an entrance does not answer")
			tc.fail(e, false)
			e.wantGone(tc.den)
		})
	}
}

// A port that a user changes through this hub belongs to the user, also over a restart of the hub.
func TestForwardPortTakenByUser(t *testing.T) {
	const direct, relayed = "/api/v1/nodes/n1", "/api/v1/profiles/p1/relay/api/v1/nodes/n1"
	for name, tc := range map[string]struct {
		base, den string
		req       model.PortRequest
		stays     bool
	}{
		"enable":                   {direct, devDen, model.PortRequest{Enabled: new(true)}, true},
		"no field":                 {direct, devDen, model.PortRequest{}, true},
		"enable through the relay": {relayed, teamDen, model.PortRequest{Enabled: new(true)}, true},
		"disable":                  {direct, devDen, model.PortRequest{Enabled: new(false)}, false},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", with a restart"}[restart], func(t *testing.T) {
				e := newPortEnv(t)
				fw := e.entrance(model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: tc.den, Mode: model.ForwardPersistent})
				var p model.Port
				if code, body := e.do("PUT", tc.base+"/api/v1/dens/"+tc.den+"/ports/8000", tc.req, &p); code != 200 {
					t.Fatalf("change the port: %d %s", code, body)
				}
				if reqs := e.node.PortRequests(); (reqs[len(reqs)-1].Enabled == nil) != (tc.req.Enabled == nil) || p.Enabled != tc.stays {
					t.Fatalf("the node got %+v and answered %+v", reqs[len(reqs)-1], p)
				}
				if restart {
					e.start()
				}
				e.remove(fw)
				if !tc.stays {
					e.wantGone(tc.den)
					return
				}
				e.wantPort(tc.den, "it belongs to the user")
			})
		}
	}
}

// A hub that starts again removes the port of a forward that does not come back, but not under a den entrance.
func TestForwardPortAfterHubRestart(t *testing.T) {
	e := newPortEnv(t)
	e.entrance(model.EntranceRequest{Kind: model.EntranceMachine, Node: "n1", Den: devDen})
	other := e.entrance(model.EntranceRequest{Kind: model.EntranceDen, Node: "n1", Den: devDen, ListenDen: appDen, Mode: model.ForwardPersistent})
	e.start()
	e.wantPort(devDen, "the den entrance uses it")
	e.remove(other)
	e.wantGone(devDen)
}
