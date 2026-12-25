package relay

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// emailLoginLink is the link of the email login page for a kindEmail token on base.
func emailLoginLink(base, token string) string {
	return urlWith(base, "/login/email", url.Values{"token": {token}})
}

// adminUserByPath resolves {id} (a user id or an email).
func (rl *Relay) adminUserByPath(w http.ResponseWriter, r *http.Request) (userRow, bool) {
	u, err := rl.store.userByRef(r.Context(), r.PathValue("id"))
	if err != nil {
		rl.fail(w, err, "no such user")
		return userRow{}, false
	}
	return u, true
}

// adminTeamByPath resolves {team} (an id or a slug) among every team.
func (rl *Relay) adminTeamByPath(w http.ResponseWriter, r *http.Request) (teamRow, bool) {
	t, err := rl.store.teamByRef(r.Context(), r.PathValue("team"))
	if err != nil {
		rl.fail(w, err, "no such team")
		return teamRow{}, false
	}
	return t, true
}

// loginLinkFor answers an AdminLoginLink for a user and a new link token.
func (rl *Relay) loginLinkFor(w http.ResponseWriter, r *http.Request, c *caller, status int, userID, token string, exp time.Time) {
	u, err := rl.store.userByID(r.Context(), userID)
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	au, err := rl.adminUser(r.Context(), u, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, status, model.AdminLoginLink{User: &au, LoginLink: emailLoginLink(rl.publicURL(r), token), ExpiresAt: exp})
}

// handleAdminUserCreate is POST /api/v1/admin/users.
func (rl *Relay) handleAdminUserCreate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminUserCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Email = normalizeEmail(req.Email)
	req.Name = strings.TrimSpace(req.Name)
	if !validEmail(req.Email) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "enter a valid email address")
		return
	}
	if len(req.Name) > 100 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have at most 100 characters")
		return
	}
	var team *teamRow
	if req.Team != "" {
		if req.Role == "" {
			req.Role = model.RoleMember
		}
		if !validRole(req.Role) {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "role must be owner, manager, member or viewer")
			return
		}
		t, err := rl.store.teamByRef(r.Context(), req.Team)
		if err != nil {
			rl.fail(w, err, "no such team")
			return
		}
		team = &t
	}
	u, token, exp, err := rl.store.adminCreateUser(r.Context(), req.Email, req.Name, team, req.Role)
	if err != nil {
		rl.fail(w, err, "no such team")
		return
	}
	rl.log.Info("user created by the operator", "user", u.ID, "by", c.user.ID)
	rl.loginLinkFor(w, r, c, http.StatusCreated, u.ID, token, exp)
}

// handleAdminUser is GET /api/v1/admin/users/{id}.
func (rl *Relay) handleAdminUser(w http.ResponseWriter, r *http.Request, c *caller) {
	ctx := r.Context()
	u, ok := rl.adminUserByPath(w, r)
	if !ok {
		return
	}
	au, err := rl.adminUser(ctx, u, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	d := model.AdminUserDetail{AdminUser: au, Teams: []model.AdminUserTeam{}}
	has, err := rl.store.hasPassword(ctx, u.ID)
	if err == nil {
		d.NoPassword = !has
		d.Dens, err = rl.store.densCreatedBy(ctx, u.ID)
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	rows, err := rl.store.userTeamRows(ctx, rl.store.db, u.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	for _, t := range rows {
		ut := model.AdminUserTeam{ID: t.Team.ID, Slug: t.Team.Slug, Name: t.Team.Name, Role: t.Role, Members: t.Members, OnDelete: t.onDelete()}
		if ut.Nodes, err = rl.store.countNodes(ctx, rl.store.db, t.Team.ID); err == nil {
			ut.Dens, err = rl.store.countDens(ctx, t.Team.ID)
		}
		if err != nil {
			rl.internal(w, err)
			return
		}
		d.Teams = append(d.Teams, ut)
	}
	writeJSON(w, http.StatusOK, d)
}

// handleAdminUserDelete is DELETE /api/v1/admin/users/{id}.
func (rl *Relay) handleAdminUserDelete(w http.ResponseWriter, r *http.Request, c *caller) {
	ctx := r.Context()
	u, ok := rl.adminUserByPath(w, r)
	if !ok {
		return
	}
	if u.ID == c.user.ID {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "the relay operator cannot be deleted")
		return
	}
	rows, err := rl.store.userTeamRows(ctx, rl.store.db, u.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	for _, t := range rows {
		if t.onDelete() == model.OnDeleteDelete && rl.hasSubscription(t.Team) {
			writeError(w, http.StatusConflict, model.ErrConflict, "cancel the subscription of "+t.Team.Name+" first (billing portal)")
			return
		}
	}
	deleted, err := rl.store.deleteUser(ctx, u.ID)
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	for _, id := range deleted {
		rl.closeTeamLinks(id)
		rl.log.Info("team deleted", "team", id, "by", c.user.ID)
	}
	rl.dropEntrancesOf(func(e entranceRow) bool { return e.CreatedBy == u.ID || slices.Contains(deleted, e.TeamID) })
	rl.log.Info("user deleted", "user", u.ID, "by", c.user.ID)
	w.WriteHeader(http.StatusNoContent)
}

// handleAdminUserReset is POST /api/v1/admin/users/{id}/reset.
func (rl *Relay) handleAdminUserReset(w http.ResponseWriter, r *http.Request, c *caller) {
	u, ok := rl.adminUserByPath(w, r)
	if !ok {
		return
	}
	if u.ID == c.user.ID {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "you cannot reset your own account here: change your password in your account settings")
		return
	}
	token, exp, err := rl.store.resetUser(r.Context(), u.ID)
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	rl.log.Info("user reset", "user", u.ID, "by", c.user.ID)
	rl.loginLinkFor(w, r, c, http.StatusOK, u.ID, token, exp)
}

// handleAdminTeamPatch is PATCH /api/v1/admin/teams/{team}.
func (rl *Relay) handleAdminTeamPatch(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminTeamRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	t, ok := rl.adminTeamByPath(w, r)
	if !ok {
		return
	}
	limits, setLimits, ok := adminTeamLimits(w, req.EntranceLimits)
	if !ok {
		return
	}
	if req.Name == "" && !setLimits {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have 1-100 characters")
		return
	}
	if req.Name != "" {
		name, valid := validName(req.Name, 100)
		if !valid {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have 1-100 characters")
			return
		}
		if err := rl.store.updateTeam(r.Context(), t.ID, &name, nil); err != nil {
			rl.internal(w, err)
			return
		}
		t.Name = name
		rl.log.Info("team renamed", "team", t.ID, "by", c.user.ID)
	}
	if setLimits {
		if err := rl.store.setTeamEntranceLimits(r.Context(), t.ID, limits); err != nil {
			rl.internal(w, err)
			return
		}
		rl.resetTeamLimiter(t.ID)
		rl.log.Info("team entrance limits changed", "team", t.ID, "by", c.user.ID, "limits", limits)
	}
	rl.writeAdminTeam(w, r, t)
}

// adminTeamLimits reads AdminTeamRequest.entrance_limits: absent (set
// false), null (set true, nil: clear) or an object.
func adminTeamLimits(w http.ResponseWriter, raw json.RawMessage) (*model.EntranceLimits, bool, bool) {
	if len(raw) == 0 {
		return nil, false, true
	}
	if string(raw) == "null" {
		return nil, true, true
	}
	var l model.EntranceLimits
	if err := json.Unmarshal(raw, &l); err != nil || l.BandwidthBps < 0 || l.Connections < 0 || l.RequestsPerMin < 0 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "entrance_limits: want null or {bandwidth_bps, connections, requests_per_min}, each 0 or more")
		return nil, false, false
	}
	return &l, true, true
}

// handleAdminTeamCreate is POST /api/v1/admin/teams: the operator makes a
// team for any active user. The free team limit of plans does not apply.
func (rl *Relay) handleAdminTeamCreate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminTeamCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Slug = strings.TrimSpace(req.Slug)
	name, ok := validTeamInput(w, req.Name, req.Slug)
	if !ok {
		return
	}
	owner := c.user
	if ref := strings.TrimSpace(req.OwnerID); ref != "" {
		u, err := rl.store.userByRef(r.Context(), ref)
		if err != nil {
			rl.fail(w, err, "no such user")
			return
		}
		owner = u
	}
	if owner.Disabled {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "the account "+owner.Email+" is disabled: enable it first")
		return
	}
	var t teamRow
	err := rl.store.inTx(r.Context(), func(tx *sql.Tx) error {
		var err error
		t, err = rl.store.createTeam(r.Context(), tx, owner.ID, name, req.Slug, 0, nil)
		return err
	})
	if errors.Is(err, errSlugTaken) {
		writeError(w, http.StatusConflict, model.ErrConflict, "the slug "+req.Slug+" is taken: choose another one")
		return
	}
	if err != nil {
		rl.fail(w, err, "")
		return
	}
	rl.auditTeamCreate(r, c, t, owner)
	rl.log.Info("team created by the operator", "team", t.ID, "owner", owner.ID, "by", c.user.ID)
	if err := rl.bindLocal(rl.ctx); err != nil {
		rl.log.Warn("attach host node", "err", err)
	}
	v, err := rl.adminTeam(r.Context(), t)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// handleAdminTeamOwner is POST /api/v1/admin/teams/{team}/owner.
func (rl *Relay) handleAdminTeamOwner(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminOwnerRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	t, ok := rl.adminTeamByPath(w, r)
	if !ok {
		return
	}
	u, err := rl.store.userByRef(r.Context(), strings.TrimSpace(req.User))
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	if u.Disabled {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "this account is disabled: enable it first")
		return
	}
	if err := rl.store.transferOwnership(r.Context(), t.ID, u.ID); err != nil {
		rl.internal(w, err)
		return
	}
	rl.log.Info("team ownership transferred", "team", t.ID, "owner", u.ID, "by", c.user.ID)
	if err := rl.bindLocal(rl.ctx); err != nil {
		rl.log.Warn("attach host node", "err", err)
	}
	rl.writeAdminTeam(w, r, t)
}

func (rl *Relay) writeAdminTeam(w http.ResponseWriter, r *http.Request, t teamRow) {
	v, err := rl.adminTeam(r.Context(), t)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleAdminTeamDelete is DELETE /api/v1/admin/teams/{team}.
func (rl *Relay) handleAdminTeamDelete(w http.ResponseWriter, r *http.Request, c *caller) {
	t, ok := rl.adminTeamByPath(w, r)
	if !ok {
		return
	}
	if err := rl.deleteTeam(r.Context(), t, c.user.ID); err != nil {
		rl.fail(w, err, "no such team")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAdminNodeDelete is DELETE /api/v1/admin/nodes/{team}/{node}.
func (rl *Relay) handleAdminNodeDelete(w http.ResponseWriter, r *http.Request, c *caller) {
	t, ok := rl.adminTeamByPath(w, r)
	if !ok {
		return
	}
	rl.deleteRegistration(w, r, t.ID, r.PathValue("node"), c.user.ID)
}

// handleAdminSettings is GET /api/v1/admin/settings.
func (rl *Relay) handleAdminSettings(w http.ResponseWriter, r *http.Request, c *caller) {
	s := model.AdminSettings{SignupFlag: rl.cfg.Signup, PublicURL: rl.publicURL(r), Plans: rl.cfg.Plans}
	rl.mu.Lock()
	s.SignupStored = rl.signupStored != ""
	rl.mu.Unlock()
	s.Signup = rl.signup()
	op, err := rl.operator(r.Context())
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return
	}
	s.OwnerEmail = op.Email
	writeJSON(w, http.StatusOK, s)
}

// handleAdminSettingsPatch is PATCH /api/v1/admin/settings.
func (rl *Relay) handleAdminSettingsPatch(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminSettingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Signup != nil {
		mode := strings.TrimSpace(*req.Signup)
		if mode != "" && !validSignup(mode) {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, `signup must be open, invite, closed, or "" for the --signup flag`)
			return
		}
		// The mutex covers the write, so the memory and relay.db agree.
		rl.mu.Lock()
		var err error
		if mode == "" {
			err = rl.store.clearSetting(r.Context(), settingSignup)
		} else {
			err = rl.store.setSetting(r.Context(), settingSignup, mode)
		}
		if err == nil {
			rl.signupStored = mode
		}
		rl.mu.Unlock()
		if err != nil {
			rl.internal(w, err)
			return
		}
		rl.log.Info("signup mode changed", "signup", mode, "by", c.user.ID)
	}
	rl.handleAdminSettings(w, r, c)
}
