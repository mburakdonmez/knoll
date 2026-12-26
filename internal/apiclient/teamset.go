package apiclient

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// TeamsTimeout bounds the wait for the teams of the profiles, for the links in ReadLinks, and for all requests of the
// MCP note about a local den. Tests change it.
var TeamsTimeout = 10 * time.Second

// LinkedTeam is a relay team that a signed-in profile is in, or that this node has a link to. Its relay URL and
// its id name it: what a relay says counts only for this relay.
type LinkedTeam struct {
	Relay, ID, Slug, Name string
	Profiles              []string        // the signed-in profiles in it
	Link                  *model.NodeLink // the link of this node, or nil
}

// String names the team and its relay. The quotes keep the name apart from the words around it.
func (t *LinkedTeam) String() string {
	text := "team " + quoted(cmp.Or(t.Name, t.ID))
	if u, err := url.Parse(t.Relay); err == nil && u.Host != "" {
		text += " on " + model.Word(u.Host, model.MaxLabel)
	}
	return text
}

// Host reports whether this node is in the team because the relay runs in the process of the hub: no link shows it.
func (t *LinkedTeam) Host() bool { return t.Link != nil && t.Link.ID == model.HostLinkID }

// Has reports whether n is a node of the team. The local node is in no team: its copy with via "self" is.
func (t *LinkedTeam) Has(n model.NodeSummary) bool {
	return !n.Local && n.TeamID == t.ID && slices.Contains(t.Profiles, n.Profile)
}

// IsTeamID reports whether s has the form of the ids that a relay makes: 16 hex characters.
func IsTeamID(s string) bool { return len(s) == 16 && strings.Trim(s, "0123456789abcdef") == "" }

// SilentProfile is a profile that gave no teams.
type SilentProfile struct {
	model.Profile
	Refused error // the error of its relay; nil when the relay did not answer or the session ended
	NotUsed bool  // the hub sent no request: the relay uses plain HTTP, and `knoll serve` runs without --insecure-relay
}

// TeamSet has the teams that --team can mean.
type TeamSet struct {
	Profile string // --profile: only its teams count. "": every profile
	AtURL   bool   // the hub is at --url: a profile has no effect
	Current string // Profile, else the current one of the hub
	Teams   []*LinkedTeam
	Relays  map[string]string // the relay URL of each profile
	Silent  []SilentProfile

	profiles []model.Profile
	missing  []model.MissingNodes // of the node list
	links    []model.NodeLink
	host     *model.NodeLink // stands for the HostTeam of the hub (ReadLinks)
}

// team returns the team with this id on this relay, and adds it when it is new. An empty id is no team.
func (s *TeamSet) team(relay, id string) *LinkedTeam {
	if i := slices.IndexFunc(s.Teams, func(t *LinkedTeam) bool { return t.ID == id && tunnel.SameRelay(t.Relay, relay) }); i >= 0 {
		return s.Teams[i]
	}
	t := &LinkedTeam{Relay: relay, ID: id}
	if id != "" {
		s.Teams = append(s.Teams, t)
	}
	return t
}

// AddLinks adds the teams of the links, before the profiles. Links to one team id at different relay URLs are
// different teams. Of the links to one team id, the connected ones count, if there are any.
func (s *TeamSet) AddLinks(links []model.NodeLink) {
	s.links = links
	for i, l := range links {
		if !l.Connected && slices.ContainsFunc(links, func(o model.NodeLink) bool { return o.Connected && o.TeamID == l.TeamID }) {
			continue
		}
		if t := s.team(l.RelayURL, l.TeamID); t.Link == nil {
			t.Name, t.Link = l.TeamName, &links[i]
		}
	}
}

// ReadLinks adds the teams of the links of the local hub c, before the profiles. The team of the relay in the process
// of c is only noted: see AddHost. After an error, a value of --team can mean another team than with the links.
func (s *TeamSet) ReadLinks(ctx context.Context, c *Client) error {
	ctx, cancel := context.WithTimeout(ctx, TeamsTimeout)
	defer cancel()
	l, err := c.LinkList(ctx)
	if err != nil {
		return err
	}
	s.AddLinks(l.Links)
	if h := l.Host; h != nil && h.TeamID != "" {
		s.host = &model.NodeLink{ID: model.HostLinkID, RelayURL: h.RelayURL, TeamID: h.TeamID, TeamName: h.TeamName, NodeID: h.NodeID, Connected: true}
		s.links = append(slices.Clone(s.links), *s.host) // the proof for the node of a profile
	}
	return nil
}

// AddHost adds the team of the relay in the process of the hub, when no profile and no link shows it, and reports
// whether it did. A caller of Find adds it only after TeamUnknown: it must not make another value unclear. It is the
// first of Teams, because no list of links shows it (MoreTeams).
func (s *TeamSet) AddHost() bool {
	if s.host == nil || slices.ContainsFunc(s.Teams, (*LinkedTeam).Host) {
		return false
	}
	n := len(s.Teams)
	t := s.team(s.host.RelayURL, s.host.TeamID)
	if t.Link != nil {
		return false
	}
	if len(s.Teams) > n {
		s.Teams = slices.Insert(s.Teams[:n], 0, t)
	}
	t.Name, t.Link = cmp.Or(t.Name, s.host.TeamName), s.host
	return true
}

// OnlyHost reports whether `knoll link ls` cannot help with relay: this node is on a relay host, and no link uses relay.
func (s *TeamSet) OnlyHost(relay string) bool {
	return s.host != nil && !slices.ContainsFunc(s.links, func(l model.NodeLink) bool {
		return l.ID != model.HostLinkID && tunnel.SameRelay(l.RelayURL, relay)
	})
}

// MaxTeams is how many teams a text about this node lists.
const MaxTeams = 5

// MoreTeams is the end of a text that lists the first MaxTeams of n teams.
func MoreTeams(n int) string {
	if n <= MaxTeams {
		return ""
	}
	return fmt.Sprintf(", and %d more: see `knoll link ls --json`", n-MaxTeams)
}

// addTeams adds the teams that the relay of a profile gives.
func (s *TeamSet) addTeams(relay, profile string, teams []model.Team) {
	for _, tm := range teams {
		t := s.team(relay, tm.ID)
		t.Slug, t.Name = tm.Slug, tm.Name
		if !slices.Contains(t.Profiles, profile) { // a node can show it first
			t.Profiles = append(t.Profiles, profile)
		}
	}
}

// readNodes reads the nodes and the profiles of the local hub c at the same time: the hub waits for each relay to make
// one of the two lists. err is about the nodes.
func (s *TeamSet) readNodes(ctx context.Context, c *Client) (l model.NodeList, profilesErr, err error) {
	var ps []model.Profile
	var wg sync.WaitGroup
	wg.Go(func() { l, err = c.nodeList(ctx) })
	ps, profilesErr = c.Profiles(ctx)
	wg.Wait()
	s.missing = l.Missing
	s.setProfiles(ps)
	return l, profilesErr, err
}

// ReadProfiles adds the teams of the profiles and of the nodes of the local hub c, after ReadLinks, and returns the
// nodes. value is the --team of the command, or "": it needs no team of another relay when shown finds it.
func (s *TeamSet) ReadProfiles(ctx context.Context, c *Client, value string) (l model.NodeList, profilesErr, err error) {
	l, profilesErr, err = s.readNodes(ctx, c)
	if profilesErr != nil || err != nil {
		return l, profilesErr, err
	}
	if IsTeamID(value) {
		s.AddNodes(l)
		if s.shown(value) != nil {
			return l, nil, nil
		}
	}
	if profilesErr = s.askTeams(ctx, c); profilesErr == nil {
		s.AddNodes(l)
	}
	return l, profilesErr, nil
}

// shown is the team with the id value, when a node on the relay of the current profile shows it, or nil. Then no
// other relay must answer.
func (s *TeamSet) shown(value string) *LinkedTeam {
	t, err := s.Find(value)
	if err != nil || len(t.Profiles) == 0 || !s.onCurrent(t) || s.Profile != "" && !slices.Contains(t.Profiles, s.Profile) {
		return nil
	}
	return t
}

// addSilent notes a profile that gave no teams.
func (s *TeamSet) addSilent(p model.Profile, refused error) {
	_, plainHTTP := SignInURL(p.RelayURL)
	notUsed := refused == nil && plainHTTP && slices.ContainsFunc(s.missing, func(m model.MissingNodes) bool {
		return m.Profile == p.Name && m.TeamID == "" && strings.Contains(m.Error, "--insecure-relay") // only this refusal of the hub names the flag
	})
	s.Silent = append(s.Silent, SilentProfile{p, refused, notUsed})
}

func (s *TeamSet) setProfiles(ps []model.Profile) {
	s.profiles, s.Current, s.Relays = ps, s.Profile, map[string]string{}
	for _, p := range ps {
		if p.Current {
			s.Current = cmp.Or(s.Current, p.Name)
		}
		s.Relays[p.Name] = p.RelayURL
	}
}

// askTeams asks the relays of the profiles for their teams, at the same time.
func (s *TeamSet) askTeams(ctx context.Context, c *Client) error {
	teams, errs := make([][]model.Team, len(s.profiles)), make([]error, len(s.profiles))
	tctx, cancel := context.WithTimeout(ctx, TeamsTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range s.profiles {
		if p.Valid {
			wg.Go(func() { teams[i], errs[i] = c.ProfileTeams(tctx, p.Name) })
		}
	}
	wg.Wait()
	for i, p := range s.profiles {
		if errors.Is(errs[i], context.DeadlineExceeded) {
			p.Valid, errs[i] = false, nil
		}
		if !p.Valid || errs[i] != nil {
			s.addSilent(p, errs[i])
		}
		s.addTeams(p.RelayURL, p.Name, teams[i])
	}
	return ctx.Err()
}

// AddKnown adds the saved profiles ps and the nodes of l, after the links and without a request to a relay. It is for
// messages: a team can miss a profile that is in it. A profile that is not in ps has no known relay.
func (s *TeamSet) AddKnown(ps []model.Profile, l model.NodeList) {
	s.missing = l.Missing
	s.setProfiles(ps)
	shows := map[string]bool{}
	for _, n := range l.Nodes {
		if n.Profile == "" {
			continue
		}
		relay := ""
		if i := s.proof(n); i >= 0 { // the hub made sure that it is the relay of this link
			relay = s.links[i].RelayURL
		}
		shows[n.Profile], s.Relays[n.Profile] = true, cmp.Or(s.Relays[n.Profile], relay)
	}
	silent := func(name string) {
		s.addSilent(model.Profile{Name: name, RelayURL: s.Relays[name]}, nil)
	}
	for _, m := range l.Missing {
		s.Relays[m.Profile] = cmp.Or(s.Relays[m.Profile], "")
		if m.TeamID == "" && m.Profile != model.AllProfiles {
			silent(m.Profile)
		}
	}
	if l.Missing == nil { // a hub before 0.3.2 does not say it
		for _, p := range ps {
			if !shows[p.Name] && p.Name != model.AllProfiles {
				silent(p.Name)
			}
		}
	}
	s.AddNodes(l)
	for _, m := range l.Missing { // the profile is in this team, and its list of nodes failed
		s.join(m.Profile, m.TeamID, m.TeamName)
	}
}

// join adds a profile to its team, and returns the team.
func (s *TeamSet) join(profile, id, name string) *LinkedTeam {
	t := s.team(s.Relays[profile], id)
	if !slices.Contains(t.Profiles, profile) {
		t.Name = cmp.Or(t.Name, name)
		t.Profiles = append(t.Profiles, profile)
	}
	return t
}

// proof is the index of the link that proves that n is this machine, or -1.
func (s *TeamSet) proof(n model.NodeSummary) int {
	if n.Via != "self" || n.Link == "" {
		return -1
	}
	return slices.IndexFunc(s.links, func(o model.NodeLink) bool { return o.ID == n.Link && o.TeamID == n.TeamID })
}

// AddNodes adds the teams of the nodes of l, after the profiles and the links: a profile that lists a node of a
// team is in it, also when its list of teams fails.
func (s *TeamSet) AddNodes(l model.NodeList) {
	for _, n := range l.Nodes {
		t := s.join(n.Profile, n.TeamID, n.TeamName)
		// The hub made sure that this link is a link to t, also at another URL. A link that is not in the list any
		// more changes nothing.
		i := s.proof(n)
		if t.Link != nil || i < 0 {
			continue
		}
		t.Link = &s.links[i]
		s.Teams = slices.DeleteFunc(s.Teams, func(o *LinkedTeam) bool {
			return o.ID == t.ID && len(o.Profiles) == 0 && tunnel.SameRelay(o.Relay, t.Link.RelayURL)
		})
	}
}

// Find is the team that value names: the id, the slug or the name of one team. A value in the form of an id is
// only an id. It does not look at the nodes: a team that is not usable now is still the team that the user named.
// A value that several teams have, or can have, is a TeamError.
func (s *TeamSet) Find(value string) (*LinkedTeam, error) {
	isID := IsTeamID(value)
	var hits []*LinkedTeam
	for _, t := range s.Teams {
		if t.ID == value || !isID && (strings.EqualFold(t.Slug, value) || strings.EqualFold(t.Name, value)) {
			hits = append(hits, t)
		}
	}
	// Else the caller says that the selected profile is not in the team.
	hits = prefer(hits, func(t *LinkedTeam) bool { return slices.Contains(t.Profiles, s.Profile) })
	if len(hits) == 0 {
		return nil, &TeamError{TeamUnknown, value, nil, s}
	}
	if slices.ContainsFunc(hits, func(t *LinkedTeam) bool { return t.ID != hits[0].ID }) {
		return nil, &TeamError{TeamSeveral, value, hits, s}
	}
	// One id at several relay URLs: the relay of the current profile counts.
	if hits = prefer(hits, s.onCurrent); len(hits) > 1 {
		return nil, &TeamError{TeamOnRelays, value, hits, s}
	}
	// Outside the current profile, a team that no profile shows can have this value as its slug.
	t := hits[0]
	if !isID && s.Profile == "" && len(t.Profiles) > 0 && !slices.Contains(t.Profiles, s.Current) &&
		(len(s.Silent) > 0 || slices.ContainsFunc(s.Teams, func(t *LinkedTeam) bool { return len(t.Profiles) == 0 })) {
		return nil, &TeamError{TeamUnclear, value, hits, s}
	}
	return t, nil
}

// prefer returns the teams that good accepts, or all when it accepts none.
func prefer(teams []*LinkedTeam, good func(*LinkedTeam) bool) []*LinkedTeam {
	if !slices.ContainsFunc(teams, good) {
		return teams
	}
	return slices.DeleteFunc(slices.Clone(teams), func(t *LinkedTeam) bool { return !good(t) })
}

// onCurrent reports whether t is on the relay of the current profile.
func (s *TeamSet) onCurrent(t *LinkedTeam) bool {
	return tunnel.SameRelay(t.Relay, s.Relays[s.Current])
}

// Has reports whether n is a node of t that the selected profile shows.
func (s *TeamSet) Has(t *LinkedTeam, n model.NodeSummary) bool {
	return t.Has(n) && (s.Profile == "" || n.Profile == s.Profile)
}

// canHide reports whether the missing nodes m can be nodes of t: each profile on the relay of t can show more of
// them. So can a profile whose relay is not known.
func (s *TeamSet) canHide(t *LinkedTeam, m model.MissingNodes) bool {
	relay, known := s.Relays[m.Profile]
	return (s.Profile == "" || m.Profile == s.Profile) && (m.TeamID == "" || m.TeamID == t.ID) &&
		(!known || tunnel.SameRelay(relay, t.Relay))
}

// InTeam returns a copy of c that sees only the nodes of the team t of s.
func (c *Client) InTeam(s *TeamSet, t *LinkedTeam) *Client {
	cp := *c
	cp.filter = func(n model.NodeSummary) bool { return s.Has(t, n) }
	cp.missing = func(m model.MissingNodes) bool { return s.canHide(t, m) }
	cp.profiles = s.profiles
	return &cp
}

// selectTeam returns the local hub c with only the nodes of the team of --team value. s is new. The first use of the node
// list gets the list of this lookup.
func (c *Client) selectTeam(ctx context.Context, s *TeamSet, value string) (*Client, error) {
	l, perr, err := s.readNodes(ctx, c)
	if err = cmp.Or(err, perr); err != nil {
		return nil, err
	}
	t, err := s.find(ctx, c, value, l)
	if err != nil {
		return nil, err
	}
	cp := c.InTeam(s, t)
	cp.nodes = &atomic.Pointer[model.NodeList]{}
	cp.nodes.Store(&l)
	return cp, nil
}

// find is Find in the teams of the profiles, of the links and of the nodes in l.
func (s *TeamSet) find(ctx context.Context, c *Client, value string, l model.NodeList) (*LinkedTeam, error) {
	if IsTeamID(value) {
		s.AddNodes(l)
		if t := s.shown(value); t != nil {
			return t, nil
		}
		s.Teams = nil
	}
	links, err := c.Links(ctx)
	if err != nil {
		return nil, err
	}
	s.AddLinks(links)
	if err := s.askTeams(ctx, c); err != nil {
		return nil, err
	}
	s.AddNodes(l)
	t, err := s.Find(value)
	if err == nil && s.Profile != "" && !slices.Contains(t.Profiles, s.Profile) {
		err = &TeamError{TeamNotInProfile, value, []*LinkedTeam{t}, s}
	}
	return t, err
}

// FindRelayTeam is the id of the team that value names in the teams of one profile.
func FindRelayTeam(teams []model.Team, relay, profile, value string) (string, error) {
	s := &TeamSet{}
	s.addTeams(relay, profile, teams)
	t, err := s.Find(value)
	if err != nil {
		return "", err
	}
	return t.ID, nil
}

// LinkTeam is the id of the team of `knoll link add --team value`, from the relay of the profile. The hub c gets only
// an id. A hub before 0.3.2 also takes a team with this id as its slug or name, so that is an error.
func (c *Client) LinkTeam(ctx context.Context, p model.Profile, value string) (string, error) {
	teams, err := c.ProfileTeams(ctx, p.Name)
	if err != nil {
		return "", err
	}
	id, err := FindRelayTeam(teams, p.RelayURL, p.Name, value)
	if IsNotFound(err) {
		return "", &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: fmt.Sprintf("no team %q for this account", value)}
	}
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(teams, func(t model.Team) bool { return t.ID != id && (t.Slug == id || strings.EqualFold(t.Name, id)) }) {
		return id, nil
	}
	me, err := c.Me(ctx)
	if err != nil {
		return "", err
	}
	if !slices.Contains(me.APIFeatures, model.HubFeatureLinkURL) { // the first feature of 0.3.2
		return "", &Error{Status: http.StatusConflict, Code: model.ErrConflict, Message: fmt.Sprintf(
			"another team has the id %s as its slug or name, and the running Knoll (%s) can take that team. Run `knoll update`, then try again", id, displayVersion(me.Version))}
	}
	return id, nil
}

// TeamProblem is why --team selects no team.
type TeamProblem int

const (
	TeamUnknown      TeamProblem = iota + 1 // no team has the value
	TeamSeveral                             // several teams have it
	TeamOnRelays                            // several relay URLs have a team with its id, and the current profile selects none
	TeamUnclear                             // one team has it, and a team that no profile shows can have it too
	TeamNotInProfile                        // the selected profile is not in the team
)

// TeamError is the refusal of a --team value.
type TeamError struct {
	Problem TeamProblem
	Value   string
	Teams   []*LinkedTeam // that have the value
	set     *TeamSet
}

func (e *TeamError) Error() string { return e.Unwrap().Error() }

func (e *TeamError) Unwrap() error {
	switch e.Problem {
	case TeamSeveral:
		return &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf(
			"use %s, because --team %q matches several teams: %s", e.UseID(), e.Value, strings.Join(e.Choices(), "; "))}
	case TeamOnRelays:
		return &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf(
			"give %s, because %s: %s", e.UseID(), e.OneID(), strings.Join(e.Choices(), "; "))}
	case TeamUnclear:
		return &Error{Status: http.StatusConflict, Code: model.ErrConflict, Message: fmt.Sprintf(
			"give %s to use %s. It is not clear which team %q is, because these can have it as a slug or a name: %s",
			e.set.Give(e.Teams[0]), e.Teams[0], e.Value, e.set.notShown())}
	case TeamNotInProfile:
		return &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: e.set.notInTeam(e.Teams[0])}
	}
	msg := fmt.Sprintf("team %q is not known. See `knoll team ls` and `knoll link ls`", e.Value)
	if IsTeamID(e.Value) {
		if can := e.set.silentText(); len(can) > 0 {
			msg += ". These can have it: " + strings.Join(can, "; ")
		}
	} else if can := e.set.notShown(); can != "" {
		msg += ". These can have it as a slug or a name: " + can
	}
	return &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: msg}
}

// only reports whether the id alone is sufficient for t: each profile is on the relay of t, and no other relay URL
// has the id.
func (s *TeamSet) only(t *LinkedTeam) bool {
	for _, relay := range s.Relays {
		if relay == "" || !tunnel.SameRelay(relay, t.Relay) {
			return false
		}
	}
	return !slices.ContainsFunc(s.Teams, func(o *LinkedTeam) bool { return o != t && o.ID == t.ID })
}

// nodeRef says how to select one of teams at --url, where a profile has no effect.
func nodeRef(teams ...*LinkedTeam) string {
	text := "a node ref in --node and no --team"
	if slices.ContainsFunc(teams, func(t *LinkedTeam) bool { return len(t.Profiles) == 0 }) {
		text += ": sign in to the relay of the team, then take the ref from `knoll node ls`"
	}
	return text
}

// Flags are the values of --team and --profile that select t, for a command to copy. The profile is "" when the id
// alone is sufficient. ok is false when no plain values select t. A silent profile counts only when it is the given one,
// or when no profile is known to be in t.
func (s *TeamSet) Flags(t *LinkedTeam) (team, profile string, ok bool) {
	if len(t.ID) <= model.MaxLabel {
		team = model.CommandArg(t.ID, "")
	}
	if s.Profile == "" && s.only(t) {
		return team, "", team != ""
	}
	if s.AtURL {
		return team, "", false
	}
	names := slices.Clone(t.Profiles)
	for _, p := range s.Silent { // a sign-in can show that it is in t
		if tunnel.SameRelay(p.RelayURL, t.Relay) && (len(t.Profiles) == 0 || p.Name == s.Profile) {
			names = append(names, p.Name)
		}
	}
	names = slices.DeleteFunc(names, func(p string) bool { return !model.PlainArg(p) })
	if len(names) == 0 {
		return team, "", false
	}
	if slices.Contains(names, s.Current) { // Profile, when it is set
		names[0] = s.Current
	}
	return team, names[0], team != ""
}

// Give says what to give to a command to select t: its flags, or words when no plain values do it. The words begin
// with the profile, so that nobody copies the id without it.
func (s *TeamSet) Give(t *LinkedTeam) string {
	team, profile, ok := s.Flags(t)
	flag := "--team " + cmp.Or(team, "<team id>")
	switch {
	case profile != "":
		return flag + " --profile " + profile
	case ok || s.Profile == "" && s.only(t):
		return flag
	case s.AtURL:
		return nodeRef(t)
	}
	return "a --profile that is in the team, and " + flag
}

// UseID says how to select one of the teams of e.
func (e *TeamError) UseID() string {
	switch {
	case !slices.ContainsFunc(e.Teams, func(t *LinkedTeam) bool { return !e.set.only(t) }):
		return "the id of the team"
	case e.set.AtURL:
		return nodeRef(e.Teams...)
	case e.Problem == TeamOnRelays:
		return "--profile"
	}
	return "--profile with the id of the team"
}

// OneID says that the teams of e have one id. The URLs can be of one relay.
func (e *TeamError) OneID() string {
	return "several relay URLs have a team with the id " + model.Word(e.Teams[0].ID, model.MaxLabel)
}

// Choices are the teams of e with what names each one.
func (e *TeamError) Choices() []string {
	out := make([]string, len(e.Teams))
	for i, t := range e.Teams {
		id := t.ID
		if !IsTeamID(id) {
			id = quoted(id)
		}
		out[i] = t.String() + ": id " + id
		if t.Slug != "" {
			out[i] += ", slug " + model.Word(t.Slug, model.MaxLabel)
		}
		switch {
		case len(t.Profiles) > 0:
			names := make([]string, len(t.Profiles))
			for i, p := range t.Profiles {
				names[i] = model.Word(p, model.MaxLabel)
			}
			out[i] += ", profile " + strings.Join(names, ", ")
		case len(e.set.Silent) > 0:
			out[i] += ", it is not known if a profile is in it"
		default:
			out[i] += ", no signed-in profile"
		}
	}
	return out
}

// notShown lists the linked teams that no profile shows, and the profiles that gave no teams.
func (s *TeamSet) notShown() string {
	var list []string
	for _, t := range s.Teams {
		if len(t.Profiles) == 0 {
			list = append(list, t.String()+" ("+s.Give(t)+")")
		}
	}
	return strings.Join(append(list, s.silentText()...), "; ")
}

// silentText lists the profiles that gave no teams.
func (s *TeamSet) silentText() []string {
	var list []string
	for _, p := range s.Silent {
		if s.Profile == "" || p.Name == s.Profile {
			list = append(list, "a team of profile "+quoted(p.Name)+" ("+p.reason()+")")
		}
	}
	return list
}

func (p SilentProfile) reason() string {
	if p.Refused != nil {
		return "its relay refused the team list"
	}
	return missingReason(model.MissingNodes{Profile: p.Name})
}

func (s *TeamSet) notInTeam(t *LinkedTeam) string {
	if i := slices.IndexFunc(s.Silent, func(p SilentProfile) bool { return p.Name == s.Profile }); i >= 0 {
		return fmt.Sprintf("it is not known if profile %s is in %s: %s", quoted(s.Profile), t, s.Silent[i].reason())
	}
	msg := fmt.Sprintf("profile %s is not in %s", quoted(s.Profile), t)
	if len(t.Profiles) > 0 {
		msg = "use --profile " + model.CommandArg(t.Profiles[0], "<profile>") + ", because " + msg
	}
	return msg
}
