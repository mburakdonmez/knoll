package apiclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Profiles lists the profiles the local hub knows (local hub only).
func (c *Client) Profiles(ctx context.Context) ([]model.Profile, error) {
	return list[model.Profile](ctx, c, "/api/v1/profiles")
}

// ProfileLogin signs the local hub in to a relay as a new profile (local hub only).
func (c *Client) ProfileLogin(ctx context.Context, req model.ProfileLoginRequest) (*model.ProfileLoginResponse, error) {
	return one[model.ProfileLoginResponse](ctx, c, http.MethodPost, "/api/v1/profiles/login", req)
}

// ProfileLoginPoll finishes a device login started with ProfileLogin. It
// answers an *Error with status 428 while the user has not approved.
func (c *Client) ProfileLoginPoll(ctx context.Context, req model.ProfileLoginPollRequest) (*model.ProfileLoginResponse, error) {
	return one[model.ProfileLoginResponse](ctx, c, http.MethodPost, "/api/v1/profiles/login/poll", req)
}

// UseProfile makes a profile the current one (local hub only).
func (c *Client) UseProfile(ctx context.Context, name string) (*model.Profile, error) {
	return one[model.Profile](ctx, c, http.MethodPost, "/api/v1/profiles/"+url.PathEscape(name)+"/use", nil)
}

// DeleteProfile logs a profile out, removes it and the links it created (local hub only). counted: see DeleteLink.
func (c *Client) DeleteProfile(ctx context.Context, name string, counted []string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/profiles/"+url.PathEscape(name), countedDens(counted), nil, nil)
}

func countedDens(ids []string) url.Values {
	if ids == nil {
		return nil
	}
	return url.Values{"dens": {strings.Join(ids, ",")}}
}

// ProfileTeams lists the teams of a profile, from its relay (local hub only). The team of c is not for
// that relay.
func (c *Client) ProfileTeams(ctx context.Context, profile string) ([]model.Team, error) {
	return list[model.Team](ctx, c.WithTeam(""), "/api/v1/profiles/"+url.PathEscape(profile)+"/relay/api/v1/teams")
}

// Links lists the node links of this node (local hub only).
func (c *Client) Links(ctx context.Context) ([]model.NodeLink, error) {
	return list[model.NodeLink](ctx, c, "/api/v1/links")
}

// LinkList is Links with the team of this node on the relay in the process of the hub (local hub only). An
// older hub does not tell that team.
func (c *Client) LinkList(ctx context.Context) (model.LinkList, error) {
	var out model.LinkList
	err := c.listOrMore(ctx, "/api/v1/links", "host", &out.Links, &out)
	return out, err
}

// CreateLink registers this node in a team and connects its tunnel (local hub only).
func (c *Client) CreateLink(ctx context.Context, req model.LinkRequest) (*model.NodeLink, error) {
	return one[model.NodeLink](ctx, c, http.MethodPost, "/api/v1/links", req)
}

// SetLinkURL moves a link to a new URL of its relay and keeps its dens (local hub only).
func (c *Client) SetLinkURL(ctx context.Context, id, relayURL string) (*model.NodeLink, error) {
	l, err := one[model.NodeLink](ctx, c, http.MethodPatch, "/api/v1/links/"+url.PathEscape(id), model.LinkPatch{RelayURL: relayURL})
	if err != nil {
		return nil, c.hubTooOld(ctx, err, model.HubFeatureLinkURL, "a change of the relay URL")
	}
	return l, nil
}

// hubTooOld explains the 404 of an older hub: it has no endpoint of feature. Another error stays as it is.
func (c *Client) hubTooOld(ctx context.Context, err error, feature, what string) error {
	if !IsNotFound(err) {
		return err
	}
	me, merr := c.Me(ctx)
	if merr != nil || slices.Contains(me.APIFeatures, feature) {
		return err
	}
	return &Error{Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("the Knoll of this machine runs %s; %s needs Knoll v%s or newer. Run: knoll update",
			displayVersion(me.Version), what, model.HubFeatureSince[feature])}
}

// LostLinks lists the link ids that dens of this node have and config.json does not have (local hub only).
// An older hub gives an error with the detail needs_upgrade.
func (c *Client) LostLinks(ctx context.Context) ([]model.LostLink, error) {
	l, err := list[model.LostLink](ctx, c, "/api/v1/lost-links")
	if err != nil {
		return nil, c.hubTooOld(ctx, err, model.HubFeatureLostLinks, "the list of the lost links")
	}
	return l, nil
}

// MoveLinkDens moves all dens of a lost link to a link of this node, or makes them local (local hub only).
func (c *Client) MoveLinkDens(ctx context.Context, id string, req model.MoveDensRequest) (int, error) {
	r, err := one[model.MoveDensResult](ctx, c, http.MethodPost, "/api/v1/lost-links/"+url.PathEscape(id)+"/move", req)
	if err != nil {
		return 0, c.hubTooOld(ctx, err, model.HubFeatureLostLinks, "a move of the dens of a lost link")
	}
	return r.Dens, nil
}

// DeleteLink unregisters this node from the team of a link (local hub only). counted are the ids of the dens that
// the user knows of: when the link has another den, the hub removes nothing. nil: not known. An older hub ignores it.
func (c *Client) DeleteLink(ctx context.Context, id string, counted []string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/links/"+url.PathEscape(id), countedDens(counted), nil, nil)
}

// Healthy reports whether the server answers GET /healthz.
func (c *Client) Healthy(ctx context.Context) bool {
	resp, err := c.send(ctx, request{method: http.MethodGet, path: "/healthz"})
	if err != nil {
		return false
	}
	resp.Body.Close()
	return true
}
