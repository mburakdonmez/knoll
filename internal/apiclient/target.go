package apiclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// Target kinds: where node and den calls go.
const (
	TargetURL     = "url"     // --url/--token
	TargetLocal   = "local"   // the running local hub (it sees every profile)
	TargetProfile = "profile" // the relay of the selected profile, directly
)

// Options select the target of a client command. The caller fills them from
// flags and environment: URL/Token from --url/--token (KNOLL_TOKEN),
// Profile from --profile (KNOLL_PROFILE), Team from --team.
type Options struct {
	URL     string
	Token   string
	Home    string // "" = DefaultHome
	Profile string // "" = the current profile
	Team    string // team id or slug
	NoLocal bool   // never use the local hub
	// AllNodes lists every node of a local hub, also outside Profile and Team: the caller selects.
	AllNodes bool
}

// Target is the resolved destination of a command.
type Target struct {
	Kind   string
	Client *Client // node and den calls
	// Profile is the selected profile: --profile, else the current one. It is
	// nil when there is no profile, or when the target is --url.
	Profile *profiles.Entry
	Store   *profiles.Store // nil when the target is --url
	opts    Options
	program string // WithProgram; "" = the client default
	agent   string
}

// NewTarget wraps a client as a --url target.
func NewTarget(c *Client) *Target { return &Target{Kind: TargetURL, Client: c} }

// WithProgram returns a copy of t whose clients report program and agent
// (see Client.WithProgram).
func (t *Target) WithProgram(program, agent string) *Target {
	cp := *t
	cp.program, cp.agent = program, agent
	cp.Client = t.Client.WithProgram(program, agent)
	return &cp
}

// Refresh reads the address and the token of the local hub again: a restart
// of `knoll serve` can change both. A --url target keeps its URL and token,
// and an explicit token stays.
func (t *Target) Refresh() error {
	if t.Kind != TargetLocal {
		return nil
	}
	c, err := FromHome(t.opts.Home)
	if err != nil {
		return err
	}
	cp := *t.Client
	cp.baseURL = c.baseURL
	if t.opts.Token == "" {
		cp.token = c.token
	}
	t.Client = &cp
	return nil
}

// LocalHub reports whether the target is the local listener of `knoll
// serve`, which can write local recordings. A --url target asks GET /me.
func (t *Target) LocalHub(ctx context.Context) bool {
	local, err := t.IsLocalHub(ctx)
	return err == nil && local
}

// IsLocalHub is LocalHub with the error of GET /me.
func (t *Target) IsLocalHub(ctx context.Context) (bool, error) {
	if t.Kind != TargetURL {
		return t.Kind == TargetLocal, nil
	}
	me, err := t.Client.Me(ctx)
	if err != nil {
		return false, err
	}
	return me.Context == "local", nil
}

// ErrNoTarget means no hub and no profile are available.
var ErrNoTarget = errors.New("nothing to talk to: start `knoll serve`, sign in with `knoll login --relay <url>`, or pass --url and --token")

// healthTimeout bounds the check for a running local hub.
const healthTimeout = 2 * time.Second

// Resolve picks the target: --url/--token, else a running local hub, else
// the relay of the selected profile.
func Resolve(ctx context.Context, o Options) (*Target, error) {
	if o.URL != "" {
		return &Target{Kind: TargetURL, Client: New(o.URL, o.Token).WithTeam(o.Team), opts: o}, nil
	}
	if o.Home == "" {
		h, err := DefaultHome()
		if err != nil {
			return nil, err
		}
		o.Home = h
	}
	store, err := profiles.Open(o.Home)
	if err != nil {
		return nil, err
	}
	t := &Target{Store: store, opts: o}
	p, perr := t.selectProfile()
	if perr == nil {
		t.Profile = &p
	} else if o.Profile != "" || !errors.Is(perr, profiles.ErrNoProfile) {
		return nil, perr
	}
	if !o.NoLocal {
		if c, err := FromHome(o.Home); err == nil {
			hctx, cancel := context.WithTimeout(ctx, healthTimeout)
			ok := c.Healthy(hctx)
			cancel()
			if ok {
				if o.Token != "" {
					c = New(c.BaseURL(), o.Token)
				}
				if !o.AllNodes {
					c.filter = t.localFilter(ctx)
				}
				t.Kind, t.Client = TargetLocal, c
				return t, nil
			}
		}
	}
	if t.Profile == nil {
		return nil, ErrNoTarget
	}
	t.Kind = TargetProfile
	t.Client = t.profileClient(*t.Profile, o.Team)
	return t, nil
}

func (t *Target) selectProfile() (profiles.Entry, error) {
	if t.opts.Profile != "" {
		return t.Store.Get(t.opts.Profile)
	}
	return t.Store.Current()
}

func (t *Target) profileClient(p profiles.Entry, team string) *Client {
	if team == "" {
		team = p.Team
	}
	c := New(p.RelayURL, p.Session).WithTeam(team)
	if t.program != "" {
		c.program, c.agent = t.program, t.agent
	}
	return c
}

// localFilter keeps the nodes of an explicit --profile and --team on a local hub.
func (t *Target) localFilter(ctx context.Context) func(model.NodeSummary) bool {
	profile, team := t.opts.Profile, t.opts.Team
	if profile == "" && team == "" {
		return nil
	}
	teamIDs := map[string]bool{}
	if team != "" {
		teamIDs[team] = true
		if t.Profile != nil {
			// Map a slug or name to the team id through the profile's relay.
			if teams, err := t.profileClient(*t.Profile, "").Teams(ctx); err == nil {
				for _, tm := range teams {
					if tm.ID == team || tm.Slug == team || strings.EqualFold(tm.Name, team) {
						teamIDs[tm.ID] = true
					}
				}
			}
		}
	}
	return func(n model.NodeSummary) bool {
		if profile != "" && n.Profile != profile {
			return false
		}
		if team != "" && !teamIDs[n.TeamID] && !strings.EqualFold(n.TeamName, team) {
			return false
		}
		return true
	}
}

// Relay returns the client of the selected relay for account and team calls:
// the --url target, else the selected profile.
func (t *Target) Relay() (*Client, error) {
	if t.Kind == TargetURL {
		return t.Client, nil
	}
	if t.Profile == nil {
		return nil, profiles.ErrNoProfile
	}
	return t.profileClient(*t.Profile, t.opts.Team), nil
}

// RelayFor returns the relay client of the team that a node belongs to.
// On a local hub that is the node's profile and team.
func (t *Target) RelayFor(n *model.NodeSummary) (*Client, error) {
	if t.Kind != TargetLocal {
		return t.Relay()
	}
	if n.Profile == "" {
		return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf("node %s is not in a team on a relay: link it with `knoll link add`", nodeLabel(*n))}
	}
	p, err := t.Store.Get(n.Profile)
	if err != nil {
		return nil, err
	}
	return t.profileClient(p, n.TeamID), nil
}

// TeamRef returns the team that team paths use: the client's team, else the
// relay's default team of the user.
func TeamRef(ctx context.Context, c *Client) (string, error) {
	if c.Team() != "" {
		return c.Team(), nil
	}
	me, err := c.Me(ctx)
	if err != nil {
		return "", err
	}
	if me.Team == nil {
		return "", &Error{Status: 404, Code: model.ErrNotFound, Message: "you are in no team: create one with `knoll team create <name>`"}
	}
	return me.Team.ID, nil
}

// ProfileTeam is a team with the profile and relay it was seen through.
type ProfileTeam struct {
	Profile  string `json:"profile,omitempty"`
	RelayURL string `json:"relay_url,omitempty"`
	Current  bool   `json:"current"` // the default team of the profile
	model.Team
}

// AllTeams lists teams: of every profile on a local hub target, else of the
// selected relay. Errors of single profiles are returned next to the teams of
// the others.
func (t *Target) AllTeams(ctx context.Context) ([]ProfileTeam, error) {
	var sources []profiles.Entry
	switch {
	case t.Kind == TargetURL:
		return relayTeams(ctx, t.Client, "", t.Client.BaseURL())
	case t.Kind == TargetLocal && t.opts.Profile == "":
		all, err := t.Store.List()
		if err != nil {
			return nil, err
		}
		sources = all
	case t.Profile != nil:
		sources = []profiles.Entry{*t.Profile}
	default:
		return nil, profiles.ErrNoProfile
	}
	out := []ProfileTeam{}
	var errs []error
	for _, p := range sources {
		teams, err := relayTeams(ctx, t.profileClient(p, ""), p.Name, p.RelayURL)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", p.Name, err))
			continue
		}
		for i := range teams {
			teams[i].Current = teams[i].ID == p.Team
		}
		out = append(out, teams...)
	}
	return out, errors.Join(errs...)
}

func relayTeams(ctx context.Context, c *Client, profile, relay string) ([]ProfileTeam, error) {
	teams, err := c.Teams(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProfileTeam, 0, len(teams))
	for _, tm := range teams {
		out = append(out, ProfileTeam{Profile: profile, RelayURL: relay, Team: tm})
	}
	return out, nil
}
