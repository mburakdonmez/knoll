package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestNormalizeRelayURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://relay.example.com":            "https://relay.example.com",
		"https://relay.example.com/":           "https://relay.example.com",
		"https://relay.example.com//":          "https://relay.example.com",
		"HTTPS://Relay.Example.COM:443/":       "https://relay.example.com",
		"https://relay.example.com:8443/":      "https://relay.example.com:8443",
		"https://relay.example.com:80":         "https://relay.example.com:80",
		"https://relay.example.com/Knoll/":     "https://relay.example.com/Knoll",
		"https://relay.example.com/a%2Fb/":     "https://relay.example.com/a%2Fb",
		"https://relay.example.com?x=1#frag":   "https://relay.example.com",
		"https://relay.example.com/?":          "https://relay.example.com",
		"http://127.0.0.1:80/":                 "http://127.0.0.1",
		"http://[::1]:7780/":                   "http://[::1]:7780",
		"https://[2001:DB8::1]:443":            "https://[2001:db8::1]",
		" https://relay.example.com/  ":        "https://relay.example.com",
		"https://relay.example.com:/":          "https://relay.example.com",
		"https://relay.example.com/p//":        "https://relay.example.com/p",
		"https://relay.example.com:0443/admin": "https://relay.example.com:0443/admin",
		// Only A to Z change, and the text after a % in a host stays.
		"https://Relay.mysİte.example":       "https://relay.mys%C4%B0te.example",
		"https://relay.mys%C4%B0te.example/": "https://relay.mys%C4%B0te.example",
		"https://\u212Anoll.example":         "https://%E2%84%AAnoll.example",
		"https://relay%FF.example":           "https://relay%FF.example",
		"https://relay%25A.example":          "https://relay%25A.example",
		"https://[FE80::1%25EN0]:443/":       "https://[fe80::1%25EN0]",
		// An escaped slash is part of the path.
		"https://relay.example.com/a%2F":  "https://relay.example.com/a%2F",
		"https://relay.example.com/a%2F/": "https://relay.example.com/a%2F",
	} {
		got, err := NormalizeRelayURL(in, false)
		if err != nil || got != want {
			t.Errorf("NormalizeRelayURL(%q) = %q, %v; want %q", in, got, err, want)
		}
		if again, err := NormalizeRelayURL(got, false); err != nil || again != got {
			t.Errorf("NormalizeRelayURL(%q) is not stable: %q, %v", got, again, err)
		}
		// The node dials the result of CheckRelayURL, so both forms must have the same path.
		u, err := CheckRelayURL(in, false)
		if n, nerr := url.Parse(got); err != nil || nerr != nil || u.EscapedPath() != n.EscapedPath() || u.ForceQuery {
			t.Errorf("CheckRelayURL(%q) = %v, %v; want the path of %q", in, u, err, got)
		}
	}
	for _, in := range []string{"", "relay.example.com", "http://relay.example.com", "ftp://relay.example.com", "https://"} {
		if got, err := NormalizeRelayURL(in, false); err == nil {
			t.Errorf("NormalizeRelayURL(%q) = %q, want an error", in, got)
		}
	}
	if _, err := NormalizeRelayURL("https://ann:hunter2@relay.example.com", false); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("a URL with a password: %v", err)
	}
	if got, err := NormalizeRelayURL("http://relay.example.com/", true); err != nil || got != "http://relay.example.com" {
		t.Errorf("insecure = %q, %v", got, err)
	}
}

func TestVouchesFor(t *testing.T) {
	const public, local = "https://relay.example.com/knoll", "http://127.0.0.1:7780/knoll"
	for _, c := range []struct {
		public, url string
		want        bool
	}{
		{public, "https://Relay.example.com:443/knoll/", true},
		{public, "https://relay.example.com", false},
		{public, "http://127.0.0.1:7780", true},
		{public, "http://127.0.0.1:7780/", true},
		{public, local, false},
		{local, local + "/", true}, // the public URL of this relay
		{local, local + "/f/ops/app", false},
		{"", "http://localhost:7777/p/x", false},
		{"https://relay.mysite.example", "https://relay.mysİte.example", false},
		{public, public + "%2F", false},
	} {
		if got := VouchesFor(c.public, c.url); got != c.want {
			t.Errorf("VouchesFor(%q, %q) = %v", c.public, c.url, got)
		}
	}
}

// Moving a character between two fields, or taking the node MAC as the relay MAC, gives another MAC.
func TestIdentityMACFieldsAreSeparate(t *testing.T) {
	key := IdentityKey("wn_1")
	base := model.RelayIdentityRequest{TeamID: "ab", NodeID: "c", Nonce: []byte("0123456789abcdef"), URL: "https://r.example.com"}
	moved := base
	moved.TeamID, moved.NodeID = "a", "bc"
	if bytes.Equal(NodeIdentityMAC(key, base), NodeIdentityMAC(key, moved)) {
		t.Error("team and node are not separate")
	}
	moved = base
	moved.Nonce, moved.URL = []byte("0123456789abcdefh"), "ttps://r.example.com"
	if bytes.Equal(RelayIdentityMAC(key, base), RelayIdentityMAC(key, moved)) {
		t.Error("nonce and URL are not separate")
	}
	if bytes.Equal(NodeIdentityMAC(key, base), RelayIdentityMAC(key, base)) {
		t.Error("the node MAC is also a relay MAC")
	}
	if bytes.Equal(NodeIdentityMAC(key, base), NodeIdentityMAC(IdentityKey("wn_2"), base)) {
		t.Error("the key does not count")
	}
}

// identityServer is a server at the new URL. It records every byte that it gets.
type identityServer struct {
	*httptest.Server
	mu     sync.Mutex
	got    bytes.Buffer
	nonces [][]byte
}

func (s *identityServer) seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.String()
}

func newIdentityServer(t *testing.T, features []string, answer func(w http.ResponseWriter, req model.RelayIdentityRequest)) *identityServer {
	t.Helper()
	s := &identityServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.got.WriteString(r.Method + " " + r.URL.String() + "\n")
		_ = r.Header.Write(&s.got)
		s.got.Write(body)
		s.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/relay/info":
			_ = json.NewEncoder(w).Encode(model.RelayInfo{Name: "r", Version: "0.3.2", APIFeatures: features})
		case "/api/v1/relay/identity":
			var req model.RelayIdentityRequest
			_ = json.Unmarshal(body, &req)
			s.mu.Lock()
			s.nonces = append(s.nonces, req.Nonce)
			s.mu.Unlock()
			answer(w, req)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func wantCheckError(t *testing.T, err error, status int, text string) {
	t.Helper()
	se, ok := err.(interface{ HTTPStatus() int })
	if !ok || se.HTTPStatus() != status || !strings.Contains(err.Error(), text) {
		t.Fatalf("error = %v, want status %d with %q", err, status, text)
	}
}

func TestCheckRelayIdentity(t *testing.T) {
	const token = "wn_secret-token"
	key := IdentityKey(token)
	feat := []string{model.RelayFeatureIdentity}
	check := func(s *identityServer) error {
		t.Helper()
		err := CheckRelayIdentity(context.Background(), s.URL, "t1", "n1", token)
		// Neither the token nor its hash reaches the server, whatever it answers.
		got := s.seen()
		b64, _ := json.Marshal(key)
		for _, secret := range []string{token, strings.Trim(string(b64), `"`), "Authorization"} {
			if strings.Contains(got, secret) {
				t.Fatalf("the server got %q in:\n%s", secret, got)
			}
		}
		return err
	}
	mac := func(w http.ResponseWriter, b []byte) {
		_ = json.NewEncoder(w).Encode(model.RelayIdentityResponse{MAC: b})
	}
	refuse := func(status int, code, detail string) func(http.ResponseWriter, model.RelayIdentityRequest) {
		return func(w http.ResponseWriter, _ model.RelayIdentityRequest) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(model.ErrorBody{Error: model.ErrorDetail{Code: code, Detail: detail, Message: "REMOTE TEXT"}})
		}
	}

	good := newIdentityServer(t, feat, func(w http.ResponseWriter, req model.RelayIdentityRequest) {
		if req.TeamID != "t1" || req.NodeID != "n1" || !bytes.Equal(req.MAC, NodeIdentityMAC(key, req)) {
			t.Errorf("request %+v", req)
		}
		mac(w, RelayIdentityMAC(key, req))
	})
	for range 2 {
		if err := check(good); err != nil {
			t.Fatal(err)
		}
	}
	if n := good.nonces; len(n) != 2 || len(n[0]) != 32 || bytes.Equal(n[0], n[1]) {
		t.Fatalf("nonces %x", n)
	}

	other := newIdentityServer(t, feat, func(w http.ResponseWriter, req model.RelayIdentityRequest) {
		mac(w, RelayIdentityMAC(IdentityKey("wn_other"), req))
	})
	wantCheckError(t, check(other), 409, "did not prove")
	reflecting := newIdentityServer(t, feat, func(w http.ResponseWriter, req model.RelayIdentityRequest) { mac(w, req.MAC) })
	wantCheckError(t, check(reflecting), 409, "did not prove")
	var first []byte
	replay := newIdentityServer(t, feat, func(w http.ResponseWriter, req model.RelayIdentityRequest) {
		if first == nil {
			first = RelayIdentityMAC(key, req)
		}
		mac(w, first)
	})
	if err := check(replay); err != nil {
		t.Fatal(err)
	}
	wantCheckError(t, check(replay), 409, "did not prove")
	empty := newIdentityServer(t, feat, func(w http.ResponseWriter, _ model.RelayIdentityRequest) { mac(w, nil) })
	wantCheckError(t, check(empty), 409, "did not prove")

	for _, c := range []struct {
		answer func(http.ResponseWriter, model.RelayIdentityRequest)
		status int
		text   string
	}{
		{refuse(401, model.ErrUnauthorized, ""), 409, "does not know this link"},
		{refuse(409, model.ErrConflict, model.DetailURLNotVouched), 409, "make sure that the URL is correct and that you control this host, because another server can also cause this error. Only then set --public-url"},
		{refuse(429, model.ErrUnavailable, ""), 429, "Wait a minute"},
		{refuse(500, model.ErrInternal, ""), 502, "HTTP 500"},
	} {
		err := check(newIdentityServer(t, feat, c.answer))
		wantCheckError(t, err, c.status, c.text)
		if strings.Contains(err.Error(), "REMOTE TEXT") {
			t.Fatalf("the error repeats text of an unproven server: %v", err)
		}
	}
}

// The node refuses a loopback URL with a path before it sends anything.
func TestCheckRelayIdentityLoopbackPath(t *testing.T) {
	s := newIdentityServer(t, []string{model.RelayFeatureIdentity}, func(http.ResponseWriter, model.RelayIdentityRequest) {})
	wantCheckError(t, CheckRelayIdentity(context.Background(), s.URL+"/p/x", "t1", "n1", "wn_x"), 400, "the URL "+s.URL+"/p/x is a loopback URL with a path")
	if got := s.seen(); got != "" {
		t.Fatalf("the server got:\n%s", got)
	}
}

// A relay that starts, or a proxy before it, answers later: the error does not say that the URL is wrong.
func TestCheckRelayIdentityNotNow(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "REMOTE TEXT", code) }
	}
	cut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, `{"version":`)
	}
	stalled := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		status int
		text   string
	}{
		"502":     {status(502), 502, "does not answer now (HTTP 502). Try again"},
		"503":     {status(503), 502, "does not answer now (HTTP 503). Try again"},
		"429":     {status(429), 429, "Wait a minute, then try again"},
		"cut":     {cut, 502, "does not answer now"},
		"stalled": {stalled, 502, "does not answer now"},
	} {
		for _, path := range []string{"/api/v1/relay/info", "/api/v1/relay/identity"} {
			t.Run(name+path, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == path {
						c.answer(w, r)
						return
					}
					_ = json.NewEncoder(w).Encode(model.RelayInfo{Version: "0.3.2", APIFeatures: []string{model.RelayFeatureIdentity}})
				}))
				defer srv.Close()
				ctx := context.Background()
				if name == "stalled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Second)
					defer cancel()
				}
				err := CheckRelayIdentity(ctx, srv.URL, "t1", "n1", "wn_x")
				wantCheckError(t, err, c.status, c.text)
				if strings.Contains(err.Error(), "REMOTE TEXT") {
					t.Fatalf("the error repeats text of an unproven server: %v", err)
				}
			})
		}
	}
}

// A relay without the feature gets no challenge, only the read of its public info.
func TestCheckRelayIdentityOldRelay(t *testing.T) {
	old := newIdentityServer(t, []string{model.RelayFeatureClone}, func(http.ResponseWriter, model.RelayIdentityRequest) {
		t.Error("an old relay got a challenge")
	})
	wantCheckError(t, CheckRelayIdentity(context.Background(), old.URL, "t1", "n1", "wn_x"), 409, "Upgrade the relay to Knoll v"+model.RelayFeatureSince[model.RelayFeatureIdentity])
	if strings.Contains(old.seen(), "wn_x") {
		t.Fatal("the old relay got the token")
	}
}

func TestCheckRelayIdentityBadServers(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	wantCheckError(t, CheckRelayIdentity(context.Background(), redirect.URL, "t1", "n1", "wn_x"), 409, "redirect")
	if hits != 0 {
		t.Fatal("the check followed a redirect")
	}

	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>") }))
	t.Cleanup(page.Close)
	wantCheckError(t, CheckRelayIdentity(context.Background(), page.URL, "t1", "n1", "wn_x"), 409, "not a Knoll relay")

	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"version":"0.3.2","api_features":["relay_identity"],"name":"`+strings.Repeat("a", 1<<20)+`"}`)
	}))
	t.Cleanup(huge.Close)
	wantCheckError(t, CheckRelayIdentity(context.Background(), huge.URL, "t1", "n1", "wn_x"), 409, "not a Knoll relay")

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	wantCheckError(t, CheckRelayIdentity(context.Background(), gone.URL, "t1", "n1", "wn_x"), 502, "cannot reach the relay at "+gone.URL)
}
