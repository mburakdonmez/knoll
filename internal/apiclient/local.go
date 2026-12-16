package apiclient

import (
	"context"
	"net/http"
	"net/url"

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

// DeleteProfile logs a profile out, removes it and the links it created (local hub only).
func (c *Client) DeleteProfile(ctx context.Context, name string) error {
	return c.del(ctx, "/api/v1/profiles/"+url.PathEscape(name))
}

// Links lists the node links of this node (local hub only).
func (c *Client) Links(ctx context.Context) ([]model.NodeLink, error) {
	return list[model.NodeLink](ctx, c, "/api/v1/links")
}

// CreateLink registers this node in a team and connects its tunnel (local hub only).
func (c *Client) CreateLink(ctx context.Context, req model.LinkRequest) (*model.NodeLink, error) {
	return one[model.NodeLink](ctx, c, http.MethodPost, "/api/v1/links", req)
}

// DeleteLink unregisters this node from the team of a link (local hub only).
func (c *Client) DeleteLink(ctx context.Context, id string) error {
	return c.del(ctx, "/api/v1/links/"+url.PathEscape(id))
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
