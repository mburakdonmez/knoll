package relay

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// adminRelay is a relay with the operator op and a second user u.
func adminRelay(t *testing.T, cfg Config) (*testRelay, model.Session, model.Session) {
	t.Helper()
	cfg.OwnerEmail = "op@example.com"
	tr := newTestRelay(t, cfg)
	op := tr.signup("op@example.com")
	u := tr.signup("user@example.com")
	return tr, op, u
}

// loginWithLink opens a login link of the operator: one session.
func (tr *testRelay) loginWithLink(link string) (model.Session, int) {
	tr.t.Helper()
	var s model.Session
	code := tr.call("POST", "/api/v1/auth/email-link/verify", "", model.EmailLinkVerifyRequest{Token: tokenOf(tr.t, link)}, &s)
	return s, code
}

func (tr *testRelay) adminTeams(token string) []model.AdminTeam {
	tr.t.Helper()
	var ts []model.AdminTeam
	if code := tr.call("GET", "/api/v1/admin/teams", token, nil, &ts); code != 200 {
		tr.t.Fatalf("admin teams = %d", code)
	}
	return ts
}

func (tr *testRelay) adminUserDetail(token, id string) model.AdminUserDetail {
	tr.t.Helper()
	var d model.AdminUserDetail
	if code := tr.call("GET", "/api/v1/admin/users/"+id, token, nil, &d); code != 200 {
		tr.t.Fatalf("admin user %s = %d", id, code)
	}
	return d
}

func TestAdminRoutesNeedTheOperator(t *testing.T) {
	tr, op, u := adminRelay(t, Config{})
	team := tr.firstTeam(op.Token)
	member := tr.join(op.Token, team.ID, "member@example.com", model.RoleManager)
	var scoped model.APIToken
	if code := tr.call("POST", "/api/v1/tokens", op.Token, model.APITokenRequest{Name: "scoped", TeamID: team.ID}, &scoped); code != 201 {
		t.Fatalf("scoped token = %d", code)
	}
	routes := []req{
		{method: "GET", path: "/api/v1/admin/users"},
		{method: "POST", path: "/api/v1/admin/users", in: model.AdminUserCreateRequest{Email: "new@example.com"}},
		{method: "GET", path: "/api/v1/admin/users/" + u.User.ID},
		{method: "PATCH", path: "/api/v1/admin/users/" + u.User.ID, in: model.AdminUserRequest{}},
		{method: "DELETE", path: "/api/v1/admin/users/" + u.User.ID},
		{method: "POST", path: "/api/v1/admin/users/" + u.User.ID + "/reset"},
		{method: "GET", path: "/api/v1/admin/teams"},
		{method: "POST", path: "/api/v1/admin/teams", in: model.AdminTeamCreateRequest{Name: "x", OwnerID: u.User.ID}},
		{method: "PATCH", path: "/api/v1/admin/teams/" + team.ID, in: model.AdminTeamRequest{Name: "x"}},
		{method: "POST", path: "/api/v1/admin/teams/" + team.ID + "/owner", in: model.AdminOwnerRequest{User: u.User.ID}},
		{method: "POST", path: "/api/v1/admin/teams/" + team.ID + "/pairings"},
		{method: "DELETE", path: "/api/v1/admin/teams/" + team.ID},
		{method: "GET", path: "/api/v1/admin/nodes"},
		{method: "DELETE", path: "/api/v1/admin/nodes/" + team.ID + "/n1"},
		{method: "GET", path: "/api/v1/admin/settings"},
		{method: "PATCH", path: "/api/v1/admin/settings", in: map[string]string{"signup": "closed"}},
		{method: "GET", path: "/api/v1/admin/usage"},
		{method: "GET", path: "/api/v1/admin/update"},
		{method: "POST", path: "/api/v1/admin/upgrade", in: model.UpgradeRequest{Confirm: true}},
	}
	for _, who := range []struct{ name, token string }{
		{"user", u.Token}, {"team manager", member.Token}, {"team-scoped token of the operator", scoped.Token},
	} {
		for _, rq := range routes {
			rq.token = who.token
			var eb model.ErrorBody
			if got := tr.do(rq, &eb); got != 403 || eb.Error.Code != model.ErrForbidden {
				t.Errorf("%s: %s %s = %d %q, want 403", who.name, rq.method, rq.path, got, eb.Error.Code)
			}
		}
	}
	// Nothing changed.
	if len(tr.adminTeams(op.Token)) != 2 || tr.rl.signup() != "open" {
		t.Fatal("a refused call changed the relay")
	}
}

func TestAdminCreateUser(t *testing.T) {
	tr, op, u := adminRelay(t, Config{PublicURL: "https://relay.example"})
	opTeam := tr.firstTeam(op.Token)
	var link model.AdminLoginLink
	if code := tr.call("POST", "/api/v1/admin/users", op.Token, model.AdminUserCreateRequest{Email: " New@Example.com", Name: "New"}, &link); code != 201 {
		t.Fatalf("create = %d", code)
	}
	if link.User == nil || link.User.User.Email != "new@example.com" || !link.User.User.EmailVerified || link.User.Teams != 1 ||
		!strings.HasPrefix(link.LoginLink, "https://relay.example/login/email?token=we_") || !link.ExpiresAt.Equal(tr.clock.now().Add(AdminLinkTTL)) {
		t.Fatalf("link = %+v %+v", link, link.User)
	}
	// No password: a login with any password fails like a wrong one.
	for _, pw := range []string{"", "password123"} {
		tr.want(401, model.ErrUnauthorized, req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "new@example.com", Password: pw}})
	}
	s, code := tr.loginWithLink(link.LoginLink)
	if code != 200 || s.User.Email != "new@example.com" {
		t.Fatalf("link login = %d", code)
	}
	if _, code := tr.loginWithLink(link.LoginLink); code != 401 {
		t.Fatalf("second link login = %d", code)
	}
	me := tr.me(s.Token)
	if !me.NoPassword || me.Team == nil || me.Team.Name != "new's team" || me.Team.Role != model.RoleOwner {
		t.Fatalf("me = %+v", me)
	}
	// The first password needs no current one; then the flag goes.
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/password", token: s.Token, in: model.PasswordChangeRequest{New: "firstpassword"}})
	if tr.me(s.Token).NoPassword {
		t.Fatal("no_password after the first password")
	}
	tr.clock.add(time.Minute)
	tr.want(200, "", req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: "new@example.com", Password: "firstpassword"}})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/password", token: s.Token, in: model.PasswordChangeRequest{New: "secondpassword"}})

	// Into a team by slug, with a role.
	if code := tr.call("POST", "/api/v1/admin/users", op.Token, model.AdminUserCreateRequest{Email: "mgr@example.com", Team: opTeam.Slug, Role: model.RoleManager}, &link); code != 201 || link.User.Teams != 1 {
		t.Fatalf("create in team = %d %+v", code, link.User)
	}
	var members []model.Member
	tr.call("GET", "/api/v1/teams/"+opTeam.ID+"/members", op.Token, nil, &members)
	if len(members) != 2 || members[1].User.Email != "mgr@example.com" || members[1].Role != model.RoleManager {
		t.Fatalf("members = %+v", members)
	}

	tests := []struct {
		name   string
		in     model.AdminUserCreateRequest
		status int
		code   string
	}{
		{"bad email", model.AdminUserCreateRequest{Email: "nope"}, 400, model.ErrBadRequest},
		{"bad role", model.AdminUserCreateRequest{Email: "r@example.com", Team: opTeam.ID, Role: "boss"}, 400, model.ErrBadRequest},
		{"unknown team", model.AdminUserCreateRequest{Email: "t@example.com", Team: "nope"}, 404, model.ErrNotFound},
		{"email taken", model.AdminUserCreateRequest{Email: u.User.Email}, 409, model.ErrConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr.want(tt.status, tt.code, req{method: "POST", path: "/api/v1/admin/users", token: op.Token, in: tt.in})
		})
	}
}

func TestAdminUserDetailAndDelete(t *testing.T) {
	tr, op, a := adminRelay(t, Config{})
	aTeam := tr.firstTeam(a.Token)
	var shared model.Team
	if code := tr.call("POST", "/api/v1/teams", a.Token, model.CreateTeamRequest{Name: "Shared"}, &shared); code != 201 {
		t.Fatalf("team = %d", code)
	}
	b := tr.join(a.Token, shared.ID, "b@example.com", model.RoleMember)
	// a is a member of the operator's team too.
	var iv model.Invite
	tr.call("POST", "/api/v1/teams/"+tr.firstTeam(op.Token).ID+"/invites", op.Token, model.InviteRequest{Email: "user@example.com"}, &iv)
	tr.want(200, "", req{method: "POST", path: "/api/v1/invites/" + tokenOf(t, iv.Link) + "/accept", token: a.Token})

	tr.onlineNode(a.Token, aTeam.ID, "n1")
	var created model.Den
	if code := tr.do(req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: a.Token, team: aTeam.ID, in: model.CreateDenRequest{Name: "b1", Kind: model.KindShell}}, &created); code != 201 {
		t.Fatalf("create den = %d", code)
	}

	d := tr.adminUserDetail(op.Token, a.User.Email)
	want := map[string]string{aTeam.Name: model.OnDeleteDelete, "Shared": model.OnDeleteBlocked, "op's team": model.OnDeleteLeave}
	if d.User.ID != a.User.ID || d.NoPassword || d.Dens != 1 || len(d.Teams) != 3 {
		t.Fatalf("detail = %+v", d)
	}
	for _, ut := range d.Teams {
		if want[ut.Name] != ut.OnDelete {
			t.Errorf("team %s: on_delete %s, want %s", ut.Name, ut.OnDelete, want[ut.Name])
		}
		if ut.Name == aTeam.Name && (ut.Nodes != 1 || ut.Dens != 1 || ut.Members != 1 || ut.Role != model.RoleOwner) {
			t.Errorf("own team = %+v", ut)
		}
	}
	tr.want(404, model.ErrNotFound, req{method: "GET", path: "/api/v1/admin/users/nobody", token: op.Token})

	tr.want(400, model.ErrBadRequest, req{method: "DELETE", path: "/api/v1/admin/users/" + op.User.ID, token: op.Token})
	var eb model.ErrorBody
	if code := tr.do(req{method: "DELETE", path: "/api/v1/admin/users/" + a.User.ID, token: op.Token}, &eb); code != 409 || !strings.Contains(eb.Error.Message, "Shared") {
		t.Fatalf("delete last owner = %d %+v", code, eb)
	}
	tr.me(a.Token) // still there

	var at model.AdminTeam
	if code := tr.call("POST", "/api/v1/admin/teams/"+shared.Slug+"/owner", op.Token, model.AdminOwnerRequest{User: "b@example.com"}, &at); code != 200 {
		t.Fatalf("transfer = %d", code)
	}
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/admin/users/" + a.User.ID, token: op.Token})
	tr.want(404, model.ErrNotFound, req{method: "DELETE", path: "/api/v1/admin/users/" + a.User.ID, token: op.Token})
	tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: a.Token})

	// The sole-member team went with its node registration and link; Shared stays with b.
	names := map[string]bool{}
	for _, t := range tr.adminTeams(op.Token) {
		names[t.Name] = true
	}
	if names[aTeam.Name] || !names["Shared"] {
		t.Fatalf("teams after delete = %v", names)
	}
	var nodes []model.NodeSummary
	tr.call("GET", "/api/v1/admin/nodes", op.Token, nil, &nodes)
	if len(nodes) != 0 {
		t.Fatalf("nodes after delete = %+v", nodes)
	}
	if bt := tr.me(b.Token).Teams; len(bt) != 1 || bt[0].Role != model.RoleOwner {
		t.Fatalf("b teams = %+v", bt)
	}
	var creators int
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM den_meta WHERE creator_id = ?`, a.User.ID).Scan(&creators)
	if creators != 0 {
		t.Fatalf("%d dens still name the deleted user", creators)
	}
}

func TestAdminDeleteUserWithSubscription(t *testing.T) {
	st := newStripeStub(t)
	tr, op, a := adminRelay(t, Config{Plans: true, PublicURL: "https://relay.example",
		StripeSecretKey: "sk_test_x", StripeWebhookSecret: "whsec_x", StripePriceID: "price_x", StripeAPIBase: st.srv.URL})
	team := tr.firstTeam(a.Token)
	if err := (billingStore{tr.rl.store}).SetTeamBilling(context.Background(), team.ID, 1, "active", "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	tr.want(409, model.ErrConflict, req{method: "DELETE", path: "/api/v1/admin/users/" + a.User.ID, token: op.Token})
	tr.want(409, model.ErrConflict, req{method: "DELETE", path: "/api/v1/admin/teams/" + team.ID, token: op.Token})
	tr.me(a.Token)
}

func TestAdminResetUser(t *testing.T) {
	tr, op, a := adminRelay(t, Config{})
	if tr.me(a.Token).User.EmailVerified {
		t.Fatal("signup is verified")
	}
	var other model.Session
	tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: a.User.Email, Password: "password123"}, &other)

	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/users/" + op.User.ID + "/reset", token: op.Token})
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/admin/users/nobody/reset", token: op.Token})
	var first, second model.AdminLoginLink
	if code := tr.call("POST", "/api/v1/admin/users/"+a.User.ID+"/reset", op.Token, nil, &first); code != 200 || first.User == nil || first.User.User.ID != a.User.ID {
		t.Fatalf("reset = %d %+v", code, first)
	}
	for _, s := range []model.Session{a, other} {
		tr.want(401, "", req{method: "GET", path: "/api/v1/me", token: s.Token})
	}
	tr.want(401, model.ErrUnauthorized, req{method: "POST", path: "/api/v1/auth/login", in: model.Credentials{Email: a.User.Email, Password: "password123"}})
	if !tr.adminUserDetail(op.Token, a.User.ID).NoPassword {
		t.Fatal("detail: password after reset")
	}
	// A second reset voids the first link.
	tr.call("POST", "/api/v1/admin/users/"+a.User.Email+"/reset", op.Token, nil, &second)
	if _, code := tr.loginWithLink(first.LoginLink); code != 401 {
		t.Fatalf("old link = %d", code)
	}
	s, code := tr.loginWithLink(second.LoginLink)
	if code != 200 {
		t.Fatalf("new link = %d", code)
	}
	if _, code := tr.loginWithLink(second.LoginLink); code != 401 {
		t.Fatalf("new link twice = %d", code)
	}
	me := tr.me(s.Token)
	if !me.NoPassword || !me.User.EmailVerified {
		t.Fatalf("me after link = %+v %+v", me.NoPassword, me.User)
	}
	tr.want(204, "", req{method: "POST", path: "/api/v1/auth/password", token: s.Token, in: model.PasswordChangeRequest{Current: "anything", New: "newpassword1"}})
}

func TestAdminTeamRenameTransferDelete(t *testing.T) {
	tr, op, a := adminRelay(t, Config{})
	team := tr.firstTeam(a.Token)
	co := tr.join(a.Token, team.ID, "co@example.com", model.RoleOwner)
	m := tr.join(a.Token, team.ID, "m@example.com", model.RoleMember)
	d := tr.signup("d@example.com")

	var at model.AdminTeam
	if code := tr.call("PATCH", "/api/v1/admin/teams/"+team.Slug, op.Token, model.AdminTeamRequest{Name: " Renamed "}, &at); code != 200 || at.Name != "Renamed" || len(at.Owners) != 2 {
		t.Fatalf("rename = %d %+v", code, at)
	}
	tr.want(400, model.ErrBadRequest, req{method: "PATCH", path: "/api/v1/admin/teams/" + team.ID, token: op.Token, in: model.AdminTeamRequest{Name: " "}})
	tr.want(404, model.ErrNotFound, req{method: "PATCH", path: "/api/v1/admin/teams/nope", token: op.Token, in: model.AdminTeamRequest{Name: "x"}})

	roles := func() map[string]model.Role {
		var ms []model.Member
		tr.call("GET", "/api/v1/teams/"+team.ID+"/members", co.Token, nil, &ms)
		out := map[string]model.Role{}
		for _, x := range ms {
			out[x.User.Email] = x.Role
		}
		return out
	}

	// A member becomes the owner; both owners become managers.
	if code := tr.call("POST", "/api/v1/admin/teams/"+team.ID+"/owner", op.Token, model.AdminOwnerRequest{User: m.User.ID}, &at); code != 200 ||
		len(at.Owners) != 1 || at.Owners[0].ID != m.User.ID {
		t.Fatalf("transfer = %d %+v", code, at)
	}
	got := roles()
	if got["m@example.com"] != model.RoleOwner || got["user@example.com"] != model.RoleManager || got["co@example.com"] != model.RoleManager {
		t.Fatalf("roles = %v", got)
	}
	// A non-member joins as the owner.
	if code := tr.call("POST", "/api/v1/admin/teams/"+team.ID+"/owner", op.Token, model.AdminOwnerRequest{User: "D@example.com"}, &at); code != 200 || at.Owners[0].ID != d.User.ID || at.Usage.Members != 4 {
		t.Fatalf("transfer to non-member = %d %+v", code, at)
	}
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/admin/teams/" + team.ID + "/owner", token: op.Token, in: model.AdminOwnerRequest{User: "ghost@example.com"}})
	yes := true
	tr.call("PATCH", "/api/v1/admin/users/"+co.User.ID, op.Token, model.AdminUserRequest{Disabled: &yes}, nil)
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/teams/" + team.ID + "/owner", token: op.Token, in: model.AdminOwnerRequest{User: co.User.ID}})

	tr.onlineNode(d.Token, team.ID, "n1")
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/admin/teams/" + team.Slug, token: op.Token})
	tr.want(404, model.ErrNotFound, req{method: "DELETE", path: "/api/v1/admin/teams/" + team.ID, token: op.Token})
	if len(tr.adminTeams(op.Token)) != 2 { // the own teams of op and d
		t.Fatalf("teams = %+v", tr.adminTeams(op.Token))
	}
	waitFor(t, "the links of the deleted team to close", func() bool { return len(tr.rl.teamLinks(team.ID)) == 0 })
}

func TestAdminNodeUnlink(t *testing.T) {
	tr, op, a := adminRelay(t, Config{})
	team := tr.firstTeam(a.Token)
	reg, code := tr.register(a.Token, team.ID, model.RegisterNodeRequest{NodeID: "n1", Name: "n1"})
	if code != 200 {
		t.Fatalf("register = %d", code)
	}
	connectNode(t, tr.srv.URL, reg.NodeToken, newFakeNode("n1").handler())
	tr.waitOnline(a.Token, team.ID, "n1", true)

	tr.want(404, model.ErrNotFound, req{method: "DELETE", path: "/api/v1/admin/nodes/" + team.ID + "/nope", token: op.Token})
	tr.want(404, model.ErrNotFound, req{method: "DELETE", path: "/api/v1/admin/nodes/nope/n1", token: op.Token})
	tr.want(204, "", req{method: "DELETE", path: "/api/v1/admin/nodes/" + team.Slug + "/n1", token: op.Token})
	if ns := tr.nodes(a.Token, team.ID); len(ns) != 0 {
		t.Fatalf("nodes = %+v", ns)
	}
	waitFor(t, "the tunnel to close", func() bool { return len(tr.rl.teamLinks(team.ID)) == 0 })
	// The node token stops working.
	tr.want(401, "", req{method: "DELETE", path: "/api/v1/nodes/n1", token: reg.NodeToken})
}

func TestAdminSignupSetting(t *testing.T) {
	home := t.TempDir()
	cfg := Config{Home: home, Signup: "closed", OwnerEmail: "op@example.com", PublicURL: "https://relay.example"}
	tr := newTestRelay(t, cfg)
	op := tr.signup("op@example.com")
	info := func(tr *testRelay) string {
		var i model.RelayInfo
		tr.call("GET", "/api/v1/relay/info", "", nil, &i)
		return i.Signup
	}
	var s model.AdminSettings
	if code := tr.call("GET", "/api/v1/admin/settings", op.Token, nil, &s); code != 200 ||
		s != (model.AdminSettings{Signup: "closed", SignupFlag: "closed", PublicURL: "https://relay.example", OwnerEmail: "op@example.com"}) {
		t.Fatalf("settings = %d %+v", code, s)
	}
	open := "open"
	if code := tr.call("PATCH", "/api/v1/admin/settings", op.Token, model.AdminSettingsRequest{Signup: &open}, &s); code != 200 || s.Signup != "open" || !s.SignupStored || s.SignupFlag != "closed" {
		t.Fatalf("patch = %d %+v", code, s)
	}
	if info(tr) != "open" {
		t.Fatal("info does not show the stored mode")
	}
	tr.signup("x@example.com")

	// The stored value survives a restart; the flag still says closed.
	tr.rl.Close()
	tr = newTestRelay(t, cfg)
	if info(tr) != "open" {
		t.Fatal("stored mode lost on restart")
	}
	tr.signup("y@example.com")
	op = tr.signup2("op@example.com")

	bad := "sometimes"
	tr.want(400, model.ErrBadRequest, req{method: "PATCH", path: "/api/v1/admin/settings", token: op.Token, in: model.AdminSettingsRequest{Signup: &bad}})
	empty := ""
	if code := tr.call("PATCH", "/api/v1/admin/settings", op.Token, model.AdminSettingsRequest{Signup: &empty}, &s); code != 200 || s.Signup != "closed" || s.SignupStored {
		t.Fatalf("back to the flag = %d %+v", code, s)
	}
	if info(tr) != "closed" {
		t.Fatal("info after clear")
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "z@example.com", Password: "password123"}})
}

// signup2 signs in an existing user with the test password.
func (tr *testRelay) signup2(email string) model.Session {
	tr.t.Helper()
	var s model.Session
	if code := tr.call("POST", "/api/v1/auth/login", "", model.Credentials{Email: email, Password: "password123"}, &s); code != 200 {
		tr.t.Fatalf("login %s = %d", email, code)
	}
	return s
}

func TestMigrateFromV3AddsRelaySettings(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	a := tr.signup("a@example.com")
	tr.rl.Close()
	// Make it a schema 3 database again.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE den_secrets`, `DROP TABLE secret_audit`, `DROP TABLE secret_versions`, `DROP TABLE secrets`, `DROP TABLE relay_settings`, `PRAGMA user_version = 3`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	tr = newTestRelay(t, Config{Home: home})
	var version, tables int
	tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('relay_settings', 'secrets')`).Scan(&tables)
	if version != schemaVersion || tables != 2 {
		t.Fatalf("version %d, relay_settings %d", version, tables)
	}
	if tr.me(a.Token).User.ID != a.User.ID {
		t.Fatal("session lost")
	}
	if err := tr.rl.store.setSetting(context.Background(), settingSignup, "invite"); err != nil {
		t.Fatal(err)
	}
	// Running the step again is safe.
	if _, err := tr.rl.store.db.Exec(schemaV5); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateFromV4AddsRelaySettings(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	a := tr.signup("a@example.com")
	tr.rl.Close()
	// Make it a schema 4 database (secrets, no relay_settings) again.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE relay_settings`, `PRAGMA user_version = 4`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	tr = newTestRelay(t, Config{Home: home})
	var version, tables int
	tr.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	tr.rl.store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'relay_settings'`).Scan(&tables)
	if version != schemaVersion || tables != 1 {
		t.Fatalf("version %d, relay_settings %d", version, tables)
	}
	if tr.me(a.Token).User.ID != a.User.ID {
		t.Fatal("session lost")
	}
	if err := tr.rl.store.setSetting(context.Background(), settingSignup, "invite"); err != nil {
		t.Fatal(err)
	}
	// Running the step again is safe.
	if _, err := tr.rl.store.db.Exec(schemaV5); err != nil {
		t.Fatal(err)
	}
}

func TestAdminTeamCreate(t *testing.T) {
	// Plans on with 1 free team: u already owns its own team, so u cannot
	// make one more, but the operator can make one for u.
	tr, op, u := adminRelay(t, Config{Plans: true, FreeTeamsPerUser: 1})
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: "/api/v1/teams", token: u.Token, in: model.CreateTeamRequest{Name: "More"}})

	var at model.AdminTeam
	if code := tr.call("POST", "/api/v1/admin/teams", op.Token, model.AdminTeamCreateRequest{Name: " Data Lab ", OwnerID: "USER@example.com"}, &at); code != 201 ||
		at.Name != "Data Lab" || at.Slug != "data-lab" || len(at.Owners) != 1 || at.Owners[0].ID != u.User.ID || at.Usage.Members != 1 {
		t.Fatalf("create for u = %d %+v", code, at)
	}
	var ts []model.Team
	tr.call("GET", "/api/v1/teams", u.Token, nil, &ts)
	if !slices.ContainsFunc(ts, func(x model.Team) bool { return x.ID == at.ID && x.Role == model.RoleOwner }) {
		t.Fatalf("u teams = %+v", ts)
	}
	entries, err := tr.rl.store.auditEntries(context.Background(), auditFilter{TeamID: at.ID, Limit: 10})
	if err != nil || len(entries) != 1 || entries[0].Action != model.AuditTeamCreate || entries[0].User == nil || entries[0].User.ID != op.User.ID ||
		!strings.Contains(entries[0].Detail, "owner user@example.com") {
		t.Fatalf("audit = %+v %v", entries, err)
	}

	// No owner: the operator owns it. The slug is given.
	if code := tr.call("POST", "/api/v1/admin/teams", op.Token, model.AdminTeamCreateRequest{Name: "Ops", Slug: "ops-x"}, &at); code != 201 ||
		at.Slug != "ops-x" || at.Owners[0].ID != op.User.ID {
		t.Fatalf("create for op = %d %+v", code, at)
	}
	var eb model.ErrorBody
	if code := tr.call("POST", "/api/v1/admin/teams", op.Token, model.AdminTeamCreateRequest{Name: "Other", Slug: "ops-x", OwnerID: u.User.ID}, &eb); code != 409 ||
		eb.Error.Message != "the slug ops-x is taken: choose another one" {
		t.Fatalf("duplicate slug = %d %+v", code, eb)
	}
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/teams", token: op.Token, in: model.AdminTeamCreateRequest{Name: " "}})
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/teams", token: op.Token, in: model.AdminTeamCreateRequest{Name: "x", Slug: "Bad Slug"}})
	tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/admin/teams", token: op.Token, in: model.AdminTeamCreateRequest{Name: "x", OwnerID: "ghost@example.com"}})
	yes := true
	tr.call("PATCH", "/api/v1/admin/users/"+u.User.ID, op.Token, model.AdminUserRequest{Disabled: &yes}, nil)
	tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/teams", token: op.Token, in: model.AdminTeamCreateRequest{Name: "x", OwnerID: u.User.ID}})
	if n := len(tr.adminTeams(op.Token)); n != 4 {
		t.Fatalf("teams = %d, want 4", n)
	}
}

func TestTeamCreateWritesAudit(t *testing.T) {
	tr, _, u := adminRelay(t, Config{})
	var team model.Team
	if code := tr.call("POST", "/api/v1/teams", u.Token, model.CreateTeamRequest{Name: "Mine"}, &team); code != 201 {
		t.Fatalf("create = %d", code)
	}
	entries, err := tr.rl.store.auditEntries(context.Background(), auditFilter{TeamID: team.ID, Limit: 10})
	if err != nil || len(entries) != 1 || entries[0].Action != model.AuditTeamCreate || entries[0].User.ID != u.User.ID ||
		!strings.Contains(entries[0].Detail, "owner user@example.com") {
		t.Fatalf("audit = %+v %v", entries, err)
	}
}
