package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Device poll answers of a relay (RFC 8628 names).
const (
	CodeAuthorizationPending = "authorization_pending"
	CodeAccessDenied         = "access_denied"
	CodeExpired              = "expired"
	CodeSlowDown             = "slow_down"
)

var (
	// ErrDeviceDenied means the user declined the device login in the browser.
	ErrDeviceDenied = errors.New("the sign-in was declined in the browser")
	// ErrDeviceExpired means the device code expired before approval.
	ErrDeviceExpired = errors.New("the sign-in code expired: run `knoll login` again")
)

// NormalizeRelayURL checks a relay base URL and drops a trailing slash. A URL
// without a scheme gets https://. Plain http:// is refused unless the host is
// a loopback address or insecure is true. The path keeps its percent codes: a decoded one can be another URL.
func NormalizeRelayURL(raw string, insecure bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("relay URL is empty")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("relay URL %q is not a valid URL", raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("relay URL %q: remove the query and fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !insecure && !isLoopback(u.Hostname()) {
			return "", fmt.Errorf("relay URL %q uses plain http: use https, or pass --insecure-relay (env KNOLL_INSECURE_RELAY=1)", raw)
		}
	default:
		return "", fmt.Errorf("relay URL %q: use http or https", raw)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/"), nil
}

// SignInURL is a relay URL for `knoll login`, without a user name and a password, or "" when it is not valid. plainHTTP
// reports whether the sign-in, and the `knoll serve` that uses it, need --insecure-relay.
func SignInURL(relay string) (signIn string, plainHTTP bool) {
	signIn, err := NormalizeRelayURL(relay, true)
	if err != nil {
		return "", false
	}
	_, err = NormalizeRelayURL(signIn, false)
	return signIn, err != nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func teamPath(team string) string { return "/api/v1/teams/" + url.PathEscape(team) }

// get, post, patch, put and del are doJSON shortcuts.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, nil, nil, out)
}

func (c *Client) post(ctx context.Context, path string, in, out any) error {
	return c.doJSON(ctx, http.MethodPost, path, nil, in, out)
}

func (c *Client) del(ctx context.Context, path string) error {
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil, nil)
}

// list decodes a JSON array and never returns a nil slice.
func list[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var out []T
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

func one[T any](ctx context.Context, c *Client, method, path string, in any) (*T, error) {
	var out T
	if err := c.doJSON(ctx, method, path, nil, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RelayInfo returns the public facts of a relay: sign-up mode, plans, login forms.
func (c *Client) RelayInfo(ctx context.Context) (*model.RelayInfo, error) {
	return one[model.RelayInfo](ctx, c, http.MethodGet, "/api/v1/relay/info", nil)
}

// Signup creates an account and returns its first session.
func (c *Client) Signup(ctx context.Context, cr model.Credentials) (*model.Session, error) {
	return one[model.Session](ctx, c, http.MethodPost, "/api/v1/auth/signup", cr)
}

// Login signs in with email and password.
func (c *Client) Login(ctx context.Context, cr model.Credentials) (*model.Session, error) {
	return one[model.Session](ctx, c, http.MethodPost, "/api/v1/auth/login", cr)
}

// Logout ends the session the client sends.
func (c *Client) Logout(ctx context.Context) error {
	return c.post(ctx, "/api/v1/auth/logout", nil, nil)
}

// ChangePassword changes the password of the signed-in user.
func (c *Client) ChangePassword(ctx context.Context, req model.PasswordChangeRequest) error {
	return c.post(ctx, "/api/v1/auth/password", req, nil)
}

// DeviceStart starts a browser-confirmed login.
func (c *Client) DeviceStart(ctx context.Context, req model.DeviceAuthRequest) (*model.DeviceAuth, error) {
	return one[model.DeviceAuth](ctx, c, http.MethodPost, "/api/v1/auth/device", req)
}

// DevicePoll polls a device login once. While the user has not answered it
// returns an *Error with code CodeAuthorizationPending.
func (c *Client) DevicePoll(ctx context.Context, deviceCode string) (*model.Session, error) {
	return one[model.Session](ctx, c, http.MethodPost, "/api/v1/auth/device/token", model.DeviceTokenRequest{DeviceCode: deviceCode})
}

// DeviceApprove approves or declines a device login as the signed-in user.
func (c *Client) DeviceApprove(ctx context.Context, req model.DeviceApproveRequest) error {
	return c.post(ctx, "/api/v1/auth/device/approve", req, nil)
}

// maxPollInterval bounds the wait between device polls after errors.
const maxPollInterval = 60 * time.Second

// DeviceWait polls a device login until the user approves or declines it, or
// the code expires. It waits d.Interval between polls, 5 s more after each
// slow_down answer, and backs off on network errors.
func (c *Client) DeviceWait(ctx context.Context, d *model.DeviceAuth) (*model.Session, error) {
	interval := time.Duration(d.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	expires := time.Duration(d.ExpiresIn) * time.Second
	if expires <= 0 {
		expires = 10 * time.Minute
	}
	deadline := time.Now().Add(expires)
	wait := interval
	for {
		if time.Now().Add(wait).After(deadline) {
			wait = time.Until(deadline)
		}
		if wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
		s, err := c.DevicePoll(ctx, d.DeviceCode)
		if err == nil {
			return s, nil
		}
		var apiErr *Error
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.As(err, &apiErr) && apiErr.Code == CodeAuthorizationPending:
			wait = interval
		case errors.As(err, &apiErr) && (apiErr.Code == CodeSlowDown || apiErr.Status == http.StatusTooManyRequests):
			interval += 5 * time.Second
			wait = interval
		case errors.As(err, &apiErr) && apiErr.Code == CodeAccessDenied:
			return nil, ErrDeviceDenied
		case errors.As(err, &apiErr) && (apiErr.Code == CodeExpired || apiErr.Status == http.StatusGone):
			return nil, ErrDeviceExpired
		case errors.As(err, &apiErr) && apiErr.Status < 500:
			return nil, err
		default: // network error or 5xx: try again later
			wait = min(wait*2, maxPollInterval)
		}
		if !time.Now().Before(deadline) {
			return nil, ErrDeviceExpired
		}
	}
}

// CreateLoginToken makes a one-time token (wl_…, 10 minutes) that signs in
// another client.
func (c *Client) CreateLoginToken(ctx context.Context) (*model.LoginToken, error) {
	return one[model.LoginToken](ctx, c, http.MethodPost, "/api/v1/auth/login-tokens", nil)
}

// TokenLogin exchanges a one-time login token for a session.
func (c *Client) TokenLogin(ctx context.Context, req model.TokenLoginRequest) (*model.Session, error) {
	return one[model.Session](ctx, c, http.MethodPost, "/api/v1/auth/token-login", req)
}

// EmailLink asks the relay to email a sign-in link. The relay always answers
// 204, so an unknown email gives no error.
func (c *Client) EmailLink(ctx context.Context, email string) error {
	return c.post(ctx, "/api/v1/auth/email-link", model.EmailLinkRequest{Email: email}, nil)
}

// EmailLinkVerify exchanges the token of an email link for a session.
func (c *Client) EmailLinkVerify(ctx context.Context, token string) (*model.Session, error) {
	return one[model.Session](ctx, c, http.MethodPost, "/api/v1/auth/email-link/verify", model.EmailLinkVerifyRequest{Token: token})
}

// VerifyEmail confirms an email address with the token from the email.
func (c *Client) VerifyEmail(ctx context.Context, token string) error {
	return c.post(ctx, "/api/v1/auth/verify-email", map[string]string{"token": token}, nil)
}

// UpdateMe changes the display name of the signed-in user.
func (c *Client) UpdateMe(ctx context.Context, name string) (*model.User, error) {
	return one[model.User](ctx, c, http.MethodPatch, "/api/v1/me", map[string]string{"name": name})
}

// Sessions lists the sessions of the signed-in user.
func (c *Client) Sessions(ctx context.Context) ([]model.SessionInfo, error) {
	return list[model.SessionInfo](ctx, c, "/api/v1/sessions")
}

// DeleteSession ends one session of the signed-in user.
func (c *Client) DeleteSession(ctx context.Context, id string) error {
	return c.del(ctx, "/api/v1/sessions/"+url.PathEscape(id))
}

// APITokens lists the API tokens of the signed-in user (without secrets).
func (c *Client) APITokens(ctx context.Context) ([]model.APIToken, error) {
	return list[model.APIToken](ctx, c, "/api/v1/tokens")
}

// CreateAPIToken makes an API token. Token is set only in this answer.
func (c *Client) CreateAPIToken(ctx context.Context, req model.APITokenRequest) (*model.APIToken, error) {
	return one[model.APIToken](ctx, c, http.MethodPost, "/api/v1/tokens", req)
}

// DeleteAPIToken revokes an API token.
func (c *Client) DeleteAPIToken(ctx context.Context, id string) error {
	return c.del(ctx, "/api/v1/tokens/"+url.PathEscape(id))
}

// InviteInfo tells what accepting an invite gives (no auth needed).
func (c *Client) InviteInfo(ctx context.Context, token string) (*model.InviteInfo, error) {
	return one[model.InviteInfo](ctx, c, http.MethodGet, "/api/v1/invites/"+url.PathEscape(token), nil)
}

// AcceptInvite joins the team of an invite as the signed-in user.
func (c *Client) AcceptInvite(ctx context.Context, token string) (*model.Team, error) {
	return one[model.Team](ctx, c, http.MethodPost, "/api/v1/invites/"+url.PathEscape(token)+"/accept", nil)
}

// Teams lists the teams of the signed-in user.
func (c *Client) Teams(ctx context.Context) ([]model.Team, error) {
	return list[model.Team](ctx, c, "/api/v1/teams")
}

// CreateTeam creates a team; the caller becomes its owner.
func (c *Client) CreateTeam(ctx context.Context, req model.CreateTeamRequest) (*model.Team, error) {
	return one[model.Team](ctx, c, http.MethodPost, "/api/v1/teams", req)
}

// GetTeam returns one team by id or slug.
func (c *Client) GetTeam(ctx context.Context, team string) (*model.Team, error) {
	return one[model.Team](ctx, c, http.MethodGet, teamPath(team), nil)
}

// UpdateTeam renames a team or changes its member defaults.
func (c *Client) UpdateTeam(ctx context.Context, team string, req model.UpdateTeamRequest) (*model.Team, error) {
	return one[model.Team](ctx, c, http.MethodPatch, teamPath(team), req)
}

// DeleteTeam deletes a team (owner only).
func (c *Client) DeleteTeam(ctx context.Context, team string) error {
	return c.del(ctx, teamPath(team))
}

// Members lists the members of a team.
func (c *Client) Members(ctx context.Context, team string) ([]model.Member, error) {
	return list[model.Member](ctx, c, teamPath(team)+"/members")
}

// UpdateMember changes the role of a member.
func (c *Client) UpdateMember(ctx context.Context, team, user string, req model.UpdateMemberRequest) (*model.Member, error) {
	return one[model.Member](ctx, c, http.MethodPatch, teamPath(team)+"/members/"+url.PathEscape(user), req)
}

// RemoveMember removes a member from a team (or the caller leaves).
func (c *Client) RemoveMember(ctx context.Context, team, user string) error {
	return c.del(ctx, teamPath(team)+"/members/"+url.PathEscape(user))
}

// Invites lists the pending invites of a team.
func (c *Client) Invites(ctx context.Context, team string) ([]model.Invite, error) {
	return list[model.Invite](ctx, c, teamPath(team)+"/invites")
}

// CreateInvite invites an email to a team.
func (c *Client) CreateInvite(ctx context.Context, team string, req model.InviteRequest) (*model.Invite, error) {
	return one[model.Invite](ctx, c, http.MethodPost, teamPath(team)+"/invites", req)
}

// DeleteInvite revokes an invite.
func (c *Client) DeleteInvite(ctx context.Context, team, id string) error {
	return c.del(ctx, teamPath(team)+"/invites/"+url.PathEscape(id))
}

// Groups lists the groups of a team.
func (c *Client) Groups(ctx context.Context, team string) ([]model.Group, error) {
	return list[model.Group](ctx, c, teamPath(team)+"/groups")
}

// CreateGroup creates a group.
func (c *Client) CreateGroup(ctx context.Context, team string, req model.GroupRequest) (*model.Group, error) {
	return one[model.Group](ctx, c, http.MethodPost, teamPath(team)+"/groups", req)
}

// UpdateGroup renames a group or replaces its members.
func (c *Client) UpdateGroup(ctx context.Context, team, id string, req model.GroupRequest) (*model.Group, error) {
	return one[model.Group](ctx, c, http.MethodPatch, teamPath(team)+"/groups/"+url.PathEscape(id), req)
}

// DeleteGroup deletes a group and the rules that name it.
func (c *Client) DeleteGroup(ctx context.Context, team, id string) error {
	return c.del(ctx, teamPath(team)+"/groups/"+url.PathEscape(id))
}

// Rules lists the permission rules of a team.
func (c *Client) Rules(ctx context.Context, team string) ([]model.Rule, error) {
	return list[model.Rule](ctx, c, teamPath(team)+"/rules")
}

// CreateRule adds a permission rule.
func (c *Client) CreateRule(ctx context.Context, team string, req model.RuleRequest) (*model.Rule, error) {
	return one[model.Rule](ctx, c, http.MethodPost, teamPath(team)+"/rules", req)
}

// PutRule replaces a permission rule.
func (c *Client) PutRule(ctx context.Context, team, id string, req model.RuleRequest) (*model.Rule, error) {
	return one[model.Rule](ctx, c, http.MethodPut, teamPath(team)+"/rules/"+url.PathEscape(id), req)
}

// DeleteRule removes a permission rule.
func (c *Client) DeleteRule(ctx context.Context, team, id string) error {
	return c.del(ctx, teamPath(team)+"/rules/"+url.PathEscape(id))
}

// CreatePairing makes a one-time code (15 minutes) that links a node to a team.
func (c *Client) CreatePairing(ctx context.Context, team string) (*model.Pairing, error) {
	return one[model.Pairing](ctx, c, http.MethodPost, teamPath(team)+"/pairings", nil)
}

// UpdateNode renames a node or sets its tags in the current team (relay only).
func (c *Client) UpdateNode(ctx context.Context, node string, req model.TagsRequest) (*model.NodeSummary, error) {
	return one[model.NodeSummary](ctx, c, http.MethodPatch, "/api/v1/nodes/"+url.PathEscape(node), req)
}

// RemoveNode forgets a node in the current team and closes its link (relay only).
func (c *Client) RemoveNode(ctx context.Context, node string) error {
	return c.del(ctx, "/api/v1/nodes/"+url.PathEscape(node))
}

// UpdateDenTags sets the tags of a den (relay only).
func (c *Client) UpdateDenTags(ctx context.Context, node, den string, tags []string) (*model.Den, error) {
	if tags == nil {
		tags = []string{}
	}
	return c.oneDen(ctx, http.MethodPatch, "/api/v1/nodes/"+url.PathEscape(node)+"/dens/"+url.PathEscape(den), model.TagsRequest{Tags: &tags})
}

// Billing returns the plan, usage and billing state of a team.
func (c *Client) Billing(ctx context.Context, team string) (*model.BillingInfo, error) {
	return one[model.BillingInfo](ctx, c, http.MethodGet, teamPath(team)+"/billing", nil)
}

// Checkout returns a Stripe Checkout URL for seats, or applies the new
// quantity to an existing subscription.
func (c *Client) Checkout(ctx context.Context, team string, seats int) (*model.URLResponse, error) {
	return one[model.URLResponse](ctx, c, http.MethodPost, teamPath(team)+"/billing/checkout", model.CheckoutRequest{Seats: seats})
}

// BillingPortal returns the URL of the Stripe customer portal of a team.
func (c *Client) BillingPortal(ctx context.Context, team string) (*model.URLResponse, error) {
	return one[model.URLResponse](ctx, c, http.MethodPost, teamPath(team)+"/billing/portal", nil)
}
