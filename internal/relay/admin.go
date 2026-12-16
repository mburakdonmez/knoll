package relay

import (
	"context"
	"errors"
	"net/http"

	"github.com/mburakdonmez/knoll/internal/model"
)

func (rl *Relay) adminUser(ctx context.Context, u userRow, operatorID string) (model.AdminUser, error) {
	ms, err := rl.store.userTeams(ctx, u.ID)
	if err != nil {
		return model.AdminUser{}, err
	}
	au := model.AdminUser{User: u.User, Disabled: u.Disabled, Operator: u.ID == operatorID, Teams: len(ms)}
	if !u.LastSeen.IsZero() {
		t := u.LastSeen
		au.LastSeenAt = &t
	}
	return au, nil
}

func (rl *Relay) handleAdminUsers(w http.ResponseWriter, r *http.Request, c *caller) {
	us, err := rl.store.users(r.Context())
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.AdminUser{}
	for _, u := range us {
		au, err := rl.adminUser(r.Context(), u, c.user.ID)
		if err != nil {
			rl.internal(w, err)
			return
		}
		out = append(out, au)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleAdminUserPatch(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.AdminUserRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	if req.Disabled != nil {
		if *req.Disabled && id == c.user.ID {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "the relay operator cannot be disabled")
			return
		}
		if err := rl.store.setDisabled(r.Context(), id, *req.Disabled); err != nil {
			rl.fail(w, err, "no such user")
			return
		}
		rl.log.Info("user disabled flag changed", "user", id, "disabled", *req.Disabled, "by", c.user.ID)
	}
	u, err := rl.store.userByID(r.Context(), id)
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	au, err := rl.adminUser(r.Context(), u, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, au)
}

func (rl *Relay) handleAdminTeams(w http.ResponseWriter, r *http.Request, c *caller) {
	ts, err := rl.store.allTeams(r.Context())
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.AdminTeam{}
	for _, t := range ts {
		v, err := rl.adminTeam(r.Context(), t)
		if err != nil {
			rl.internal(w, err)
			return
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) adminTeam(ctx context.Context, t teamRow) (model.AdminTeam, error) {
	v, err := rl.teamView(ctx, t, "")
	if err != nil {
		return model.AdminTeam{}, err
	}
	owners, err := rl.store.teamOwners(ctx, t.ID)
	if err != nil {
		return model.AdminTeam{}, err
	}
	out := model.AdminTeam{Team: v, Owners: owners}
	if l, ok, err := rl.store.teamEntranceLimits(ctx, t.ID); err != nil {
		return model.AdminTeam{}, err
	} else if ok {
		out.EntranceLimits = &l
	}
	return out, nil
}

func (rl *Relay) handleAdminNodes(w http.ResponseWriter, r *http.Request, c *caller) {
	ctx := r.Context()
	rows, err := rl.store.nodes(ctx, "")
	if err != nil {
		rl.internal(w, err)
		return
	}
	teams := map[string]teamRow{}
	out := []model.NodeSummary{}
	for _, n := range rows {
		t, ok := teams[n.TeamID]
		if !ok {
			if t, err = rl.store.team(ctx, n.TeamID); err != nil {
				rl.internal(w, err)
				return
			}
			teams[n.TeamID] = t
		}
		s := rl.summary(n, t, nil)
		s.Ref = ""
		out = append(out, s)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleAdminUsage(w http.ResponseWriter, r *http.Request, c *caller) {
	var u model.AdminUsage
	err := rl.store.db.QueryRowContext(r.Context(), `SELECT
		(SELECT COUNT(*) FROM users), (SELECT COUNT(*) FROM teams), (SELECT COUNT(*) FROM nodes), (SELECT COUNT(*) FROM den_meta)`).
		Scan(&u.Users, &u.Teams, &u.Nodes, &u.Dens)
	if err != nil {
		rl.internal(w, err)
		return
	}
	u.OnlineNodes = len(rl.teamLinks(""))
	ts, err := rl.store.allTeams(r.Context())
	if err != nil {
		rl.internal(w, err)
		return
	}
	for _, t := range ts {
		if s := rl.effectivePaidSeats(t); s > 0 {
			u.PaidTeams++
			u.PaidSeats += s
		}
	}
	writeJSON(w, http.StatusOK, u)
}

// handleAdminUpdate is GET /api/v1/admin/update: the update state of the relay host.
func (rl *Relay) handleAdminUpdate(w http.ResponseWriter, r *http.Request, c *caller) {
	st := rl.updateStatus()
	if st == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "this relay does not update itself")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// updateStatus is the update state of the relay host, with the node of the relay process; nil without an updater.
func (rl *Relay) updateStatus() *model.UpdateStatus {
	if rl.cfg.Updater == nil {
		return nil
	}
	st := rl.cfg.Updater.Status()
	if st == nil {
		return nil
	}
	out := *st
	rl.mu.Lock()
	if rl.localKey != nil {
		out.Node = rl.localKey.node
	}
	rl.mu.Unlock()
	return &out
}

// handleAdminUpgrade is POST /api/v1/admin/upgrade: the operator updates the
// relay host. The request must confirm, because every tunnel and session
// drops while the relay restarts.
func (rl *Relay) handleAdminUpgrade(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.UpgradeRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	if rl.updateStatus() == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "this relay does not update itself")
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, `confirm the upgrade: every node and user loses the relay while it restarts (send {"confirm": true})`)
		return
	}
	rl.upgradeHost(w, r, req, c.user.ID, "admin")
}

// upgradeHost starts the operator's upgrade of the relay host: from POST /api/v1/admin/upgrade, or from the
// node upgrade of the node in the relay process (via "node"), whose client asked its own confirm.
func (rl *Relay) upgradeHost(w http.ResponseWriter, r *http.Request, req model.UpgradeRequest, user, via string) {
	res, err := rl.cfg.Updater.Upgrade(r.Context(), req)
	if err != nil {
		writeUpdateError(w, err)
		return
	}
	rl.log.Info("relay upgrade started by the operator", "user", user, "via", via, "version", res.Status.Latest, "from_hub", len(res.HubFiles) > 0)
	writeJSON(w, http.StatusAccepted, res)
}

// handleAdminUpgradeFile is PUT /api/v1/admin/upgrade/files/{name}?version=: the operator's hub sends one
// release file to the upgrade job of the relay host (an upgrade with from_hub).
func (rl *Relay) handleAdminUpgradeFile(w http.ResponseWriter, r *http.Request, c *caller) {
	if rl.updateStatus() == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "this relay does not update itself")
		return
	}
	rl.cfg.Updater.ReceiveFile(w, r, r.PathValue("name"))
}

// writeUpdateError writes an error of the updater with its status and detail.
func writeUpdateError(w http.ResponseWriter, err error) {
	var de interface{ ErrorDetail() model.ErrorDetail }
	if errors.As(err, &de) {
		writeJSON(w, http.StatusConflict, model.ErrorBody{Error: de.ErrorDetail()})
		return
	}
	var se interface {
		HTTPStatus() int
		ErrorCode() string
	}
	if errors.As(err, &se) {
		writeError(w, se.HTTPStatus(), se.ErrorCode(), err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, model.ErrInternal, err.Error())
}
