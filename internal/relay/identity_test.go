package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

func identityRequest(team, node, url, token string) model.RelayIdentityRequest {
	rq := model.RelayIdentityRequest{TeamID: team, NodeID: node, Nonce: bytes.Repeat([]byte{7}, 32), URL: url}
	rq.MAC = tunnel.NodeIdentityMAC(tunnel.IdentityKey(token), rq)
	return rq
}

// identity posts rq and gives the status, the MAC and the raw body. It moves the clock first, so the rate limit does not count.
func (tr *testRelay) identity(rq model.RelayIdentityRequest, hdr http.Header) (int, []byte, string) {
	tr.t.Helper()
	tr.clock.add(time.Minute)
	b, _ := json.Marshal(rq)
	r, _ := http.NewRequest("POST", tr.srv.URL+"/api/v1/relay/identity", bytes.NewReader(b))
	for k, v := range hdr {
		r.Header[k] = v
	}
	if h := hdr.Get("Host"); h != "" {
		r.Host = h
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		tr.t.Fatal(err)
	}
	defer resp.Body.Close()
	var body bytes.Buffer
	_, _ = body.ReadFrom(resp.Body)
	var out model.RelayIdentityResponse
	if resp.StatusCode == http.StatusOK {
		_ = json.Unmarshal(body.Bytes(), &out)
	}
	return resp.StatusCode, out.MAC, body.String()
}

func TestRelayIdentity(t *testing.T) {
	tr := newTestRelay(t, Config{PublicURL: "https://Relay.example.com:443/", TrustedProxy: "127.0.0.1"})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	var team2 model.Team
	if code := tr.call("POST", "/api/v1/teams", owner.Token, model.CreateTeamRequest{Name: "Second"}, &team2); code != 201 {
		t.Fatalf("second team = %d", code)
	}
	reg, code := tr.register(owner.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	reg2, code := tr.register(owner.Token, team2.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "studio"})
	if code != 200 {
		t.Fatalf("register in team 2 = %d", code)
	}
	key := tunnel.IdentityKey(reg.NodeToken)

	// The public URL in each spelling, and a loopback URL.
	for _, u := range []string{"https://relay.example.com", "https://RELAY.example.com:443/", "http://127.0.0.1:9999", "http://localhost:7780", "http://[::1]:7780"} {
		rq := identityRequest(team.ID, "n1", u, reg.NodeToken)
		if code, mac, body := tr.identity(rq, nil); code != 200 || !bytes.Equal(mac, tunnel.RelayIdentityMAC(key, rq)) {
			t.Errorf("%s = %d %s", u, code, body)
		}
	}

	// A URL that the relay does not vouch for gets no proof, whatever the request headers say.
	forged := http.Header{"Host": {"relay.example.net"}, "X-Forwarded-Host": {"relay.example.net"}, "X-Forwarded-Proto": {"https"}}
	for _, u := range []string{"https://relay.example.net", "http://relay.example.com", "https://relay.example.com:8443", "https://relay.example.com/other",
		"https://relay.example.com.example.net", "https://127.0.0.1.example.net", "https://localhost.example.net", "https://ann@relay.example.com", "nonsense",
		"http://127.0.0.1:7780/f/ops/app", "http://localhost:7777/p/x", "http://[::1]:7780/x/"} {
		code, mac, body := tr.identity(identityRequest(team.ID, "n1", u, reg.NodeToken), forged)
		if code != 409 || mac != nil || !strings.Contains(body, model.DetailURLNotVouched) {
			t.Errorf("%s = %d %s, want 409 %s", u, code, body, model.DetailURLNotVouched)
		}
	}

	// Each wrong credential gives one answer, also for a URL that the relay does not vouch for.
	tampered := identityRequest(team.ID, "n1", "https://relay.example.com", reg.NodeToken)
	tampered.URL = "http://127.0.0.1:1"
	zeroKey := model.RelayIdentityRequest{TeamID: team.ID, NodeID: "nope", Nonce: make([]byte, 32), URL: "https://relay.example.com"}
	zeroKey.MAC = tunnel.NodeIdentityMAC(make([]byte, 32), zeroKey)
	var answer string
	for name, rq := range map[string]model.RelayIdentityRequest{
		"wrong token":             identityRequest(team.ID, "n1", "https://relay.example.com", "wn_wrong"),
		"wrong token, other URL":  identityRequest(team.ID, "n1", "https://relay.example.net", "wn_wrong"),
		"unknown node":            identityRequest(team.ID, "n2", "https://relay.example.com", reg.NodeToken),
		"unknown node, zero key":  zeroKey,
		"unknown team":            identityRequest("nope", "n1", "https://relay.example.com", reg.NodeToken),
		"token of another team":   identityRequest(team.ID, "n1", "https://relay.example.com", reg2.NodeToken),
		"token in another team":   identityRequest(team2.ID, "n1", "https://relay.example.com", reg.NodeToken),
		"changed after the proof": tampered,
	} {
		code, _, body := tr.identity(rq, nil)
		if answer == "" {
			answer = body
		}
		if code != 401 || body != answer {
			t.Errorf("%s = %d %s, want 401 %s", name, code, body, answer)
		}
	}

	// Malformed requests.
	for name, change := range map[string]func(*model.RelayIdentityRequest){
		"short nonce": func(r *model.RelayIdentityRequest) { r.Nonce = make([]byte, 15) },
		"long nonce":  func(r *model.RelayIdentityRequest) { r.Nonce = make([]byte, 65) },
		"short mac":   func(r *model.RelayIdentityRequest) { r.MAC = r.MAC[:31] },
		"no url":      func(r *model.RelayIdentityRequest) { r.URL = "" },
		"long url":    func(r *model.RelayIdentityRequest) { r.URL = "https://" + strings.Repeat("a", 2048) },
		"no team":     func(r *model.RelayIdentityRequest) { r.TeamID = "" },
		"long node":   func(r *model.RelayIdentityRequest) { r.NodeID = strings.Repeat("n", 65) },
		"large body":  func(r *model.RelayIdentityRequest) { r.URL = strings.Repeat("a", 9<<10) },
	} {
		rq := identityRequest(team.ID, "n1", "https://relay.example.com", reg.NodeToken)
		change(&rq)
		if code, _, body := tr.identity(rq, nil); code != 400 {
			t.Errorf("%s = %d %s, want 400", name, code, body)
		}
	}
}

// Without a public URL the relay vouches for loopback only.
func TestRelayIdentityWithoutPublicURL(t *testing.T) {
	tr := newTestRelay(t, Config{})
	owner := tr.signup("owner@example.com")
	team := tr.firstTeam(owner.Token)
	reg, _ := tr.register(owner.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1"})
	if code, _, body := tr.identity(identityRequest(team.ID, "n1", "https://relay.example.com", reg.NodeToken), http.Header{"Host": {"relay.example.com"}}); code != 409 {
		t.Fatalf("no public URL = %d %s", code, body)
	}
	if code, _, body := tr.identity(identityRequest(team.ID, "n1", tr.srv.URL, reg.NodeToken), nil); code != 200 {
		t.Fatalf("loopback = %d %s", code, body)
	}
}

func TestRelayIdentityRateLimit(t *testing.T) {
	tr := newTestRelay(t, Config{})
	rq := req{method: "POST", path: "/api/v1/relay/identity", in: identityRequest("t", "n", "https://relay.example.com", "wn_x")}
	for i := range 10 {
		if code := tr.do(rq, nil); code != 401 {
			t.Fatalf("try %d = %d", i, code)
		}
	}
	tr.want(429, model.ErrUnavailable, rq)
}
