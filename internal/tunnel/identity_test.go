package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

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
	} {
		got, err := NormalizeRelayURL(in, false)
		if err != nil || got != want {
			t.Errorf("NormalizeRelayURL(%q) = %q, %v; want %q", in, got, err, want)
		}
		if again, err := NormalizeRelayURL(got, false); err != nil || again != got {
			t.Errorf("NormalizeRelayURL(%q) is not stable: %q, %v", got, again, err)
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
		{refuse(409, model.ErrConflict, model.DetailURLNotVouched), 409, "--public-url"},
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
