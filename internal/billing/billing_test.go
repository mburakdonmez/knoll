package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87/webhook"
)

const (
	testSecret  = "whsec_test_secret"
	testPrice   = "price_seat"
	testPublic  = "https://relay.example.test/"
	testBaseURL = "https://relay.example.test"
)

// fakeStripe is a minimal Stripe API that keeps customers and subscriptions.
type fakeStripe struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	n         int
	reqs      []fakeReq
	customers map[string]map[string]string // id -> metadata
	subs      map[string]*fakeSub
}

type fakeReq struct {
	Method, Path string
	Form         url.Values
	Header       http.Header
}

type fakeSub struct {
	ID, Customer, Status string
	Created              int64
	Meta                 map[string]string
	Items                []*fakeItem
}

type fakeItem struct {
	ID, Price string
	Qty       int64
}

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{t: t, customers: map[string]map[string]string{}, subs: map[string]*fakeSub{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeStripe) serve(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("fake stripe: parse form: %v", err)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer sk_test_key" {
		f.t.Errorf("fake stripe: authorization %q", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, fakeReq{Method: r.Method, Path: r.URL.Path, Form: r.Form, Header: r.Header})
	f.n++
	w.Header().Set("Content-Type", "application/json")
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/v1/customers":
		id := fmt.Sprintf("cus_%d", f.n)
		f.customers[id] = map[string]string{"team_id": r.Form.Get("metadata[team_id]")}
		writeJSON(w, map[string]any{"id": id, "object": "customer", "metadata": f.customers[id]})
	case r.Method == http.MethodPost && path == "/v1/checkout/sessions":
		id := fmt.Sprintf("cs_%d", f.n)
		writeJSON(w, map[string]any{"id": id, "object": "checkout.session", "url": "https://checkout.stripe.test/" + id})
	case r.Method == http.MethodPost && path == "/v1/billing_portal/sessions":
		id := fmt.Sprintf("bps_%d", f.n)
		writeJSON(w, map[string]any{"id": id, "object": "billing_portal.session", "url": "https://portal.stripe.test/" + id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/subscriptions/"):
		s, ok := f.subs[strings.TrimPrefix(path, "/v1/subscriptions/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{
				"type": "invalid_request_error", "code": "resource_missing", "message": "No such subscription"}})
			return
		}
		writeJSON(w, f.subJSON(s, r.Form.Get("expand[0]") == "customer"))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/v1/subscription_items/"):
		id := strings.TrimPrefix(path, "/v1/subscription_items/")
		for _, s := range f.subs {
			for _, it := range s.Items {
				if it.ID != id {
					continue
				}
				fmt.Sscan(r.Form.Get("quantity"), &it.Qty)
				if p := r.Form.Get("price"); p != "" {
					it.Price = p
				}
				writeJSON(w, map[string]any{"id": it.ID, "object": "subscription_item", "quantity": it.Qty,
					"price": map[string]any{"id": it.Price, "object": "price"}})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		writeJSON(w, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "resource_missing"}})
	default:
		f.t.Errorf("fake stripe: unexpected %s %s", r.Method, path)
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"error": map[string]any{"type": "invalid_request_error", "message": "unexpected"}})
	}
}

func (f *fakeStripe) subJSON(s *fakeSub, expandCustomer bool) map[string]any {
	items := []any{}
	for _, it := range s.Items {
		items = append(items, map[string]any{"id": it.ID, "object": "subscription_item", "quantity": it.Qty,
			"price": map[string]any{"id": it.Price, "object": "price"}})
	}
	var customer any = s.Customer
	if expandCustomer {
		customer = map[string]any{"id": s.Customer, "object": "customer", "metadata": f.customers[s.Customer]}
	}
	return map[string]any{
		"id": s.ID, "object": "subscription", "status": s.Status, "created": s.Created,
		"customer": customer, "metadata": s.Meta,
		"items": map[string]any{"object": "list", "data": items},
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeStripe) addSub(s *fakeSub) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[s.ID] = s
}

func (f *fakeStripe) setStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[id].Status = status
}

func (f *fakeStripe) snapshot(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subJSON(f.subs[id], false)
}

func (f *fakeStripe) requests() []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeReq(nil), f.reqs...)
}

func (f *fakeStripe) posts(path string) []fakeReq {
	var out []fakeReq
	for _, r := range f.requests() {
		if r.Method == http.MethodPost && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

type row struct {
	customer, sub string
	seats         int
	status        string
}

type memStore struct {
	mu    sync.Mutex
	teams map[string]row
	sets  int
}

func newStore(teams ...string) *memStore {
	s := &memStore{teams: map[string]row{}}
	for _, t := range teams {
		s.teams[t] = row{status: StatusNone}
	}
	return s
}

func (s *memStore) TeamBilling(_ context.Context, team string) (string, string, int, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.teams[team]
	if !ok {
		return "", "", 0, "", fmt.Errorf("%w: %s", ErrUnknownTeam, team)
	}
	return r.customer, r.sub, r.seats, r.status, nil
}

func (s *memStore) SetTeamBilling(_ context.Context, team string, seats int, status, customer, sub string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.teams[team]; !ok {
		return fmt.Errorf("%w: %s", ErrUnknownTeam, team)
	}
	s.teams[team] = row{customer: customer, sub: sub, seats: seats, status: status}
	s.sets++
	return nil
}

func (s *memStore) get(team string) row {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.teams[team]
}

func (s *memStore) put(team string, r row) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.teams[team] = r
}

func (s *memStore) setCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sets
}

func newTestProvider(t *testing.T, f *fakeStripe, store Store) Provider {
	t.Helper()
	p, err := New(Config{SecretKey: "sk_test_key", WebhookSecret: testSecret, PriceID: testPrice,
		PublicURL: testPublic, APIBase: f.srv.URL}, store)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// deliver posts a signed event and returns the HTTP status.
func deliver(t *testing.T, p Provider, evType string, obj any, secret string, ts time.Time) int {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"id": fmt.Sprintf("evt_%d", time.Now().UnixNano()), "object": "event", "api_version": "2020-08-27",
		"created": ts.Unix(), "type": evType, "data": map[string]any{"object": obj},
	})
	if err != nil {
		t.Fatal(err)
	}
	sp := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: secret, Timestamp: ts})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/billing/stripe/webhook", bytes.NewReader(payload))
	req.Header.Set("Stripe-Signature", sp.Header)
	rec := httptest.NewRecorder()
	p.HandleWebhook(rec, req)
	return rec.Code
}

func send(t *testing.T, p Provider, evType string, obj any) {
	t.Helper()
	if code := deliver(t, p, evType, obj, testSecret, time.Now()); code != http.StatusOK {
		t.Fatalf("%s: status %d", evType, code)
	}
}

func wantRow(t *testing.T, s *memStore, team string, want row) {
	t.Helper()
	if got := s.get(team); got != want {
		t.Fatalf("team %s: got %+v, want %+v", team, got, want)
	}
}

func activeSub(id, customer, team string, qty int64, created int64) *fakeSub {
	return &fakeSub{ID: id, Customer: customer, Status: "active", Created: created,
		Meta: map[string]string{"team_id": team}, Items: []*fakeItem{{ID: "si_" + id, Price: testPrice, Qty: qty}}}
}

func TestNewRequiresKeys(t *testing.T) {
	full := Config{SecretKey: "sk", WebhookSecret: "wh", PriceID: "price", PublicURL: "https://r"}
	if _, err := New(full, newStore()); err != nil {
		t.Fatalf("full config: %v", err)
	}
	for name, mutate := range map[string]func(*Config){
		"secret":  func(c *Config) { c.SecretKey = "" },
		"webhook": func(c *Config) { c.WebhookSecret = "" },
		"price":   func(c *Config) { c.PriceID = "" },
		"public":  func(c *Config) { c.PublicURL = "" },
	} {
		c := full
		mutate(&c)
		if _, err := New(c, newStore()); err == nil {
			t.Errorf("%s missing: no error", name)
		} else if strings.Contains(err.Error(), "sk") || strings.Contains(err.Error(), "wh") {
			t.Errorf("%s missing: error leaks a key: %v", name, err)
		}
	}
	if _, err := New(full, nil); err == nil {
		t.Error("nil store: no error")
	}
}

// docs/security.md: Knoll sends no telemetry. stripe-go sends it by default: the metrics of a call go with the next
// one, and an id that it keeps in the config folder of the user goes with each call.
func TestNoStripeTelemetry(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("APPDATA", config) // Windows
	f := newFakeStripe(t)
	p := newTestProvider(t, f, newStore("team_1"))
	ctx := context.Background()
	if _, err := p.Checkout(ctx, "team_1", "Acme", "owner@example.test", 1); err != nil { // two calls
		t.Fatal(err)
	}
	if _, err := p.Portal(ctx, "team_1"); err != nil {
		t.Fatal(err)
	}
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d calls to Stripe, want 3", len(reqs))
	}
	for i, r := range reqs {
		if v := r.Header.Get("X-Stripe-Client-Telemetry"); v != "" {
			t.Errorf("call %d, %s %s: X-Stripe-Client-Telemetry %s", i+1, r.Method, r.Path, v)
		}
		if v := r.Header.Get("X-Stripe-Client-User-Agent"); strings.Contains(v, "telemetry_id") || strings.Contains(v, "platform") {
			t.Errorf("call %d, %s %s: X-Stripe-Client-User-Agent %s", i+1, r.Method, r.Path, v)
		}
	}
	files, err := os.ReadDir(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) > 0 {
		t.Errorf("stripe-go wrote %s in the config folder of the user", files[0].Name())
	}
}

func TestCheckoutNewTeam(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	p := newTestProvider(t, f, store)

	u, err := p.Checkout(context.Background(), "team_1", "Acme", "owner@example.test", 3)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://checkout.stripe.test/cs_") {
		t.Fatalf("url %q", u)
	}
	cust := f.posts("/v1/customers")
	if len(cust) != 1 {
		t.Fatalf("customer creates: %d", len(cust))
	}
	if c := cust[0].Form; c.Get("email") != "owner@example.test" || c.Get("name") != "Acme" || c.Get("metadata[team_id]") != "team_1" {
		t.Fatalf("customer params %v", c)
	}
	r := store.get("team_1")
	if r.customer == "" || r.sub != "" || r.seats != 0 || r.status != StatusNone {
		t.Fatalf("store after checkout %+v", r)
	}
	sess := f.posts("/v1/checkout/sessions")
	if len(sess) != 1 {
		t.Fatalf("sessions: %d", len(sess))
	}
	want := map[string]string{
		"mode":                                 "subscription",
		"customer":                             r.customer,
		"client_reference_id":                  "team_1",
		"line_items[0][price]":                 testPrice,
		"line_items[0][quantity]":              "3",
		"success_url":                          testBaseURL + "/teams/team_1/billing?checkout=success",
		"cancel_url":                           testBaseURL + "/teams/team_1/billing?checkout=cancel",
		"metadata[team_id]":                    "team_1",
		"subscription_data[metadata][team_id]": "team_1",
	}
	for k, v := range want {
		if got := sess[0].Form.Get(k); got != v {
			t.Errorf("session %s = %q, want %q", k, got, v)
		}
	}

	// A second checkout reuses the customer.
	if _, err := p.Checkout(context.Background(), "team_1", "Acme", "owner@example.test", 2); err != nil {
		t.Fatal(err)
	}
	if n := len(f.posts("/v1/customers")); n != 1 {
		t.Fatalf("customer creates after second checkout: %d", n)
	}
	if got := f.posts("/v1/checkout/sessions")[1].Form.Get("customer"); got != r.customer {
		t.Fatalf("second session customer %q", got)
	}
}

func TestCheckoutRejectsZeroSeats(t *testing.T) {
	f := newFakeStripe(t)
	p := newTestProvider(t, f, newStore("team_1"))
	if _, err := p.Checkout(context.Background(), "team_1", "Acme", "o@example.test", 0); !errors.Is(err, ErrInvalidSeats) {
		t.Fatalf("err %v", err)
	}
	if n := len(f.requests()); n != 0 {
		t.Fatalf("stripe calls: %d", n)
	}
}

func TestCheckoutExistingSubscriptionUpdatesQuantity(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.customers["cus_a"] = map[string]string{"team_id": "team_1"}
	f.addSub(activeSub("sub_a", "cus_a", "team_1", 2, 100))
	store.put("team_1", row{customer: "cus_a", sub: "sub_a", seats: 2, status: StatusActive})
	p := newTestProvider(t, f, store)

	u, err := p.Checkout(context.Background(), "team_1", "Acme", "o@example.test", 5)
	if err != nil {
		t.Fatal(err)
	}
	if u != testBaseURL+"/teams/team_1/billing?checkout=updated" {
		t.Fatalf("url %q", u)
	}
	upd := f.posts("/v1/subscription_items/si_sub_a")
	if len(upd) != 1 {
		t.Fatalf("item updates: %d", len(upd))
	}
	if q, pb := upd[0].Form.Get("quantity"), upd[0].Form.Get("proration_behavior"); q != "5" || pb != "always_invoice" {
		t.Fatalf("item update quantity=%q proration=%q", q, pb)
	}
	if upd[0].Form.Get("price") != "" {
		t.Fatalf("price changed on a seat item: %v", upd[0].Form)
	}
	if len(f.posts("/v1/checkout/sessions")) != 0 || len(f.posts("/v1/customers")) != 0 {
		t.Fatal("checkout session or customer created for an existing subscription")
	}
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 5, status: StatusActive})
}

func TestCheckoutCanceledSubscriptionStartsNewCheckout(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	s := activeSub("sub_a", "cus_a", "team_1", 2, 100)
	s.Status = "canceled"
	f.addSub(s)
	store.put("team_1", row{customer: "cus_a", sub: "sub_a", seats: 0, status: StatusCanceled})
	p := newTestProvider(t, f, store)

	u, err := p.Checkout(context.Background(), "team_1", "Acme", "o@example.test", 4)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://checkout.stripe.test/") {
		t.Fatalf("url %q", u)
	}
	sess := f.posts("/v1/checkout/sessions")
	if len(sess) != 1 || sess[0].Form.Get("customer") != "cus_a" || sess[0].Form.Get("line_items[0][quantity]") != "4" {
		t.Fatalf("sessions %+v", sess)
	}
	if len(f.posts("/v1/customers")) != 0 || len(f.posts("/v1/subscription_items/si_sub_a")) != 0 {
		t.Fatal("unexpected customer create or item update")
	}
}

func TestPortal(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1", "team_2")
	store.put("team_1", row{customer: "cus_a", status: StatusNone})
	p := newTestProvider(t, f, store)

	u, err := p.Portal(context.Background(), "team_1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u, "https://portal.stripe.test/") {
		t.Fatalf("url %q", u)
	}
	ps := f.posts("/v1/billing_portal/sessions")
	if len(ps) != 1 || ps[0].Form.Get("customer") != "cus_a" || ps[0].Form.Get("return_url") != testBaseURL+"/teams/team_1/billing" {
		t.Fatalf("portal params %+v", ps)
	}
	if _, err := p.Portal(context.Background(), "team_2"); !errors.Is(err, ErrNoCustomer) {
		t.Fatalf("team without customer: %v", err)
	}
	if _, err := p.Portal(context.Background(), "nope"); !errors.Is(err, ErrUnknownTeam) {
		t.Fatalf("unknown team: %v", err)
	}
}

func TestWebhookCheckoutCompleted(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.customers["cus_a"] = map[string]string{"team_id": "team_1"}
	f.addSub(activeSub("sub_a", "cus_a", "team_1", 3, 100))
	p := newTestProvider(t, f, store)

	send(t, p, "checkout.session.completed", map[string]any{
		"id": "cs_1", "object": "checkout.session", "mode": "subscription", "customer": "cus_a",
		"subscription": "sub_a", "client_reference_id": "team_1", "metadata": map[string]string{"team_id": "team_1"},
	})
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 3, status: StatusActive})

	// A payment-mode session is not a seat purchase.
	before := len(f.requests())
	send(t, p, "checkout.session.completed", map[string]any{"id": "cs_2", "object": "checkout.session", "mode": "payment"})
	if len(f.requests()) != before {
		t.Fatal("payment session fetched a subscription")
	}
}

func TestWebhookCheckoutCompletedUsesClientReferenceID(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	s := activeSub("sub_a", "cus_a", "", 2, 100)
	s.Meta = nil
	f.addSub(s)
	p := newTestProvider(t, f, store)

	send(t, p, "checkout.session.completed", map[string]any{
		"id": "cs_1", "object": "checkout.session", "mode": "subscription", "customer": "cus_a",
		"subscription": "sub_a", "client_reference_id": "team_1",
	})
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 2, status: StatusActive})
}

func TestWebhookSubscriptionLifecycle(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.customers["cus_a"] = map[string]string{"team_id": "team_1"}
	s := activeSub("sub_a", "cus_a", "team_1", 2, 100)
	s.Status = "incomplete"
	f.addSub(s)
	p := newTestProvider(t, f, store)

	send(t, p, "customer.subscription.created", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 0, status: StatusNone})

	f.setStatus("sub_a", "trialing")
	send(t, p, "customer.subscription.updated", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 2, status: StatusActive})

	f.mu.Lock()
	f.subs["sub_a"].Items[0].Qty = 7
	f.subs["sub_a"].Status = "active"
	f.mu.Unlock()
	send(t, p, "customer.subscription.updated", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 7, status: StatusActive})

	f.setStatus("sub_a", "unpaid")
	send(t, p, "customer.subscription.updated", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 7, status: StatusPastDue})

	f.setStatus("sub_a", "canceled")
	send(t, p, "customer.subscription.deleted", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 0, status: StatusCanceled})
}

func TestWebhookStatusMapping(t *testing.T) {
	cases := map[string]row{
		"active":             {seats: 4, status: StatusActive},
		"trialing":           {seats: 4, status: StatusActive},
		"past_due":           {seats: 4, status: StatusPastDue},
		"unpaid":             {seats: 4, status: StatusPastDue},
		"canceled":           {seats: 0, status: StatusCanceled},
		"incomplete_expired": {seats: 0, status: StatusCanceled},
		"incomplete":         {seats: 0, status: StatusNone},
	}
	for stripeStatus, want := range cases {
		t.Run(stripeStatus, func(t *testing.T) {
			f := newFakeStripe(t)
			store := newStore("team_1")
			s := activeSub("sub_a", "cus_a", "team_1", 4, 100)
			s.Status = stripeStatus
			f.addSub(s)
			p := newTestProvider(t, f, store)
			send(t, p, "customer.subscription.updated", f.snapshot("sub_a"))
			want.customer, want.sub = "cus_a", "sub_a"
			wantRow(t, store, "team_1", want)
		})
	}
}

func TestWebhookSubscriptionDeletedGoneFromStripe(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	store.put("team_1", row{customer: "cus_a", sub: "sub_a", seats: 3, status: StatusActive})
	p := newTestProvider(t, f, store)

	obj := f.subJSON(&fakeSub{ID: "sub_a", Customer: "cus_a", Status: "canceled", Created: 100,
		Meta: map[string]string{"team_id": "team_1"}, Items: []*fakeItem{{ID: "si_a", Price: testPrice, Qty: 3}}}, false)
	send(t, p, "customer.subscription.deleted", obj)
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 0, status: StatusCanceled})
}

func TestWebhookTeamFromCustomerMetadata(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.customers["cus_a"] = map[string]string{"team_id": "team_1"}
	s := activeSub("sub_a", "cus_a", "", 2, 100)
	s.Meta = nil
	f.addSub(s)
	p := newTestProvider(t, f, store)

	send(t, p, "customer.subscription.created", f.snapshot("sub_a"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 2, status: StatusActive})
}

func TestWebhookInvoicePaymentFailed(t *testing.T) {
	invoices := map[string]map[string]any{
		"old api": {"id": "in_1", "object": "invoice", "customer": "cus_a", "subscription": "sub_a"},
		"new api": {"id": "in_1", "object": "invoice", "customer": "cus_a",
			"parent": map[string]any{"type": "subscription_details",
				"subscription_details": map[string]any{"subscription": "sub_a"}}},
	}
	for name, inv := range invoices {
		t.Run(name, func(t *testing.T) {
			f := newFakeStripe(t)
			store := newStore("team_1")
			s := activeSub("sub_a", "cus_a", "team_1", 3, 100)
			s.Status = "past_due"
			f.addSub(s)
			store.put("team_1", row{customer: "cus_a", sub: "sub_a", seats: 3, status: StatusActive})
			p := newTestProvider(t, f, store)

			send(t, p, "invoice.payment_failed", inv)
			wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 3, status: StatusPastDue})
		})
	}
}

func TestWebhookBadSignature(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.addSub(activeSub("sub_a", "cus_a", "team_1", 3, 100))
	p := newTestProvider(t, f, store)
	obj := f.snapshot("sub_a")

	if code := deliver(t, p, "customer.subscription.updated", obj, "whsec_other", time.Now()); code != http.StatusBadRequest {
		t.Fatalf("wrong secret: %d", code)
	}
	if code := deliver(t, p, "customer.subscription.updated", obj, testSecret, time.Now().Add(-time.Hour)); code != http.StatusBadRequest {
		t.Fatalf("old timestamp: %d", code)
	}

	payload := []byte(`{"id":"evt_1","object":"event","type":"customer.subscription.updated","data":{"object":{"id":"sub_a"}}}`)
	sp := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: payload, Secret: testSecret})
	tampered := bytes.Replace(payload, []byte("sub_a"), []byte("sub_b"), 1)
	for name, h := range map[string]string{"missing": "", "tampered": sp.Header} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/billing/stripe/webhook", bytes.NewReader(tampered))
		if h != "" {
			req.Header.Set("Stripe-Signature", h)
		}
		rec := httptest.NewRecorder()
		p.HandleWebhook(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s signature: %d", name, rec.Code)
		}
	}
	if n := len(f.requests()); n != 0 || store.setCount() != 0 {
		t.Fatalf("rejected events touched state: stripe calls %d, store writes %d", n, store.setCount())
	}
}

func TestWebhookReplayIsIdempotent(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.addSub(activeSub("sub_a", "cus_a", "team_1", 3, 100))
	p := newTestProvider(t, f, store)
	obj := f.snapshot("sub_a")

	for range 3 {
		send(t, p, "customer.subscription.updated", obj)
	}
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 3, status: StatusActive})
	if n := store.setCount(); n != 1 {
		t.Fatalf("store writes on replay: %d, want 1", n)
	}
}

func TestWebhookOutOfOrder(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.addSub(activeSub("sub_a", "cus_a", "team_1", 3, 100))
	p := newTestProvider(t, f, store)
	stale := f.snapshot("sub_a") // active, 3 seats

	f.setStatus("sub_a", "canceled")
	send(t, p, "customer.subscription.deleted", f.snapshot("sub_a"))
	// The older "updated" event arrives after the deletion.
	send(t, p, "customer.subscription.updated", stale)
	send(t, p, "invoice.payment_failed", map[string]any{"id": "in_1", "object": "invoice", "subscription": "sub_a"})
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_a", seats: 0, status: StatusCanceled})
}

func TestWebhookOldSubscriptionDoesNotReplaceNewOne(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	old := activeSub("sub_old", "cus_a", "team_1", 2, 100)
	old.Status = "canceled"
	f.addSub(old)
	f.addSub(activeSub("sub_new", "cus_a", "team_1", 4, 200))
	p := newTestProvider(t, f, store)

	send(t, p, "customer.subscription.created", f.snapshot("sub_new"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_new", seats: 4, status: StatusActive})

	send(t, p, "customer.subscription.deleted", f.snapshot("sub_old"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_new", seats: 4, status: StatusActive})

	// An abandoned, still incomplete checkout does not replace the paid subscription.
	inc := activeSub("sub_inc", "cus_a", "team_1", 9, 300)
	inc.Status = "incomplete"
	f.addSub(inc)
	send(t, p, "customer.subscription.created", f.snapshot("sub_inc"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_new", seats: 4, status: StatusActive})

	// A new paid subscription replaces a canceled one.
	f.setStatus("sub_new", "canceled")
	send(t, p, "customer.subscription.deleted", f.snapshot("sub_new"))
	f.setStatus("sub_inc", "active")
	send(t, p, "customer.subscription.updated", f.snapshot("sub_inc"))
	wantRow(t, store, "team_1", row{customer: "cus_a", sub: "sub_inc", seats: 9, status: StatusActive})
}

func TestWebhookIgnoresUnknownTeamAndTypes(t *testing.T) {
	f := newFakeStripe(t)
	store := newStore("team_1")
	f.addSub(activeSub("sub_x", "cus_x", "team_gone", 3, 100))
	p := newTestProvider(t, f, store)

	send(t, p, "customer.subscription.updated", f.snapshot("sub_x"))
	send(t, p, "customer.created", map[string]any{"id": "cus_y", "object": "customer"})
	if store.setCount() != 0 {
		t.Fatalf("store writes: %d", store.setCount())
	}
}

func TestWebhookMethod(t *testing.T) {
	f := newFakeStripe(t)
	p := newTestProvider(t, f, newStore())
	rec := httptest.NewRecorder()
	p.HandleWebhook(rec, httptest.NewRequest(http.MethodGet, "/api/v1/billing/stripe/webhook", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", rec.Code)
	}
}
