package model

import "time"

// Team roles. Owners and managers bypass permission rules.
type Role string

const (
	RoleOwner   Role = "owner"   // everything, incl. billing, team deletion, owner changes
	RoleManager Role = "manager" // everything except billing, team deletion and owner changes
	RoleMember  Role = "member"  // team defaults + rules
	RoleViewer  Role = "viewer"  // view only, unless a rule allows more
)

// Actions a permission rule allows or denies.
const (
	ActionView   = "view"   // see the node or den, screenshot, logs, view-only display
	ActionUse    = "use"    // control the display, terminal, exec, files, input, start, stop
	ActionCreate = "create" // create dens on a node
	ActionDelete = "delete" // delete a den
	ActionManage = "manage" // node: rename, tags, runtimes, remove; den: tags
	// ActionForward enables, disables and tunnels the ports of a den. A
	// subject with use has it too, unless a rule denies forward.
	ActionForward = "forward"
	// ActionExposeTeam, ActionExposeLink and ActionExposePublic share a port of
	// a den as a relay route: with the team (or named users), with a secret
	// link, or with anyone. The creator of a den has team and link.
	ActionExposeTeam   = "expose.team"
	ActionExposeLink   = "expose.link"
	ActionExposePublic = "expose.public"
	// ActionExposePort shares a port of a den as a TCP or UDP port of the
	// relay (always public). It needs a rule, or a manager or owner.
	ActionExposePort = "expose.port"
	// ActionConnect opens a connect entrance with `knoll connect`. Every
	// member and viewer has it, unless a rule denies it.
	ActionConnect = "connect"
	// ActionUpgrade updates the node's Knoll (POST /api/v1/upgrade). Owners and
	// managers have it; others only through a rule or the member defaults.
	ActionUpgrade = "upgrade"
)

// User is a person with an account on one relay.
type User struct {
	ID            string    `json:"id"`
	Email         string    `json:"email"`
	Name          string    `json:"name,omitempty"`
	EmailVerified bool      `json:"email_verified"`
	CreatedAt     time.Time `json:"created_at,omitzero"`
}

// TeamPlan holds the limits of a team. Zero limits mean no limit.
type TeamPlan struct {
	Name           string `json:"name"`            // "unlimited" (plans off), "free", "paid"
	PaidSeats      int    `json:"paid_seats"`      // bought seats
	EffectiveSeats int    `json:"effective_seats"` // paid seats + free seats once paid, else 0
	MaxMembers     int    `json:"max_members"`
	MaxNodes       int    `json:"max_nodes"`
	MaxDens        int    `json:"max_dens"`
	BillingStatus  string `json:"billing_status"` // none, active, past_due, canceled
}

// PlanUnlimited is the plan name of every team when the relay has plans off.
const PlanUnlimited = "unlimited"

// On reports whether the relay of the team has plans on. With plans off,
// clients show no plan, seat, limit or billing text.
func (p TeamPlan) On() bool { return p.Name != "" && p.Name != PlanUnlimited }

// TeamUsage counts what a team uses now.
type TeamUsage struct {
	Members int `json:"members"`
	Nodes   int `json:"nodes"`
	Dens    int `json:"dens"`
}

// TeamSettings are the defaults for members (role member) without rules.
// Their own dens always allow view, use, delete and manage.
type TeamSettings struct {
	MemberNodeActions   []string `json:"member_node_actions"`   // default [view, create]
	MemberDenActions    []string `json:"member_den_actions"`    // on dens of others; default [view]
	MemberSecretActions []string `json:"member_secret_actions"` // default [list, use]
}

// Team on a relay. Role is the caller's role.
type Team struct {
	ID        string       `json:"id"`
	Slug      string       `json:"slug"`
	Name      string       `json:"name"`
	Role      Role         `json:"role"`
	Plan      TeamPlan     `json:"plan"`
	Usage     TeamUsage    `json:"usage"`
	Settings  TeamSettings `json:"settings"`
	CreatedAt time.Time    `json:"created_at,omitzero"`
}

// CreateTeamRequest is POST /api/v1/teams.
type CreateTeamRequest struct {
	Name string `json:"name"`
	Slug string `json:"slug,omitempty"`
}

// UpdateTeamRequest is PATCH /api/v1/teams/{team}. Nil fields stay.
type UpdateTeamRequest struct {
	Name     *string       `json:"name,omitempty"`
	Settings *TeamSettings `json:"settings,omitempty"`
}

// Member of a team.
type Member struct {
	User     User      `json:"user"`
	Role     Role      `json:"role"`
	Groups   []string  `json:"groups"` // group ids
	JoinedAt time.Time `json:"joined_at"`
}

// UpdateMemberRequest is PATCH /api/v1/teams/{team}/members/{user}.
type UpdateMemberRequest struct {
	Role Role `json:"role"`
}

// Group of members, used as a rule subject.
type Group struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Members []string `json:"members"` // user ids
}

// GroupRequest creates or updates a group. Nil Members keeps them.
type GroupRequest struct {
	Name    string    `json:"name,omitempty"`
	Members *[]string `json:"members,omitempty"`
}

// Invite to a team. Link is filled when it is created, and always for
// managers when the relay has no mail service.
type Invite struct {
	ID         string     `json:"id"`
	Email      string     `json:"email"`
	Role       Role       `json:"role"`
	Link       string     `json:"link,omitempty"`
	Emailed    bool       `json:"emailed"`
	ExpiresAt  time.Time  `json:"expires_at"`
	CreatedBy  string     `json:"created_by"` // user id
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
}

// InviteRequest is POST /api/v1/teams/{team}/invites.
type InviteRequest struct {
	Email string `json:"email"`
	Role  Role   `json:"role"`
}

// InviteInfo is GET /api/v1/invites/{token} (no auth): what accepting gives.
type InviteInfo struct {
	TeamName  string    `json:"team_name"`
	Email     string    `json:"email"`
	Role      Role      `json:"role"`
	ExpiresAt time.Time `json:"expires_at"`
	HasUser   bool      `json:"has_user"` // an account with this email exists
}

// Rule subjects: "user:<id>", "group:<id>", "role:<role>", "everyone".
// Rule resources: "node:<node id>", "den:<node id>/<den id>",
// "node-tag:<tag>", "den-tag:<tag>", "nodes:*", "dens:*".
// Deny beats allow. Owners and managers are not affected by rules.
type Rule struct {
	ID        string    `json:"id"`
	Subject   string    `json:"subject"`
	Resource  string    `json:"resource"`
	Actions   []string  `json:"actions"`
	Effect    string    `json:"effect"` // allow or deny
	Note      string    `json:"note,omitempty"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// RuleRequest creates or replaces a rule.
type RuleRequest struct {
	Subject  string   `json:"subject"`
	Resource string   `json:"resource"`
	Actions  []string `json:"actions"`
	Effect   string   `json:"effect"`
	Note     string   `json:"note,omitempty"`
}

// TagsRequest is PATCH on a node or den through the relay.
type TagsRequest struct {
	Name *string   `json:"name,omitempty"` // nodes only
	Tags *[]string `json:"tags,omitempty"` // [a-z0-9-]{1,32}, at most 16
}

// APIToken is a long-lived bearer token. Token is shown once, at creation.
type APIToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"` // first characters, to recognize it
	TeamID     string     `json:"team_id,omitempty"`
	Token      string     `json:"token,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// APITokenRequest is POST /api/v1/tokens.
type APITokenRequest struct {
	Name          string `json:"name"`
	TeamID        string `json:"team_id,omitempty"` // limit the token to one team
	ExpiresInDays int    `json:"expires_in_days,omitempty"`
}

// SessionInfo is one row of GET /api/v1/sessions.
type SessionInfo struct {
	ID         string    `json:"id"`
	Client     string    `json:"client"` // "browser", "cli: knoll 0.2 on host x", ...
	Current    bool      `json:"current"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// DeviceAuthRequest starts a browser-confirmed login (device code flow).
type DeviceAuthRequest struct {
	Client string `json:"client"` // shown on the approval page
}

// DeviceAuth tells the client what to show and how to poll.
type DeviceAuth struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"` // ABCD-EFGH
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"` // seconds
	Interval                int    `json:"interval"`   // seconds between polls
}

// DeviceTokenRequest polls a device login: 428 "authorization_pending",
// 403 "access_denied", 410 "expired", or 200 with a Session.
type DeviceTokenRequest struct {
	DeviceCode string `json:"device_code"`
}

// DeviceApproveRequest is sent by a signed-in browser.
type DeviceApproveRequest struct {
	UserCode string `json:"user_code"`
	Approve  bool   `json:"approve"`
}

// LoginToken is a one-time token that a signed-in user creates to sign in
// another client: `knoll login --token`. Valid 10 minutes, one use.
type LoginToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// TokenLoginRequest exchanges a one-time login token for a session.
type TokenLoginRequest struct {
	Token  string `json:"token"`
	Client string `json:"client,omitempty"`
}

// EmailLinkRequest asks for a sign-in link by email.
type EmailLinkRequest struct {
	Email string `json:"email"`
}

// EmailLinkVerifyRequest exchanges the token from the link for a session.
type EmailLinkVerifyRequest struct {
	Token string `json:"token"`
}

// PasswordChangeRequest is POST /api/v1/auth/password.
type PasswordChangeRequest struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// BillingInfo is GET /api/v1/teams/{team}/billing.
type BillingInfo struct {
	Enabled      bool      `json:"enabled"`
	SeatPriceUSD float64   `json:"seat_price_usd"`
	Interval     string    `json:"interval"` // month
	Plan         TeamPlan  `json:"plan"`
	Usage        TeamUsage `json:"usage"`
	CanManage    bool      `json:"can_manage"` // caller is the owner
}

// CheckoutRequest buys seats (sets the subscription quantity).
type CheckoutRequest struct {
	Seats int `json:"seats"`
}

// URLResponse carries a redirect, for example to Stripe Checkout.
type URLResponse struct {
	URL string `json:"url"`
}

// Plans of a relay, shown on its pricing and sign-up pages.
type PlanCatalog struct {
	Enabled      bool    `json:"enabled"` // false: every team is unlimited
	FreeMembers  int     `json:"free_members"`
	FreeNodes    int     `json:"free_nodes"`
	FreeDens     int     `json:"free_dens"`
	FreeSeats    int     `json:"free_seats"` // seats that upgrade with the first purchase
	SeatMembers  int     `json:"seat_members"`
	SeatNodes    int     `json:"seat_nodes"`
	SeatDens     int     `json:"seat_dens"`
	SeatPriceUSD float64 `json:"seat_price_usd"`
	Billing      bool    `json:"billing"` // checkout is available
}

// Profile is one signed-in relay account on a client (CLI, desktop app,
// local hub). Profiles live in $KNOLL_HOME/profiles.json.
type Profile struct {
	Name      string    `json:"name"` // unique on this client, default "<email>@<relay host>"
	RelayURL  string    `json:"relay_url"`
	User      User      `json:"user"`
	Team      string    `json:"team,omitempty"` // default team id for this profile
	Current   bool      `json:"current"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Valid     bool      `json:"valid"` // the session still works
}

// ProfileLoginRequest is POST /api/v1/profiles/login on the local hub.
// Method "password" needs Email+Password (+Signup), "token" needs Token,
// "device" starts a device login and returns DeviceAuth; finish it with
// POST /api/v1/profiles/login/poll.
type ProfileLoginRequest struct {
	RelayURL  string `json:"relay_url"`
	Method    string `json:"method"` // password, device, token
	Email     string `json:"email,omitempty"`
	Password  string `json:"password,omitempty"`
	Signup    bool   `json:"signup,omitempty"`
	SetupCode string `json:"setup_code,omitempty"` // owner setup code of a relay without owner (signup)
	Token     string `json:"token,omitempty"`
	Name      string `json:"name,omitempty"` // profile name
}

// ProfileLoginResponse is either a finished Profile or a pending DeviceAuth.
type ProfileLoginResponse struct {
	Profile *Profile    `json:"profile,omitempty"`
	Device  *DeviceAuth `json:"device,omitempty"`
}

// ProfileLoginPollRequest finishes a device login.
type ProfileLoginPollRequest struct {
	RelayURL   string `json:"relay_url"`
	DeviceCode string `json:"device_code"`
	Name       string `json:"name,omitempty"`
}

// NodeLink attaches this node to one team on one relay. A node can have many.
// Dens created through a link are visible only through that link (and
// locally on the node).
type NodeLink struct {
	ID        string    `json:"id"`
	RelayURL  string    `json:"relay_url"`
	TeamID    string    `json:"team_id"`
	TeamName  string    `json:"team_name"`
	NodeID    string    `json:"node_id"` // the node's id on that relay
	Profile   string    `json:"profile,omitempty"`
	Connected bool      `json:"connected"`
	Error     string    `json:"error,omitempty"`
	CanRemove bool      `json:"can_remove,omitempty"` // in a Node API NodeLinks: the caller may remove it
	CreatedAt time.Time `json:"created_at"`
}

// HostLinkID is the link id of the node of a relay in the process of that relay. No NodeLink has it.
const HostLinkID = "host"

// LinkList is GET /api/v1/links?host=true of a local hub: the links, and the team that this node is in without
// a link. An older hub answers only the links, as an array.
type LinkList struct {
	Links []NodeLink `json:"links"`
	Host  *HostTeam  `json:"host,omitempty"`
}

// HostTeam is the team of this node on the relay in the same process. It is no link: nobody can remove it.
type HostTeam struct {
	RelayURL string `json:"relay_url"`
	TeamID   string `json:"team_id"`
	TeamName string `json:"team_name"`
	NodeID   string `json:"node_id"`
}

// LinkRequest is POST /api/v1/links: join a team with a profile session, or
// with a pairing code (RelayURL + Code).
type LinkRequest struct {
	Profile  string `json:"profile,omitempty"`
	Team     string `json:"team,omitempty"`
	RelayURL string `json:"relay_url,omitempty"`
	Code     string `json:"code,omitempty"`
}

// LinkPatch is PATCH /api/v1/links/{id}: move a link to a new URL of the
// same relay.
type LinkPatch struct {
	RelayURL string `json:"relay_url"`
}

// LostLink is a link id that dens of this node have and config.json does not have.
type LostLink struct {
	ID          string   `json:"id"`
	Dens        int      `json:"dens"`
	DenIDs      []string `json:"den_ids,omitempty"`
	RemovedDens int      `json:"removed_dens,omitempty"` // a user removed the link with these dens: Knoll deletes them when their engine is in use
}

// MoveDensRequest is POST /api/v1/lost-links/{id}/move: exactly one of To and Local.
type MoveDensRequest struct {
	To    string `json:"to,omitempty"` // a link id of this node
	Local bool   `json:"local,omitempty"`
}

// MoveDensResult is the number of dens that moved.
type MoveDensResult struct {
	Dens int `json:"dens"`
}

// RelayIdentityRequest is POST /api/v1/relay/identity. It holds no credential:
// MAC proves the node token (docs/ARCHITECTURE.md, "Relay identity check").
type RelayIdentityRequest struct {
	TeamID string `json:"team_id"`
	NodeID string `json:"node_id"`
	Nonce  []byte `json:"nonce"`
	URL    string `json:"url"` // the normalized URL that the node dials
	MAC    []byte `json:"mac"`
}

// RelayIdentityResponse is the proof of the relay over the same fields.
type RelayIdentityResponse struct {
	MAC []byte `json:"mac"`
}

// Scopes of NodeLinks.
const (
	LinksFull = "full" // the local machine, or the owner of the link: every link, may add and remove
	LinksTeam = "team" // an owner or manager of the link's team: this team plus a count
	LinksNone = "none" // anyone else
)

// NodeLinks is GET /api/v1/links of the Node API, cut to what the caller may see.
type NodeLinks struct {
	Scope      string     `json:"scope"`             // LinksFull or LinksTeam
	Current    string     `json:"current,omitempty"` // the link the request came through; empty on the local machine
	Links      []NodeLink `json:"links,omitempty"`   // LinksFull only; no profile names through a relay
	OtherTeams int        `json:"other_teams"`       // LinksTeam: links to other teams
}
