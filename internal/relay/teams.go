package relay

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/billing"
	"github.com/mburakdonmez/knoll/internal/mailer"
	"github.com/mburakdonmez/knoll/internal/model"
)

func settingsOrDefault(s model.TeamSettings) model.TeamSettings {
	def := authz.DefaultSettings()
	if s.MemberNodeActions == nil {
		s.MemberNodeActions = def.MemberNodeActions
	}
	if s.MemberDenActions == nil {
		s.MemberDenActions = def.MemberDenActions
	}
	if s.MemberSecretActions == nil {
		s.MemberSecretActions = def.MemberSecretActions
	}
	return s
}

func validRole(r model.Role) bool {
	switch r {
	case model.RoleOwner, model.RoleManager, model.RoleMember, model.RoleViewer:
		return true
	}
	return false
}

func validName(name string, max int) (string, bool) {
	name = strings.TrimSpace(name)
	return name, name != "" && len(name) <= max && !strings.ContainsAny(name, "\r\n")
}

func (rl *Relay) handleTeams(w http.ResponseWriter, r *http.Request, c *caller) {
	ms, err := rl.store.userTeams(r.Context(), c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.Team{}
	for _, m := range ms {
		if c.tokenTeam != "" && m.Team.ID != c.tokenTeam {
			continue
		}
		t, err := rl.teamView(r.Context(), m.Team, m.Role)
		if err != nil {
			rl.internal(w, err)
			return
		}
		out = append(out, t)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleTeamCreate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.CreateTeamRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	name, ok := validTeamInput(w, req.Name, req.Slug)
	if !ok {
		return
	}
	maxOwned := 0
	if rl.cfg.Plans {
		maxOwned = rl.cfg.FreeTeamsPerUser
	}
	var t teamRow
	err := rl.store.inTx(r.Context(), func(tx *sql.Tx) error {
		var err error
		t, err = rl.store.createTeam(r.Context(), tx, c.user.ID, name, req.Slug, maxOwned, func(t teamRow) bool { return rl.effectivePaidSeats(t) > 0 })
		return err
	})
	if errors.Is(err, errQuota) {
		writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "you own as many free teams as this relay allows; upgrade a team to create another")
		return
	}
	if err != nil {
		rl.fail(w, err, "")
		return
	}
	rl.auditTeamCreate(r, c, t, c.user)
	if err := rl.bindLocal(rl.ctx); err != nil {
		rl.log.Warn("attach host node", "err", err)
	}
	view, err := rl.teamView(r.Context(), t, model.RoleOwner)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

// validTeamInput checks the name and the optional slug of a new team, and
// answers 400 when one is not valid.
func validTeamInput(w http.ResponseWriter, rawName, slug string) (string, bool) {
	name, ok := validName(rawName, 100)
	if !ok {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have 1-100 characters")
		return "", false
	}
	if slug != "" && !slugRE.MatchString(slug) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "slug must be 1-40 characters of a-z, 0-9 and -, starting with a letter or digit")
		return "", false
	}
	return name, true
}

// auditTeamCreate writes team_create: who made the team, and its owner.
func (rl *Relay) auditTeamCreate(r *http.Request, c *caller, t teamRow, owner userRow) {
	rl.audit(r.Context(), auditRow{TeamID: t.ID, Action: model.AuditTeamCreate, UserID: c.user.ID, UserEmail: c.user.Email,
		From: clientIP(r), Detail: fmt.Sprintf("team %s (%s), owner %s", t.Name, t.Slug, owner.Email)})
}

func (rl *Relay) handleTeamGet(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	view, err := rl.teamView(r.Context(), tc.Team, tc.Role)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func validSettings(s model.TeamSettings) string {
	for _, a := range s.MemberNodeActions {
		if !slices.Contains(authz.ActionsFor(authz.KindNode), a) {
			return "member_node_actions: " + a + " is not a node action"
		}
	}
	for _, a := range s.MemberDenActions {
		if !slices.Contains(authz.ActionsFor(authz.KindDen), a) {
			return "member_den_actions: " + a + " is not a den action"
		}
	}
	for _, a := range s.MemberSecretActions {
		if !slices.Contains(authz.ActionsFor(authz.KindSecret), a) {
			return "member_secret_actions: " + a + " is not a secret action"
		}
	}
	return ""
}

func (rl *Relay) handleTeamPatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.UpdateTeamRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name != nil {
		name, ok := validName(*req.Name, 100)
		if !ok {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have 1-100 characters")
			return
		}
		req.Name = &name
		tc.Team.Name = name
	}
	if req.Settings != nil {
		s := settingsOrDefault(*req.Settings)
		if msg := validSettings(s); msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		req.Settings = &s
		tc.Team.Settings = s
	}
	if err := rl.store.updateTeam(r.Context(), tc.Team.ID, req.Name, req.Settings); err != nil {
		rl.internal(w, err)
		return
	}
	rl.handleTeamGet(w, r, tc)
}

func (rl *Relay) handleTeamDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if err := rl.deleteTeam(r.Context(), tc.Team, tc.user.ID); err != nil {
		rl.fail(w, err, "no such team")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errSubscription = errors.New("cancel the team's subscription first (billing portal)")

// hasSubscription reports whether a team delete must wait for the
// subscription of the team to end.
func (rl *Relay) hasSubscription(t teamRow) bool {
	return rl.billing != nil && (t.BillingStatus == billing.StatusActive || t.BillingStatus == billing.StatusPastDue)
}

// deleteTeam deletes a team: its links close and its node registrations,
// members, groups, rules and invites go.
func (rl *Relay) deleteTeam(ctx context.Context, t teamRow, by string) error {
	if rl.hasSubscription(t) {
		return errSubscription
	}
	rl.closeTeamLinks(t.ID)
	if err := rl.store.deleteTeam(ctx, t.ID); err != nil {
		return err
	}
	rl.dropEntrancesOf(func(e entranceRow) bool { return e.TeamID == t.ID })
	rl.log.Info("team deleted", "team", t.ID, "by", by)
	return nil
}

// closeTeamLinks closes the live links of a team.
func (rl *Relay) closeTeamLinks(teamID string) {
	for _, l := range rl.teamLinks(teamID) {
		rl.closeRegistration(l.key)
	}
}

// Members

func (rl *Relay) handleMembers(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	ms, err := rl.store.members(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if tc.Role == model.RoleViewer {
		for i := range ms {
			u := ms[i].User
			name := u.Name
			if name == "" {
				name, _, _ = strings.Cut(u.Email, "@")
			}
			ms[i].User = model.User{ID: u.ID, Name: name}
			ms[i].Groups = []string{}
		}
	}
	writeJSON(w, http.StatusOK, ms)
}

func (rl *Relay) member(ctx context.Context, teamID, userID string) (model.Member, error) {
	ms, err := rl.store.members(ctx, teamID)
	if err != nil {
		return model.Member{}, err
	}
	for _, m := range ms {
		if m.User.ID == userID {
			return m, nil
		}
	}
	return model.Member{}, errNotFound
}

func (rl *Relay) handleMemberPatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.UpdateMemberRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validRole(req.Role) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "role must be owner, manager, member or viewer")
		return
	}
	target := r.PathValue("user")
	cur, err := rl.store.memberRole(r.Context(), rl.store.db, tc.Team.ID, target)
	if err != nil {
		rl.fail(w, err, "no such member")
		return
	}
	if (cur == model.RoleOwner || req.Role == model.RoleOwner) && tc.Role != model.RoleOwner {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "only an owner may change owners")
		return
	}
	if err := rl.store.setRole(r.Context(), tc.Team.ID, target, req.Role); err != nil {
		rl.fail(w, err, "no such member")
		return
	}
	m, err := rl.member(r.Context(), tc.Team.ID, target)
	if err != nil {
		rl.fail(w, err, "no such member")
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (rl *Relay) handleMemberDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	target := r.PathValue("user")
	if target != tc.user.ID {
		if !isManager(tc.Role) {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only team owners and managers may remove members")
			return
		}
		cur, err := rl.store.memberRole(r.Context(), rl.store.db, tc.Team.ID, target)
		if err != nil {
			rl.fail(w, err, "no such member")
			return
		}
		if cur == model.RoleOwner && tc.Role != model.RoleOwner {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only an owner may remove an owner")
			return
		}
	}
	if err := rl.store.removeMember(r.Context(), tc.Team.ID, target); err != nil {
		rl.fail(w, err, "no such member")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Invites

func inviteLink(base, token string) string {
	return urlWith(base, "/invite", url.Values{"token": {token}})
}

func (rl *Relay) handleInvites(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	ivs, err := rl.store.invites(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.Invite{}
	for _, iv := range ivs {
		if iv.LinkToken != "" && iv.AcceptedAt == nil {
			iv.Link = inviteLink(rl.publicURL(r), iv.LinkToken)
		}
		out = append(out, iv.Invite)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleInviteCreate(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.InviteRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Email = normalizeEmail(req.Email)
	if !validEmail(req.Email) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "enter a valid email address")
		return
	}
	if req.Role == "" {
		req.Role = model.RoleMember
	}
	if !validRole(req.Role) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "role must be owner, manager, member or viewer")
		return
	}
	if req.Role == model.RoleOwner && tc.Role != model.RoleOwner {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "only an owner may invite an owner")
		return
	}
	mu := rl.teamLock(tc.Team.ID)
	mu.Lock()
	iv, token, err := rl.store.createInvite(r.Context(), tc.Team.ID, req.Email, req.Role, tc.user.ID,
		rl.planFor(tc.Team).MaxMembers, !rl.mail.Configured())
	mu.Unlock()
	if errors.Is(err, errQuota) {
		writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "the team's member limit is reached (pending invites count)")
		return
	}
	if err != nil {
		rl.fail(w, err, "")
		return
	}
	// The emailed link never comes from the request.
	base := rl.publicURL(r)
	if rl.mail.Configured() {
		base = rl.mailURL()
	}
	iv.Link = inviteLink(base, token)
	if rl.mail.Configured() {
		inviter := tc.user.Name
		if inviter == "" {
			inviter = tc.user.Email
		}
		err := rl.mail.SendInvite(r.Context(), req.Email, mailer.Invite{
			TeamName: tc.Team.Name, Inviter: inviter, Role: string(req.Role), Link: iv.Link, ExpiresAt: iv.ExpiresAt, RelayName: rl.cfg.Name,
		})
		if err != nil {
			rl.log.Warn("send invite", "invite", iv.ID, "err", err)
		} else if err := rl.store.setInviteEmailed(r.Context(), iv.ID); err != nil {
			rl.internal(w, err)
			return
		} else {
			iv.Emailed = true
		}
	}
	writeJSON(w, http.StatusCreated, iv.Invite)
}

func (rl *Relay) handleInviteDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if err := rl.store.deleteInvite(r.Context(), tc.Team.ID, r.PathValue("id")); err != nil {
		rl.fail(w, err, "no such invite")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handleInviteInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	iv, err := rl.store.inviteByToken(ctx, rl.store.db, r.PathValue("token"))
	if err != nil {
		rl.fail(w, err, "the invite is invalid, used or expired")
		return
	}
	t, err := rl.store.team(ctx, iv.TeamID)
	if err != nil {
		rl.fail(w, err, "the invite is invalid, used or expired")
		return
	}
	_, _, uerr := rl.store.userByEmail(ctx, iv.Email)
	if uerr != nil && !errors.Is(uerr, errNotFound) {
		rl.internal(w, uerr)
		return
	}
	writeJSON(w, http.StatusOK, model.InviteInfo{TeamName: t.Name, Email: iv.Email, Role: iv.Role, ExpiresAt: iv.ExpiresAt, HasUser: uerr == nil})
}

func (rl *Relay) handleInviteAccept(w http.ResponseWriter, r *http.Request, c *caller) {
	ctx := r.Context()
	var iv inviteRow
	err := rl.store.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		iv, err = rl.store.acceptInvite(ctx, tx, r.PathValue("token"), c.user.User)
		return err
	})
	if err != nil {
		rl.fail(w, err, "the invite is invalid, used or expired")
		return
	}
	m, err := rl.store.memberOf(ctx, c.user.ID, iv.TeamID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if err := rl.bindLocal(rl.ctx); err != nil {
		rl.log.Warn("attach host node", "err", err)
	}
	view, err := rl.teamView(ctx, m.Team, m.Role)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// Groups

func (rl *Relay) handleGroups(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	gs, err := rl.store.groups(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, gs)
}

func (rl *Relay) handleGroupSave(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.GroupRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	name := strings.TrimSpace(req.Name)
	if name != "" || id == "" {
		var ok bool
		if name, ok = validName(name, 64); !ok {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "group name must have 1-64 characters")
			return
		}
	}
	gid, err := rl.store.saveGroup(r.Context(), tc.Team.ID, id, name, req.Members)
	if err != nil {
		rl.fail(w, err, "no such group")
		return
	}
	g, err := rl.store.group(r.Context(), tc.Team.ID, gid)
	if err != nil {
		rl.fail(w, err, "no such group")
		return
	}
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	writeJSON(w, status, g)
}

func (rl *Relay) handleGroupDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if err := rl.store.deleteGroup(r.Context(), tc.Team.ID, r.PathValue("id")); err != nil {
		rl.fail(w, err, "no such group")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Rules

func (rl *Relay) handleRules(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if tc.Role == model.RoleViewer {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "viewers cannot see the team's rules")
		return
	}
	rs, err := rl.store.rules(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

func (rl *Relay) handleRuleSave(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	var req model.RuleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !rl.checkRule(w, r, tc, &req) {
		return
	}
	rl.saveRule(w, r, tc, r.PathValue("id"), req)
}

// checkRule validates a rule request of the team and answers 400 when it
// is not valid.
func (rl *Relay) checkRule(w http.ResponseWriter, r *http.Request, tc *teamCaller, req *model.RuleRequest) bool {
	req.Note = strings.TrimSpace(req.Note)
	if err := authz.ValidateRule(*req); err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
		return false
	}
	if len(req.Note) > 200 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "note must have at most 200 characters")
		return false
	}
	kind, val, _ := strings.Cut(req.Subject, ":")
	switch kind {
	case "group":
		if _, err := rl.store.group(r.Context(), tc.Team.ID, val); err != nil {
			rl.failBad(w, err, "subject: no such group in this team")
			return false
		}
	case "user":
		if _, err := rl.store.memberRole(r.Context(), rl.store.db, tc.Team.ID, val); err != nil {
			rl.failBad(w, err, "subject: no such member in this team")
			return false
		}
	}
	return true
}

// saveRule creates (id == "") or replaces a rule and writes the secret
// audit when the rule is about secrets.
func (rl *Relay) saveRule(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string, req model.RuleRequest) {
	ctx := r.Context()
	var old *model.Rule
	if id != "" {
		o, err := rl.store.rule(ctx, tc.Team.ID, id)
		if err != nil {
			rl.fail(w, err, "no such rule")
			return
		}
		old = &o
	}
	rule, err := rl.store.saveRule(ctx, tc.Team.ID, id, tc.user.ID, req)
	if err != nil {
		rl.fail(w, err, "no such rule")
		return
	}
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
		rl.auditRule(ctx, tc, model.AuditRuleAdd, rule)
	} else if isSecretRule(rule) || !isSecretRule(*old) {
		rl.auditRule(ctx, tc, model.AuditRuleChange, rule)
	} else {
		rl.auditRule(ctx, tc, model.AuditRuleChange, *old)
	}
	writeJSON(w, status, rule)
}

// failBad answers 400 for errNotFound, else like fail.
func (rl *Relay) failBad(w http.ResponseWriter, err error, msg string) {
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	rl.fail(w, err, msg)
}

func (rl *Relay) handleRuleDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	rl.deleteRule(w, r, tc, r.PathValue("id"))
}

func (rl *Relay) deleteRule(w http.ResponseWriter, r *http.Request, tc *teamCaller, id string) {
	ctx := r.Context()
	old, err := rl.store.rule(ctx, tc.Team.ID, id)
	if err == nil {
		err = rl.store.deleteRule(ctx, tc.Team.ID, id)
	}
	if err != nil {
		rl.fail(w, err, "no such rule")
		return
	}
	rl.auditRule(ctx, tc, model.AuditRuleRemove, old)
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handlePairing(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	p, err := rl.store.createPairing(r.Context(), tc.Team.ID, tc.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
