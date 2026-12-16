package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// stripeStub counts the Stripe API calls it gets.
type stripeStub struct {
	srv       *httptest.Server
	calls     atomic.Int64
	customers atomic.Int64
}

func newStripeStub(t *testing.T) *stripeStub {
	s := &stripeStub{}
	s.srv = newTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/customers":
			n := s.customers.Add(1)
			time.Sleep(50 * time.Millisecond) // widen the race window
			fmt.Fprintf(w, `{"id":"cus_%d","object":"customer"}`, n)
		case r.Method == "POST" && r.URL.Path == "/v1/checkout/sessions":
			r.ParseForm()
			fmt.Fprintf(w, `{"id":"cs_1","object":"checkout.session","url":"https://checkout.example/pay?customer=%s"}`, r.Form.Get("customer"))
		default:
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","message":"no such route"}}`)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestConcurrentCheckoutsCreateOneCustomer(t *testing.T) {
	st := newStripeStub(t)
	tr := newTestRelay(t, Config{Plans: true, PublicURL: "https://relay.example",
		StripeSecretKey: "sk_test_x", StripeWebhookSecret: "whsec_x", StripePriceID: "price_x", StripeAPIBase: st.srv.URL})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	var info model.RelayInfo
	tr.call("GET", "/api/v1/relay/info", "", nil, &info)
	if !info.Plans.Billing {
		t.Fatalf("billing off: %+v", info.Plans)
	}
	var wg sync.WaitGroup
	urls := make([]string, 4)
	for i := range urls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var u model.URLResponse
			if code := tr.call("POST", "/api/v1/teams/"+team.ID+"/billing/checkout", o.Token, model.CheckoutRequest{Seats: 2}, &u); code != 200 {
				t.Errorf("checkout = %d", code)
			}
			urls[i] = u.URL
		}()
	}
	wg.Wait()
	if n := st.customers.Load(); n != 1 {
		t.Fatalf("%d Stripe customers for one team", n)
	}
	for _, u := range urls {
		if u != "https://checkout.example/pay?customer=cus_1" {
			t.Fatalf("checkout url %q", u)
		}
	}
	var bi model.BillingInfo
	if code := tr.call("GET", "/api/v1/teams/"+team.ID+"/billing", o.Token, nil, &bi); code != 200 || !bi.Enabled || !bi.CanManage || bi.Plan.Name != "free" {
		t.Fatalf("billing = %d %+v", code, bi)
	}
	tr.want(400, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/billing/checkout", token: o.Token, in: model.CheckoutRequest{Seats: 0}})
}

func TestNoOutboundCallsWithoutStripeOrSMTP(t *testing.T) {
	st := newStripeStub(t)
	// Plans on, but no Stripe keys: billing stays off even with an API base.
	tr := newTestRelay(t, Config{Plans: true, PublicURL: "https://relay.example", StripeAPIBase: st.srv.URL})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	tr.want(404, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/billing/checkout", token: o.Token, in: model.CheckoutRequest{Seats: 1}})
	tr.want(404, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/billing/portal", token: o.Token})
	tr.want(404, "", req{method: "POST", path: "/api/v1/billing/stripe/webhook", in: map[string]any{"type": "checkout.session.completed"}})
	var bi model.BillingInfo
	tr.call("GET", "/api/v1/teams/"+team.ID+"/billing", o.Token, nil, &bi)
	if bi.Enabled {
		t.Fatalf("billing = %+v", bi)
	}
	// No SMTP: invites and sign-in links send nothing.
	var iv model.Invite
	tr.call("POST", "/api/v1/teams/"+team.ID+"/invites", o.Token, model.InviteRequest{Email: "x@example.com"}, &iv)
	if iv.Emailed {
		t.Fatal("invite claims to be emailed")
	}
	if st.calls.Load() != 0 {
		t.Fatalf("%d calls to Stripe", st.calls.Load())
	}
	// Plans off: Stripe keys alone do not turn billing on.
	off := newTestRelay(t, Config{PublicURL: "https://relay.example", StripeSecretKey: "sk", StripeWebhookSecret: "wh", StripePriceID: "p", StripeAPIBase: st.srv.URL})
	if off.rl.billing != nil || off.rl.Info().Plans.Billing {
		t.Fatal("billing on with plans off")
	}
	// Billing on without a public URL is a start-up error.
	if _, err := New(Config{Home: t.TempDir(), Plans: true, StripeSecretKey: "sk", StripeWebhookSecret: "wh", StripePriceID: "p", SecretsStore: "file:plain", Logger: quietLogger()}); err == nil {
		t.Fatal("billing without public URL accepted")
	}
}

func TestLocalNodeJoinsOperatorTeam(t *testing.T) {
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com"})
	fn := newFakeNode("host")
	if err := tr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", OS: "linux", Arch: "arm64", Handler: fn.handler()}); err != nil {
		t.Fatal(err)
	}
	other := tr.signup("first@example.com")
	op := tr.signup("op@example.com")
	tr.waitOnline(op.Token, "", "host", true)
	if len(tr.nodes(other.Token, "")) != 0 {
		t.Fatal("another user sees the host node")
	}
	var b model.Den
	if code := tr.call("POST", "/api/v1/nodes/host/api/v1/dens", op.Token, model.CreateDenRequest{Kind: model.KindShell}, &b); code != 201 || b.CreatedBy == nil {
		t.Fatalf("create on host node = %d %+v", code, b)
	}
	if h := fn.header(); h.Get("X-Knoll-User") != op.User.ID || h.Get("X-Knoll-Team") != tr.firstTeam(op.Token).ID {
		t.Fatalf("host node headers %v", h)
	}
	ws, _, err := dialWS(tr, "/api/v1/nodes/host/api/v1/dens/"+b.ID+"/terminal", op.Token, nil)
	if err != nil {
		t.Fatalf("terminal on host node: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws.Write(ctx, websocket.MessageText, []byte("x"))
	if _, got, err := ws.Read(ctx); err != nil || string(got) != "echo:x" {
		t.Fatalf("ws %q %v", got, err)
	}
	ws.CloseNow()
	tr.rl.DetachLocal()
	tr.waitOnline(op.Token, "", "host", false)
	// Attaching again works.
	if err := tr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", Handler: fn.handler()}); err != nil {
		t.Fatal(err)
	}
	tr.waitOnline(op.Token, "", "host", true)
}

func TestOfflineNodeAndBadTunnelToken(t *testing.T) {
	tr := newTestRelay(t, Config{})
	s := tr.signup("a@example.com")
	tr.register(s.Token, tr.firstTeam(s.Token).ID, model.RegisterNodeRequest{NodeID: "n1"})
	tr.want(503, model.ErrUnavailable, req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: s.Token})
	tr.want(404, "", req{method: "GET", path: "/api/v1/nodes/n1/other", token: s.Token})
	c, err := tunnel.New(tunnel.Config{RelayURL: tr.srv.URL, NodeToken: "nope", Handler: http.NotFoundHandler(), Logger: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != tunnel.ErrTokenRejected {
		t.Fatalf("Run = %v", err)
	}
}

func TestTunnelReconnectsAfterRelayRestart(t *testing.T) {
	home := t.TempDir()
	ln := listenTest(t)
	addr := ln.Addr().String()
	start := func(l net.Listener) (*Relay, *http.Server) {
		rl, err := New(Config{Home: home, SecretsStore: "file:plain", Logger: quietLogger()})
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: rl.Handler()}
		go srv.Serve(l)
		return rl, srv
	}
	rl, srv := start(ln)
	tr := &testRelay{t: t, rl: rl, srv: &httptest.Server{URL: "http://" + addr}}
	s := tr.signup("a@example.com")
	reg, _ := tr.register(s.Token, "", model.RegisterNodeRequest{NodeID: "n1"})
	client := connectNode(t, "http://"+addr, reg.NodeToken, newFakeNode("n1").handler())
	tr.waitOnline(s.Token, "", "n1", true)
	waitFor(t, "client connected", func() bool { return client.Status().Connected })
	rl.Close()
	srv.Close()
	waitFor(t, "client disconnected", func() bool { return !client.Status().Connected })
	var ln2 net.Listener
	waitFor(t, "port free", func() bool {
		var err error
		ln2, err = net.Listen("tcp", addr)
		return err == nil
	})
	rl2, srv2 := start(ln2)
	defer func() { rl2.Close(); srv2.Close() }()
	tr.rl = rl2
	tr.waitOnline(s.Token, "", "n1", true)
	tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: s.Token})
}

func TestRouterAnswersJSONForUnknownPaths(t *testing.T) {
	tr := newTestRelay(t, Config{})
	var eb model.ErrorBody
	if code := tr.do(req{method: "GET", path: "/api/v1/nope"}, &eb); code != 404 || eb.Error.Code != model.ErrNotFound {
		t.Fatalf("unknown = %d %+v", code, eb)
	}
	b, _ := json.Marshal(eb)
	if !strings.Contains(string(b), "not_found") {
		t.Fatal(string(b))
	}
}
