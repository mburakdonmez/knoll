package apiclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The admin calls are for the relay operator only.

func adminUserPath(id string) string { return "/api/v1/admin/users/" + url.PathEscape(id) }

func adminTeamPath(team string) string { return "/api/v1/admin/teams/" + url.PathEscape(team) }

// AdminUsers lists every user of the relay.
func (c *Client) AdminUsers(ctx context.Context) ([]model.AdminUser, error) {
	return list[model.AdminUser](ctx, c, "/api/v1/admin/users")
}

// AdminCreateUser makes a user without a password and returns a one-time login link.
func (c *Client) AdminCreateUser(ctx context.Context, req model.AdminUserCreateRequest) (*model.AdminLoginLink, error) {
	return one[model.AdminLoginLink](ctx, c, http.MethodPost, "/api/v1/admin/users", req)
}

// AdminUser returns a user (id or email) with the teams of the user.
func (c *Client) AdminUser(ctx context.Context, id string) (*model.AdminUserDetail, error) {
	return one[model.AdminUserDetail](ctx, c, http.MethodGet, adminUserPath(id), nil)
}

// AdminUpdateUser disables or enables a user.
func (c *Client) AdminUpdateUser(ctx context.Context, id string, req model.AdminUserRequest) (*model.AdminUser, error) {
	return one[model.AdminUser](ctx, c, http.MethodPatch, adminUserPath(id), req)
}

// AdminDeleteUser deletes a user (id or email) and the teams where the user is the only member.
func (c *Client) AdminDeleteUser(ctx context.Context, id string) error {
	return c.del(ctx, adminUserPath(id))
}

// AdminResetUser ends the sessions of a user, clears the password and returns a new login link.
func (c *Client) AdminResetUser(ctx context.Context, id string) (*model.AdminLoginLink, error) {
	return one[model.AdminLoginLink](ctx, c, http.MethodPost, adminUserPath(id)+"/reset", nil)
}

// AdminTeams lists every team of the relay with its owners.
func (c *Client) AdminTeams(ctx context.Context) ([]model.AdminTeam, error) {
	return list[model.AdminTeam](ctx, c, "/api/v1/admin/teams")
}

// AdminCreateTeam makes a team for a user (id or email in req.OwnerID; empty: the caller).
func (c *Client) AdminCreateTeam(ctx context.Context, req model.AdminTeamCreateRequest) (*model.AdminTeam, error) {
	t, err := one[model.AdminTeam](ctx, c, http.MethodPost, "/api/v1/admin/teams", req)
	return t, c.relayFeatureErr(ctx, err, model.RelayFeatureTeamsAdmin, "creating a team for a user needs")
}

// AdminRenameTeam renames a team (id or slug).
func (c *Client) AdminRenameTeam(ctx context.Context, team, name string) (*model.AdminTeam, error) {
	return one[model.AdminTeam](ctx, c, http.MethodPatch, adminTeamPath(team), model.AdminTeamRequest{Name: name})
}

// AdminTransferTeam makes a user (id or email) the owner of a team. The other owners become managers.
func (c *Client) AdminTransferTeam(ctx context.Context, team, user string) (*model.AdminTeam, error) {
	return one[model.AdminTeam](ctx, c, http.MethodPost, adminTeamPath(team)+"/owner", model.AdminOwnerRequest{User: user})
}

// AdminDeleteTeam deletes a team (id or slug).
func (c *Client) AdminDeleteTeam(ctx context.Context, team string) error {
	return c.del(ctx, adminTeamPath(team))
}

// AdminSetTeamLimits sets the entrance limits of a team (id or slug): the
// limits of its public and link entrances. nil clears the override, and the
// relay defaults apply (relay feature entrance_limits).
func (c *Client) AdminSetTeamLimits(ctx context.Context, team string, l *model.EntranceLimits) (*model.AdminTeam, error) {
	if err := c.requireRelayFeature(ctx, model.RelayFeatureEntranceLimits, "entrance limits need"); err != nil {
		return nil, err
	}
	raw := json.RawMessage("null")
	if l != nil {
		b, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		raw = b
	}
	return one[model.AdminTeam](ctx, c, http.MethodPatch, adminTeamPath(team), model.AdminTeamRequest{EntranceLimits: raw})
}

// AdminNodes lists every node registration of the relay.
func (c *Client) AdminNodes(ctx context.Context) ([]model.NodeSummary, error) {
	return list[model.NodeSummary](ctx, c, "/api/v1/admin/nodes")
}

// AdminUnlinkNode removes the registration of a node in a team (id or slug).
func (c *Client) AdminUnlinkNode(ctx context.Context, team, node string) error {
	return c.del(ctx, "/api/v1/admin/nodes/"+url.PathEscape(team)+"/"+url.PathEscape(node))
}

// AdminSettings returns the settings of the relay.
func (c *Client) AdminSettings(ctx context.Context) (*model.AdminSettings, error) {
	return one[model.AdminSettings](ctx, c, http.MethodGet, "/api/v1/admin/settings", nil)
}

// AdminUpdateSettings changes the settings of the relay.
func (c *Client) AdminUpdateSettings(ctx context.Context, req model.AdminSettingsRequest) (*model.AdminSettings, error) {
	return one[model.AdminSettings](ctx, c, http.MethodPatch, "/api/v1/admin/settings", req)
}

// AdminUsage returns the totals of the relay.
func (c *Client) AdminUsage(ctx context.Context) (*model.AdminUsage, error) {
	return one[model.AdminUsage](ctx, c, http.MethodGet, "/api/v1/admin/usage", nil)
}
