package relay

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func tokenOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

func TestPasswordSignupLoginAndSessionRenewal(t *testing.T) {
	tr := newTestRelay(t, Config{})
	s := tr.signup("Alice@Example.com ")
	if s.User.Email != "alice@example.com" || !strings.HasPrefix(s.Token, "ws_") {
		t.Fatalf("session = %+v", s)
	}
	if !s.ExpiresAt.Equal(tr.clock.now().Add(SessionTTL)) {
		t.Fatalf("expires at %v", s.ExpiresAt)
	}
	me := tr.me(s.Token)
	if me.Context != "relay" || me.User.Email != "alice@example.com" || me.Team == nil || me.Team.Name != "alice's team" || me.Team.Role != model.RoleOwner {
		t.Fatalf("me = %+v", me)
	}
	if me.Team.Plan.Name != "unlimited" {
		t.Fatalf("plans off: plan = %+v", me.Team.Plan)
	}
	tr.want(409, model.ErrConflict, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "alice@example.com", Password: "password123"}})
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "bob@example.com", Password: "short"}})
	tr.want(401, model.ErrUnauthorized, req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "alice@example.com", Password: "wrong-password"}})
	tr.want(401, model.ErrUnauthorized, req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "nobody@example.com", Password: "password123"}})
	var s2 model.Session
	if code := tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: "ALICE@example.com", Password: "password123", Client: "cli"}, &s2); code != 200 {
		t.Fatalf("login = %d", code)
	}
	tr.want(401, "", req{method: "GET", path: "/api/v1/me"})

	// An unused session expires after SessionTTL; use renews it.
	tr.clock.add(SessionTTL - time.Hour)
	tr.me(s2.Token)
	tr.clock.add(time.Hour)
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: s.Token})
	tr.me(s2.Token)

	var list []model.SessionInfo
	tr.call("GET", "/api/v1/sessions", s2.Token, nil, &list)
	if len(list) != 1 || !list[0].Current || list[0].Client != "cli" {
		t.Fatalf("sessions = %+v", list)
	}
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/logout", token: s2.Token})
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: s2.Token})
}

func TestSessionsRevokeAndPasswordChange(t *testing.T) {
	tr := newTestRelay(t, Config{})
	a := tr.signup("a@example.com")
	var b model.Session
	tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: "a@example.com", Password: "password123"}, &b)
	var list []model.SessionInfo
	tr.call("GET", "/api/v1/sessions", a.Token, nil, &list)
	if len(list) != 2 {
		t.Fatalf("sessions = %+v", list)
	}
	var other string
	for _, s := range list {
		if !s.Current {
			other = s.ID
		}
	}
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/sessions/" + other, token: a.Token})
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: b.Token})
	tr.want(404, "", req{method: "DELETE", path: "/api/v1/sessions/" + other, token: a.Token})

	tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: "a@example.com", Password: "password123"}, &b)
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/password", token: a.Token, in: model.PasswordChangeRequest{Current: "nope-nope", New: "newpassword1"}})
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/password", token: a.Token, in: model.PasswordChangeRequest{Current: "password123", New: "newpassword1"}})
	tr.me(a.Token) // the changing session stays
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: b.Token})
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@example.com", Password: "password123"}})
	tr.want(200, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@example.com", Password: "newpassword1"}})
}

func TestSignupModes(t *testing.T) {
	t.Run("closed", func(t *testing.T) {
		tr := newTestRelay(t, Config{Signup: "closed", OwnerEmail: "Owner@example.com"})
		tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "x@example.com", Password: "password123"}})
		o := tr.signup("owner@example.com")
		var info model.RelayInfo
		tr.call("GET", "/api/v1/relay/info", "", nil, &info)
		if info.Signup != "closed" || info.EmailLogin || !info.DeviceLogin || info.Plans.Enabled {
			t.Fatalf("info = %+v", info)
		}
		// Closed: an invite does not create accounts; existing users still accept it.
		team := tr.firstTeam(o.Token)
		var iv model.Invite
		tr.call("POST", "/api/v1/teams/"+team.ID+"/invites", o.Token, model.InviteRequest{Email: "guest@example.com"}, &iv)
		tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "guest@example.com", Password: "password123", Invite: tokenOf(t, iv.Link)}})
	})
	t.Run("invite", func(t *testing.T) {
		tr := newTestRelay(t, Config{Signup: "invite", OwnerEmail: "owner@example.com"})
		var eb model.ErrorBody
		if code := tr.call("POST", "/api/v1/auth/signup", "", model.Credentials{Email: "x@example.com", Password: "password123"}, &eb); code != 403 || !strings.Contains(eb.Error.Message, "invite") {
			t.Fatalf("invite-only signup = %d %+v", code, eb)
		}
		o := tr.signup("owner@example.com")
		tr.join(o.Token, tr.firstTeam(o.Token).ID, "guest@example.com", model.RoleMember)
	})
}

func TestLoginRateLimitPerIP(t *testing.T) {
	tr := newTestRelay(t, Config{TrustedProxy: "127.0.0.1, ::1"})
	for i := range 10 {
		tr.want(401, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@b.c", Password: "password123"}})
		_ = i
	}
	tr.want(429, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@b.c", Password: "password123"}})
	// Token logins share the per-IP budget.
	tr.want(429, "", req{method: "POST", path: "/api/v1/auth/token-login", in: model.TokenLoginRequest{Token: "wl_x"}})
	tr.clock.add(6 * time.Second)
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "a@b.c", Password: "password123"}})

	// X-Forwarded-For counts only from a trusted proxy; the test client is
	// on loopback, which is trusted here, so a forwarded address gets its own budget.
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/login", hdr: http.Header{"X-Forwarded-For": {"203.0.113.9"}},
		in: model.Credentials{Email: "a@b.c", Password: "password123"}})
}

func TestDeviceCodeFlow(t *testing.T) {
	tr := newTestRelay(t, Config{PublicURL: "https://relay.example"})
	a := tr.signup("a@example.com")
	start := func() model.DeviceAuth {
		var d model.DeviceAuth
		if code := tr.call("POST", "/api/v1/auth/device", "", model.DeviceAuthRequest{Client: "knoll cli on box"}, &d); code != 200 {
			t.Fatalf("device = %d", code)
		}
		return d
	}
	poll := func(d model.DeviceAuth) (int, string, model.Session) {
		var eb model.ErrorBody
		var s model.Session
		code := tr.do(req{method: "POST", path: "/api/v1/auth/device/token", in: model.DeviceTokenRequest{DeviceCode: d.DeviceCode}}, &eb)
		if code == 200 {
			tr.clock.add(0)
		}
		return code, eb.Error.Code, s
	}

	d := start()
	if d.VerificationURI != "https://relay.example/device" || d.VerificationURIComplete != "https://relay.example/device?code="+d.UserCode ||
		d.ExpiresIn != 600 || d.Interval != 5 || len(d.UserCode) != 9 {
		t.Fatalf("device auth = %+v", d)
	}
	if code, c, _ := poll(d); code != 428 || c != codePending {
		t.Fatalf("pending = %d %s", code, c)
	}
	if code, c, _ := poll(d); code != 429 || c != codeSlowDown {
		t.Fatalf("fast poll = %d %s", code, c)
	}
	var info deviceInfo
	if code := tr.call("GET", "/api/v1/auth/device?code="+strings.ToLower(d.UserCode), a.Token, nil, &info); code != 200 || info.Client != "knoll cli on box" {
		t.Fatalf("device info = %d %+v", code, info)
	}
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/device/approve", in: model.DeviceApproveRequest{UserCode: d.UserCode, Approve: true}})
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/device/approve", token: a.Token, in: model.DeviceApproveRequest{UserCode: d.UserCode, Approve: true}})
	tr.want(404, "", req{method: "POST", path: "/api/v1/auth/device/approve", token: a.Token, in: model.DeviceApproveRequest{UserCode: d.UserCode, Approve: true}})
	tr.clock.add(5 * time.Second)
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/device/token", "", model.DeviceTokenRequest{DeviceCode: d.DeviceCode}, &s); code != 200 || s.User.ID != a.User.ID {
		t.Fatalf("approved poll = %d %+v", code, s)
	}
	tr.me(s.Token)
	if code, c, _ := poll(d); code != 410 || c != codeExpired {
		t.Fatalf("second poll after approval = %d %s", code, c)
	}

	// Denied.
	d = start()
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/device/approve", token: a.Token, in: model.DeviceApproveRequest{UserCode: d.UserCode}})
	if code, c, _ := poll(d); code != 403 || c != codeDenied {
		t.Fatalf("denied = %d %s", code, c)
	}

	// Expired.
	d = start()
	tr.clock.add(DeviceTTL)
	tr.want(404, "", req{method: "POST", path: "/api/v1/auth/device/approve", token: a.Token, in: model.DeviceApproveRequest{UserCode: d.UserCode, Approve: true}})
	if code, c, _ := poll(d); code != 410 || c != codeExpired {
		t.Fatalf("expired = %d %s", code, c)
	}
}

func TestOneTimeLoginToken(t *testing.T) {
	tr := newTestRelay(t, Config{})
	a := tr.signup("a@example.com")
	var lt model.LoginToken
	if code := tr.call("POST", "/api/v1/auth/login-tokens", a.Token, nil, &lt); code != 200 || !strings.HasPrefix(lt.Token, "wl_") {
		t.Fatalf("login token = %d %+v", code, lt)
	}
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/token-login", "", model.TokenLoginRequest{Token: lt.Token, Client: "laptop"}, &s); code != 200 || s.User.ID != a.User.ID {
		t.Fatalf("token login = %d", code)
	}
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/token-login", in: model.TokenLoginRequest{Token: lt.Token}})

	tr.call("POST", "/api/v1/auth/login-tokens", a.Token, nil, &lt)
	tr.clock.add(LoginTokenTTL)
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/token-login", in: model.TokenLoginRequest{Token: lt.Token}})
}

func TestEmailLinkAndVerification(t *testing.T) {
	mb := &mailbox{}
	tr := newTestRelay(t, Config{Mail: mb, PublicURL: "https://relay.example", RequireEmailVerification: true})
	a := tr.signup("a@example.com")
	if a.User.EmailVerified {
		t.Fatal("new user is verified")
	}
	verify := mb.waitLink(t, 1)
	if !strings.HasPrefix(verify, "https://relay.example/verify-email?token=wv_") {
		t.Fatalf("verify link %q", verify)
	}
	// Unverified: me works, team calls do not.
	tr.me(a.Token)
	tr.want(403, codeEmailUnverify, req{method: "GET", path: "/api/v1/nodes", token: a.Token})
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/verify-email", in: model.EmailLinkVerifyRequest{Token: tokenOf(t, verify)}})
	tr.want(400, "", req{method: "POST", path: "/api/v1/auth/verify-email", in: model.EmailLinkVerifyRequest{Token: tokenOf(t, verify)}})
	if !tr.me(a.Token).User.EmailVerified {
		t.Fatal("not verified")
	}
	tr.clock.add(time.Minute) // refill the per-IP budget of the limited endpoints
	tr.want(200, "", req{method: "GET", path: "/api/v1/nodes", token: a.Token})

	// Email link: 204 for known and unknown emails; only the known one gets mail.
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "nobody@example.com"}})
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "A@example.com"}})
	login := mb.waitLink(t, 2)
	if !strings.HasPrefix(login, "https://relay.example/login/email?token=we_") || mb.count() != 2 {
		t.Fatalf("login link %q, %d mails", login, mb.count())
	}
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/email-link/verify", "", model.EmailLinkVerifyRequest{Token: tokenOf(t, login)}, &s); code != 200 || s.User.ID != a.User.ID {
		t.Fatalf("email link verify = %d", code)
	}
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/email-link/verify", in: model.EmailLinkVerifyRequest{Token: tokenOf(t, login)}})

	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "a@example.com"}})
	login = mb.waitLink(t, 3)
	tr.clock.add(EmailLinkTTL)
	tr.want(401, "", req{method: "POST", path: "/api/v1/auth/email-link/verify", in: model.EmailLinkVerifyRequest{Token: tokenOf(t, login)}})
}

func TestNoMailMeansNoEmailLoginAndLinksForManagers(t *testing.T) {
	tr := newTestRelay(t, Config{})
	if tr.rl.mail.Configured() {
		t.Fatal("mail configured without SMTP")
	}
	tr.want(503, model.ErrUnavailable, req{method: "POST", path: "/api/v1/auth/email-link", in: model.EmailLinkRequest{Email: "a@example.com"}})
	if _, err := New(Config{Home: t.TempDir(), RequireEmailVerification: true, SecretsStore: "file:plain", Logger: quietLogger()}); err == nil {
		t.Fatal("verification without SMTP accepted")
	}
	o := tr.signup("o@example.com")
	team := tr.firstTeam(o.Token)
	var iv model.Invite
	tr.call("POST", "/api/v1/teams/"+team.ID+"/invites", o.Token, model.InviteRequest{Email: "x@example.com"}, &iv)
	if iv.Emailed || !strings.Contains(iv.Link, "/invite?token=wi_") {
		t.Fatalf("invite = %+v", iv)
	}
	var list []model.Invite
	tr.call("GET", "/api/v1/teams/"+team.ID+"/invites", o.Token, nil, &list)
	if len(list) != 1 || list[0].Link != iv.Link {
		t.Fatalf("invites = %+v", list)
	}
}

func TestAPITokensAndTeamScope(t *testing.T) {
	tr := newTestRelay(t, Config{})
	a := tr.signup("a@example.com")
	t1 := tr.firstTeam(a.Token)
	var t2 model.Team
	if code := tr.call("POST", "/api/v1/teams", a.Token, model.CreateTeamRequest{Name: "Second"}, &t2); code != 201 {
		t.Fatalf("team = %d", code)
	}
	tr.onlineNode(a.Token, t1.ID, "n1")
	tr.onlineNode(a.Token, t2.ID, "n2")

	var full, scoped model.APIToken
	tr.call("POST", "/api/v1/tokens", a.Token, model.APITokenRequest{Name: "ci"}, &full)
	if code := tr.call("POST", "/api/v1/tokens", a.Token, model.APITokenRequest{Name: "team2", TeamID: t2.Slug, ExpiresInDays: 1}, &scoped); code != 201 {
		t.Fatalf("scoped = %d", code)
	}
	if !strings.HasPrefix(scoped.Token, "wt_") || scoped.TeamID != t2.ID || scoped.ExpiresAt == nil {
		t.Fatalf("scoped token = %+v", scoped)
	}
	// The scoped token works in its team only, with or without the header.
	if ns := tr.nodes(scoped.Token, ""); len(ns) != 1 || ns[0].ID != "n2" {
		t.Fatalf("scoped nodes = %+v", ns)
	}
	tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/nodes", token: scoped.Token, team: t1.ID})
	tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/nodes/n1/api/v1/node", token: scoped.Token, team: t1.ID})
	tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/teams/" + t1.ID + "/members", token: scoped.Token})
	tr.want(200, "", req{method: "GET", path: "/api/v1/nodes/n2/api/v1/node", token: scoped.Token})
	// Account-level actions need an unscoped credential.
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/tokens", token: scoped.Token, in: model.APITokenRequest{Name: "x"}})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/login-tokens", token: scoped.Token})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/teams", token: scoped.Token, in: model.CreateTeamRequest{Name: "x"}})
	if me := tr.me(scoped.Token); len(me.Teams) != 1 || me.Team.ID != t2.ID {
		t.Fatalf("scoped me = %+v", me)
	}
	// The unscoped token picks a team by header.
	if ns := tr.nodes(full.Token, t1.Slug); len(ns) != 1 || ns[0].ID != "n1" {
		t.Fatalf("full nodes = %+v", ns)
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/password", token: full.Token, in: model.PasswordChangeRequest{Current: "password123", New: "password456"}})

	var list []model.APIToken
	tr.call("GET", "/api/v1/tokens", a.Token, nil, &list)
	if len(list) != 2 || list[0].Token != "" || list[1].LastUsedAt == nil {
		t.Fatalf("tokens = %+v", list)
	}
	tr.clock.add(24 * time.Hour)
	tr.want(401, "", req{method: "GET", path: "/api/v1/nodes", token: scoped.Token})
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/tokens/" + full.ID, token: a.Token})
	tr.want(401, "", req{method: "GET", path: "/api/v1/nodes", token: full.Token})
}

func TestAdminAndDisabledUser(t *testing.T) {
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com"})
	u := tr.signup("user@example.com")
	op := tr.signup("op@example.com")
	tr.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/admin/users", token: u.Token})
	var users []model.AdminUser
	if code := tr.call("GET", "/api/v1/admin/users", op.Token, nil, &users); code != 200 || len(users) != 2 || !users[1].Operator || users[0].Teams != 1 {
		t.Fatalf("admin users = %d %+v", code, users)
	}
	var teams []model.Team
	tr.call("GET", "/api/v1/admin/teams", op.Token, nil, &teams)
	if len(teams) != 2 {
		t.Fatalf("admin teams = %+v", teams)
	}
	tr.onlineNode(u.Token, tr.firstTeam(u.Token).ID, "n1")
	var nodes []model.NodeSummary
	tr.call("GET", "/api/v1/admin/nodes", op.Token, nil, &nodes)
	if len(nodes) != 1 || !nodes[0].Online || nodes[0].TeamName != "user's team" {
		t.Fatalf("admin nodes = %+v", nodes)
	}
	var usage model.AdminUsage
	tr.call("GET", "/api/v1/admin/usage", op.Token, nil, &usage)
	if usage.Users != 2 || usage.Teams != 2 || usage.Nodes != 1 || usage.OnlineNodes != 1 {
		t.Fatalf("usage = %+v", usage)
	}
	yes := true
	var au model.AdminUser
	if code := tr.call("PATCH", "/api/v1/admin/users/"+u.User.ID, op.Token, model.AdminUserRequest{Disabled: &yes}, &au); code != 200 || !au.Disabled {
		t.Fatalf("disable = %d %+v", code, au)
	}
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: u.Token})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "user@example.com", Password: "password123"}})
	tr.want(400, "", req{method: "PATCH", path: "/api/v1/admin/users/" + op.User.ID, token: op.Token, in: model.AdminUserRequest{Disabled: &yes}})
}

func TestMePatchName(t *testing.T) {
	tr := newTestRelay(t, Config{})
	a := tr.signup("a@example.com")
	name := "Alice A."
	var u model.User
	if code := tr.call("PATCH", "/api/v1/me", a.Token, map[string]any{"name": name}, &u); code != 200 || u.Name != name {
		t.Fatalf("patch me = %d %+v", code, u)
	}
	if tr.me(a.Token).User.Name != name {
		t.Fatal("name not saved")
	}
}
