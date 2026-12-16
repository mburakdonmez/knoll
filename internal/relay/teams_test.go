package relay

import (
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestRolesAndOwnerProtection(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	tp := "/api/v1/teams/" + team.ID
	m := tr.join(o.Token, team.ID, "mgr@example.com", model.RoleManager)
	mem := tr.join(o.Token, team.ID, "mem@example.com", model.RoleMember)
	v := tr.join(o.Token, team.ID, "view@example.com", model.RoleViewer)

	// Invited users get no team of their own and are verified by the invite.
	me := tr.me(mem.Token)
	if len(me.Teams) != 1 || me.Team.ID != team.ID || me.Team.Role != model.RoleMember || !me.User.EmailVerified {
		t.Fatalf("member me = %+v", me)
	}

	// Team by slug.
	tr.want(200, "", req{method: "GET", path: "/api/v1/teams/" + team.Slug, token: v.Token})

	// Viewers see names only.
	var ms []model.Member
	tr.call("GET", tp+"/members", v.Token, nil, &ms)
	if len(ms) != 4 || ms[0].User.Email != "" || ms[0].User.Name != "owner" {
		t.Fatalf("viewer members = %+v", ms)
	}
	tr.call("GET", tp+"/members", mem.Token, nil, &ms)
	if ms[0].User.Email != "owner@example.com" {
		t.Fatalf("member members = %+v", ms)
	}

	name := "Renamed"
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: tp, token: mem.Token, in: model.UpdateTeamRequest{Name: &name}})
	var got model.Team
	if code := tr.call("PATCH", tp, m.Token, model.UpdateTeamRequest{Name: &name, Settings: &model.TeamSettings{MemberDenActions: []string{"view", "use"}}}, &got); code != 200 ||
		got.Name != name || len(got.Settings.MemberDenActions) != 2 || len(got.Settings.MemberNodeActions) != 2 {
		t.Fatalf("manager patch = %d %+v", code, got)
	}
	tr.want(400, "", req{method: "PATCH", path: tp, token: m.Token, in: model.UpdateTeamRequest{Settings: &model.TeamSettings{MemberNodeActions: []string{"use"}}}})

	// Owner-only: owner changes, billing, team deletion.
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: tp + "/members/" + mem.User.ID, token: m.Token, in: model.UpdateMemberRequest{Role: model.RoleOwner}})
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: tp + "/members/" + o.User.ID, token: m.Token, in: model.UpdateMemberRequest{Role: model.RoleMember}})
	tr.want(403, model.ErrForbidden, req{method: "DELETE", path: tp + "/members/" + o.User.ID, token: m.Token})
	tr.want(403, model.ErrForbidden, req{method: "DELETE", path: tp, token: m.Token})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: tp + "/billing/checkout", token: m.Token, in: model.CheckoutRequest{Seats: 1}})
	tr.want(403, model.ErrForbidden, req{method: "POST", path: tp + "/invites", token: m.Token, in: model.InviteRequest{Email: "x@example.com", Role: model.RoleOwner}})
	// Managers manage members below owner.
	var mm model.Member
	if code := tr.call("PATCH", tp+"/members/"+mem.User.ID, m.Token, model.UpdateMemberRequest{Role: model.RoleViewer}, &mm); code != 200 || mm.Role != model.RoleViewer {
		t.Fatalf("manager demotes member = %d %+v", code, mm)
	}
	tr.want(403, model.ErrForbidden, req{method: "PATCH", path: tp + "/members/" + v.User.ID, token: mem.Token, in: model.UpdateMemberRequest{Role: model.RoleMember}})

	// The last owner can neither step down nor leave.
	tr.want(409, model.ErrConflict, req{method: "PATCH", path: tp + "/members/" + o.User.ID, token: o.Token, in: model.UpdateMemberRequest{Role: model.RoleManager}})
	tr.want(409, model.ErrConflict, req{method: "DELETE", path: tp + "/members/" + o.User.ID, token: o.Token})
	tr.want(200, "", req{method: "PATCH", path: tp + "/members/" + m.User.ID, token: o.Token, in: model.UpdateMemberRequest{Role: model.RoleOwner}})
	tr.want(204, "", req{method: "DELETE", path: tp + "/members/" + o.User.ID, token: o.Token})
	tr.want(404, "", req{method: "GET", path: tp, token: o.Token})

	// Members may leave by themselves; viewers cannot remove others.
	tr.want(403, model.ErrForbidden, req{method: "DELETE", path: tp + "/members/" + v.User.ID, token: mem.Token})
	tr.want(204, "", req{method: "DELETE", path: tp + "/members/" + v.User.ID, token: v.Token})

	tr.want(204, "", req{method: "DELETE", path: tp, token: m.Token})
	tr.want(404, "", req{method: "GET", path: tp, token: m.Token})
}

func TestInvites(t *testing.T) {
	mb := &mailbox{}
	tr := newTestRelay(t, Config{Mail: mb, PublicURL: "https://relay.example"})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	tp := "/api/v1/teams/" + team.ID
	var iv model.Invite
	if code := tr.call("POST", tp+"/invites", o.Token, model.InviteRequest{Email: "Bob@Example.com"}, &iv); code != 201 ||
		!iv.Emailed || iv.Role != model.RoleMember || !iv.ExpiresAt.Equal(tr.clock.now().Add(InviteTTL)) {
		t.Fatalf("invite = %d %+v", code, iv)
	}
	link := mb.waitLink(t, 1)
	if link != iv.Link || !strings.HasPrefix(link, "https://relay.example/invite?token=wi_") {
		t.Fatalf("mail link %q, invite link %q", link, iv.Link)
	}
	// With a mail service the link is shown once, not in lists.
	var list []model.Invite
	tr.call("GET", tp+"/invites", o.Token, nil, &list)
	if len(list) != 1 || list[0].Link != "" {
		t.Fatalf("invites = %+v", list)
	}
	tok := tokenOf(t, link)
	var info model.InviteInfo
	if code := tr.call("GET", "/api/v1/invites/"+tok, "", nil, &info); code != 200 || info.Email != "bob@example.com" || info.HasUser || info.TeamName != team.Name {
		t.Fatalf("invite info = %d %+v", code, info)
	}
	// Another email cannot use it.
	tr.want(403, "", req{method: "POST", path: "/api/v1/auth/signup", in: model.Credentials{Email: "eve@example.com", Password: "password123", Invite: tok}})
	// An existing user accepts while signed in.
	bob := tr.signup("bob@example.com")
	other := tr.signup("carol@example.com")
	tr.want(403, "", req{method: "POST", path: "/api/v1/invites/" + tok + "/accept", token: other.Token})
	var joined model.Team
	if code := tr.call("POST", "/api/v1/invites/"+tok+"/accept", bob.Token, nil, &joined); code != 200 || joined.ID != team.ID || joined.Role != model.RoleMember {
		t.Fatalf("accept = %d %+v", code, joined)
	}
	tr.want(404, "", req{method: "POST", path: "/api/v1/invites/" + tok + "/accept", token: bob.Token})
	tr.want(404, "", req{method: "GET", path: "/api/v1/invites/" + tok})
	tr.want(409, model.ErrConflict, req{method: "POST", path: tp + "/invites", token: o.Token, in: model.InviteRequest{Email: "bob@example.com"}})

	// Expired and revoked invites do not work.
	tr.call("POST", tp+"/invites", o.Token, model.InviteRequest{Email: "late@example.com"}, &iv)
	tr.clock.add(InviteTTL)
	tr.want(404, "", req{method: "GET", path: "/api/v1/invites/" + tokenOf(t, iv.Link)})
	tr.call("POST", tp+"/invites", o.Token, model.InviteRequest{Email: "gone@example.com"}, &iv)
	tr.want(204, "", req{method: "DELETE", path: tp + "/invites/" + iv.ID, token: o.Token})
	tr.want(404, "", req{method: "GET", path: "/api/v1/invites/" + tokenOf(t, iv.Link)})
	tr.want(403, model.ErrForbidden, req{method: "GET", path: tp + "/invites", token: bob.Token})
}

func TestInvitesCountTowardMemberLimit(t *testing.T) {
	tr := newTestRelay(t, Config{Plans: true}) // free: 2 members
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	tp := "/api/v1/teams/" + team.ID
	var iv model.Invite
	tr.want(201, "", req{method: "POST", path: tp + "/invites", token: o.Token, in: model.InviteRequest{Email: "a@example.com"}})
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: tp + "/invites", token: o.Token, in: model.InviteRequest{Email: "b@example.com"}})
	// Re-inviting the same email replaces the pending invite, so it fits.
	if code := tr.call("POST", tp+"/invites", o.Token, model.InviteRequest{Email: "a@example.com"}, &iv); code != 201 {
		t.Fatalf("re-invite = %d", code)
	}
	if u := tr.firstTeam(o.Token).Usage; u.Members != 2 {
		t.Fatalf("usage = %+v", u)
	}
	// An expired invite frees its seat.
	tr.clock.add(InviteTTL)
	tr.want(201, "", req{method: "POST", path: tp + "/invites", token: o.Token, in: model.InviteRequest{Email: "b@example.com"}})
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: tp + "/invites", token: o.Token, in: model.InviteRequest{Email: "c@example.com"}})
}

func TestGroupsAndRulesValidation(t *testing.T) {
	tr := newTestRelay(t, Config{})
	o := tr.signup("owner@example.com")
	team := tr.firstTeam(o.Token)
	tp := "/api/v1/teams/" + team.ID
	mem := tr.join(o.Token, team.ID, "mem@example.com", model.RoleMember)
	v := tr.join(o.Token, team.ID, "view@example.com", model.RoleViewer)
	outsider := tr.signup("out@example.com")

	var g model.Group
	members := []string{mem.User.ID}
	if code := tr.call("POST", tp+"/groups", o.Token, model.GroupRequest{Name: "contractors", Members: &members}, &g); code != 201 || len(g.Members) != 1 {
		t.Fatalf("group = %d %+v", code, g)
	}
	tr.want(409, model.ErrConflict, req{method: "POST", path: tp + "/groups", token: o.Token, in: model.GroupRequest{Name: "contractors"}})
	bad := []string{outsider.User.ID}
	tr.want(400, "", req{method: "PATCH", path: tp + "/groups/" + g.ID, token: o.Token, in: model.GroupRequest{Members: &bad}})
	tr.want(403, model.ErrForbidden, req{method: "GET", path: tp + "/groups", token: mem.Token})
	var ms []model.Member
	tr.call("GET", tp+"/members", o.Token, nil, &ms)
	if ms[1].User.ID != mem.User.ID || len(ms[1].Groups) != 1 || ms[1].Groups[0] != g.ID {
		t.Fatalf("members = %+v", ms)
	}

	var rule model.Rule
	in := model.RuleRequest{Subject: "group:" + g.ID, Resource: "den-tag:secret", Actions: []string{"use"}, Effect: "deny"}
	if code := tr.call("POST", tp+"/rules", o.Token, in, &rule); code != 201 || rule.CreatedBy != o.User.ID {
		t.Fatalf("rule = %d %+v", code, rule)
	}
	for _, bad := range []model.RuleRequest{
		{Subject: "group:nope", Resource: "nodes:*", Actions: []string{"view"}, Effect: "deny"},
		{Subject: "user:" + outsider.User.ID, Resource: "nodes:*", Actions: []string{"view"}, Effect: "deny"},
		{Subject: "everyone", Resource: "node-tag:x", Actions: []string{"use"}, Effect: "allow"},
		{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view"}, Effect: "maybe"},
	} {
		tr.want(400, "", req{method: "POST", path: tp + "/rules", token: o.Token, in: bad})
	}
	tr.want(403, model.ErrForbidden, req{method: "POST", path: tp + "/rules", token: mem.Token, in: in})
	var rules []model.Rule
	if code := tr.call("GET", tp+"/rules", mem.Token, nil, &rules); code != 200 || len(rules) != 1 {
		t.Fatalf("member rules = %d %+v", code, rules)
	}
	tr.want(403, model.ErrForbidden, req{method: "GET", path: tp + "/rules", token: v.Token})
	in.Actions = []string{"use", "delete"}
	if code := tr.call("PUT", tp+"/rules/"+rule.ID, o.Token, in, &rule); code != 200 || len(rule.Actions) != 2 {
		t.Fatalf("replace = %d %+v", code, rule)
	}
	tr.want(204, "", req{method: "DELETE", path: tp + "/rules/" + rule.ID, token: o.Token})
	tr.want(404, "", req{method: "DELETE", path: tp + "/rules/" + rule.ID, token: o.Token})
	tr.want(204, "", req{method: "DELETE", path: tp + "/groups/" + g.ID, token: o.Token})

	// Leaving a team drops the member's groups there.
	tr.call("POST", tp+"/groups", o.Token, model.GroupRequest{Name: "again", Members: &members}, &g)
	tr.want(204, "", req{method: "DELETE", path: tp + "/members/" + mem.User.ID, token: mem.Token})
	tr.call("GET", tp+"/groups/", o.Token, nil, nil)
	var gs []model.Group
	tr.call("GET", tp+"/groups", o.Token, nil, &gs)
	if len(gs) != 1 || len(gs[0].Members) != 0 {
		t.Fatalf("groups after leave = %+v", gs)
	}
}

func TestTeamsAndFreeTeamLimit(t *testing.T) {
	tr := newTestRelay(t, Config{Plans: true})
	a := tr.signup("a@example.com")
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: "/api/v1/teams", token: a.Token, in: model.CreateTeamRequest{Name: "Two"}})
	// A paid team does not count toward the free team limit.
	team := tr.firstTeam(a.Token)
	if err := (billingStore{tr.rl.store}).SetTeamBilling(t.Context(), team.ID, 1, "active", "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	var two model.Team
	if code := tr.call("POST", "/api/v1/teams", a.Token, model.CreateTeamRequest{Name: "Two", Slug: "two"}, &two); code != 201 || two.Slug != "two" || two.Plan.Name != "free" {
		t.Fatalf("second team = %d %+v", code, two)
	}
	tr.want(403, model.ErrQuotaExceeded, req{method: "POST", path: "/api/v1/teams", token: a.Token, in: model.CreateTeamRequest{Name: "Three"}})

	off := newTestRelay(t, Config{})
	b := off.signup("b@example.com")
	off.want(201, "", req{method: "POST", path: "/api/v1/teams", token: b.Token, in: model.CreateTeamRequest{Name: "Two", Slug: "dup"}})
	off.want(409, model.ErrConflict, req{method: "POST", path: "/api/v1/teams", token: b.Token, in: model.CreateTeamRequest{Name: "Three", Slug: "dup"}})
	off.want(400, "", req{method: "POST", path: "/api/v1/teams", token: b.Token, in: model.CreateTeamRequest{Name: "Bad", Slug: "Bad Slug"}})
	var teams []model.Team
	off.call("GET", "/api/v1/teams", b.Token, nil, &teams)
	if len(teams) != 2 || teams[0].Name != "b's team" {
		t.Fatalf("teams = %+v", teams)
	}
	_ = time.Second
}
