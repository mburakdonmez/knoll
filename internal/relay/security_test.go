package relay

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// B2: a new relay without owner email does not go to whoever signs up first.
func TestFirstSignupNeedsOwnerSetupCode(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	code := tr.rl.SetupCode()
	if code == "" || !tr.rl.Info().OwnerSetup {
		t.Fatalf("a relay without owner has setup code %q, info %+v", code, tr.rl.Info())
	}
	st, err := os.Stat(SetupCodePath(home))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("setup code file: %v, %v", st, err)
	}
	if b, _ := os.ReadFile(SetupCodePath(home)); strings.TrimSpace(string(b)) != code {
		t.Fatalf("setup code file %q, want %q", b, code)
	}
	// Each relay makes its own code.
	again, err := New(Config{Home: t.TempDir(), SecretsStore: "file:plain", Logger: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if again.SetupCode() == code {
		t.Fatal("two relays share a setup code")
	}
	again.Close()

	signup := func(c model.Credentials) int { return tr.call("POST", "/api/v1/auth/signup", "", c, nil) }
	if got := signup(model.Credentials{Email: "attacker@example.com", Password: "password123"}); got != 403 {
		t.Fatalf("first signup without the setup code = %d, want 403", got)
	}
	if got := signup(model.Credentials{Email: "attacker@example.com", Password: "password123", SetupCode: "ABCD-EFGH-JKMN-PQRS"}); got != 403 {
		t.Fatalf("first signup with a wrong setup code = %d, want 403", got)
	}
	var s model.Session
	in := model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: strings.ToLower(strings.ReplaceAll(code, "-", " "))}
	if got := tr.call("POST", "/api/v1/auth/signup", "", in, &s); got != 200 {
		t.Fatalf("first signup with the setup code = %d", got)
	}
	if !tr.me(s.Token).Operator {
		t.Fatal("the user with the setup code is not the operator")
	}
	if tr.rl.SetupCode() != "" || tr.rl.Info().OwnerSetup {
		t.Fatal("the setup code works after the first signup")
	}
	if _, err := os.Stat(SetupCodePath(home)); !os.IsNotExist(err) {
		t.Fatalf("setup code file after the first signup: %v", err)
	}
	// The relay has an owner: open signup applies again, and the next user is no operator.
	if tr.me(tr.signup("second@example.com").Token).Operator {
		t.Fatal("second user is operator")
	}
}

func TestOwnerSetupCodeSurvivesRestartAndOpensClosedSignup(t *testing.T) {
	home := t.TempDir()
	first, err := New(Config{Home: home, Signup: "closed", SecretsStore: "file:plain", Logger: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	code := first.SetupCode()
	first.Close()
	tr := newTestRelay(t, Config{Home: home, Signup: "closed"})
	if tr.rl.SetupCode() != code {
		t.Fatalf("setup code after a restart %q, want %q", tr.rl.SetupCode(), code)
	}
	tr.want(200, "", req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "o@example.com", Password: "password123", SetupCode: code}})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "x@example.com", Password: "password123", SetupCode: code}})
}

// O1: with an owner email and no email checks, a stranger who signs up with
// that email first does not become the operator.
func TestOwnerEmailSignupNeedsSetupCodeWithoutVerification(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home, OwnerEmail: "op@example.com"})
	code := tr.rl.SetupCode()
	if info := tr.rl.Info(); code == "" || info.OwnerSetup || !info.OwnerSetupEmail {
		t.Fatalf("an owner email relay without verification has setup code %q, info %+v", code, info)
	}
	signup := func(c model.Credentials) int { return tr.call("POST", "/api/v1/auth/signup", "", c, nil) }
	if got := signup(model.Credentials{Email: "OP@example.com", Password: "password123"}); got != 403 {
		t.Fatalf("owner email signup without the setup code = %d, want 403", got)
	}
	// Other emails follow the signup mode. An invite to the owner email does not skip the code.
	attacker := tr.signup("attacker@example.com")
	var iv model.Invite
	tr.call("POST", "/api/v1/teams/"+tr.firstTeam(attacker.Token).ID+"/invites", attacker.Token, model.InviteRequest{Email: "op@example.com"}, &iv)
	if got := signup(model.Credentials{Email: "op@example.com", Password: "password123", Invite: tokenOf(t, iv.Link)}); got != 403 {
		t.Fatalf("owner email signup with an invite and without the setup code = %d, want 403", got)
	}
	if tr.me(attacker.Token).Operator || tr.rl.SetupCode() != code {
		t.Fatal("another signup took the owner account or the setup code")
	}
	var s model.Session
	if got := tr.call("POST", "/api/v1/auth/signup", "", model.Credentials{Email: "op@example.com", Password: "password123", SetupCode: code}, &s); got != 200 {
		t.Fatalf("owner signup with the setup code = %d", got)
	}
	if !tr.me(s.Token).Operator || tr.rl.SetupCode() != "" || tr.rl.Info().OwnerSetupEmail {
		t.Fatal("the owner with the setup code is not the operator, or the code still works")
	}
	if _, err := os.Stat(SetupCodePath(home)); !os.IsNotExist(err) {
		t.Fatalf("setup code file after the owner signup: %v", err)
	}
	tr.signup("someone@example.com")

	// A relay that already has its operator makes no code at its next start.
	if c, err := tr.rl.loadSetupCode(context.Background()); err != nil || c != "" {
		t.Fatalf("a relay with its operator makes setup code %q, %v", c, err)
	}
}

// With email verification, the owner email proves itself: no setup code.
func TestOwnerEmailRelayWithVerificationHasNoSetupCode(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home, OwnerEmail: "op@example.com", Mail: &mailbox{}, PublicURL: "https://relay.example", RequireEmailVerification: true})
	if info := tr.rl.Info(); tr.rl.SetupCode() != "" || info.OwnerSetup || info.OwnerSetupEmail {
		t.Fatal("a relay with an owner email and verification has a setup code")
	}
	if _, err := os.Stat(SetupCodePath(home)); !os.IsNotExist(err) {
		t.Fatalf("setup code file: %v", err)
	}
	tr.signup("op@example.com")
}

// B3: links in emails never come from the request.
func TestEmailLinksUsePublicURLOnly(t *testing.T) {
	if _, err := New(Config{Home: t.TempDir(), Mail: &mailbox{}, SecretsStore: "file:plain", Logger: quietLogger()}); err == nil ||
		!strings.Contains(err.Error(), "public URL") {
		t.Fatalf("SMTP without a public URL: %v", err)
	}
	mb := &mailbox{}
	tr := newTestRelay(t, Config{Mail: mb, PublicURL: "https://relay.example", TrustedProxy: "127.0.0.1, ::1"})
	tr.signup("a@example.com")
	evil := http.Header{"Host": {"evil.tld"}, "X-Forwarded-Host": {"evil.tld"}, "X-Forwarded-Proto": {"https"}}
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", hdr: evil, in: model.EmailLinkRequest{Email: "a@example.com"}})
	if l := mb.waitLink(t, 1); !strings.HasPrefix(l, "https://relay.example/login/email?token=we_") {
		t.Fatalf("emailed link %q", l)
	}
}

// B3: X-Forwarded-* count only from a --trusted-proxy peer.
func TestForwardedHeadersNeedTrustedProxy(t *testing.T) {
	fwd := http.Header{"X-Forwarded-Host": {"evil.tld"}, "X-Forwarded-Proto": {"https"}}
	for _, tc := range []struct {
		proxy, want string
	}{{"", ""}, {"127.0.0.0/8, ::1", "https://evil.tld/device"}} {
		tr := newTestRelay(t, Config{TrustedProxy: tc.proxy})
		var d model.DeviceAuth
		if code := tr.do(req{method: "POST", path: "/api/v1/auth/device", hdr: fwd}, &d); code != 200 {
			t.Fatalf("device start = %d", code)
		}
		want := tc.want
		if want == "" {
			want = tr.srv.URL + "/device"
		}
		if d.VerificationURI != want {
			t.Fatalf("trusted proxy %q: verification URI %q, want %q", tc.proxy, d.VerificationURI, want)
		}
	}
	if _, err := New(Config{Home: t.TempDir(), TrustedProxy: "not-an-ip", SecretsStore: "file:plain", Logger: quietLogger()}); err == nil {
		t.Fatal("a bad trusted proxy is accepted")
	}
	// Without a trusted proxy, a forwarded address shares the budget of the peer.
	tr := newTestRelay(t, Config{})
	login := req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@b.c", Password: "password123"}}
	for range 10 {
		tr.want(401, "", login)
	}
	login.hdr = http.Header{"X-Forwarded-For": {"203.0.113.9"}}
	tr.want(429, "", login)
}

// F1: the first email sign-in of an unverified account ends what the account had before.
func TestFirstEmailLoginEndsEarlierAccess(t *testing.T) {
	mb := &mailbox{}
	tr := newTestRelay(t, Config{Mail: mb, PublicURL: "https://relay.example"})
	tr.signup("owner@example.com")
	squat := tr.signup("victim@example.com")
	var tok model.APIToken
	if code := tr.call("POST", "/api/v1/tokens", squat.Token, model.APITokenRequest{Name: "keep"}, &tok); code != 201 {
		t.Fatalf("token create = %d", code)
	}
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "victim@example.com"}})
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/email-link/verify", "", model.EmailLinkVerifyRequest{Token: tokenOf(t, mb.waitLink(t, 1))}, &s); code != 200 {
		t.Fatalf("email link login = %d", code)
	}
	for _, old := range []string{squat.Token, tok.Token} {
		tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: old})
	}
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "victim@example.com", Password: "password123"}})
	me := tr.me(s.Token)
	if !me.User.EmailVerified || !me.NoPassword {
		t.Fatalf("after the first email login: %+v", me)
	}
	// A verified account keeps its sessions on the next email login.
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "victim@example.com"}})
	tr.want(200, "", req{method: "POST", path: "/api/v1/auth/email-link/verify", in: model.EmailLinkVerifyRequest{Token: tokenOf(t, mb.waitLink(t, 2))}})
	tr.me(s.Token)
}

// F3: a team manager cannot take over a node that another user registered.
func TestReRegisterNeedsOwnerOrNodeToken(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	m1 := tr.join(o.Token, team.ID, "m1@example.com", model.RoleManager)
	m2 := tr.join(o.Token, team.ID, "m2@example.com", model.RoleManager)
	first, code := tr.register(m1.Token, team.ID, model.RegisterNodeRequest{NodeID: "n"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	if _, code := tr.register(m2.Token, team.ID, model.RegisterNodeRequest{NodeID: "n"}); code != 409 {
		t.Fatalf("another manager re-registers = %d, want 409", code)
	}
	if _, code := tr.register(m2.Token, team.ID, model.RegisterNodeRequest{NodeID: "n", NodeTokens: []string{"wn_wrong"}}); code != 409 {
		t.Fatalf("re-register with a wrong node token = %d, want 409", code)
	}
	again, code := tr.register(m1.Token, team.ID, model.RegisterNodeRequest{NodeID: "n"})
	if code != 200 || again.NodeToken == first.NodeToken {
		t.Fatalf("the owner re-registers = %d", code)
	}
	moved, code := tr.register(m2.Token, team.ID, model.RegisterNodeRequest{NodeID: "n", NodeTokens: []string{first.NodeToken, again.NodeToken}})
	if code != 200 || moved.OwnerID != m2.User.ID {
		t.Fatalf("re-register with the node token = %d, owner %q", code, moved.OwnerID)
	}
}
