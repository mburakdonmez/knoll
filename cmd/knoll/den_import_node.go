package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// teamsTimeout bounds the wait for the teams of the profiles.
var teamsTimeout = 10 * time.Second

// questionTTY reports whether the user can see a question on stderr; tests replace it.
var questionTTY = func(cmd *cobra.Command) bool { return isTerminal(cmd.ErrOrStderr()) }

var errNoLocalNode = errors.New("--local needs a node on this machine: start `knoll serve` with the runner on")

// importTarget resolves where `den import` goes. --local makes KNOLL_PROFILE of no effect.
func importTarget(ctx context.Context, local bool) (*apiclient.Target, error) {
	o, err := options()
	if err != nil {
		return nil, err
	}
	if local {
		if cli.team != "" || cli.profile != "" || cli.node != "" {
			return nil, errors.New("--local makes the den on this machine with no team: do not use it with --team, --profile or --node")
		}
		o.Profile = ""
	}
	o.AllNodes = cli.team != "" // teamNode finds those of the team
	t, err := apiclient.Resolve(ctx, o)
	if local && errors.Is(err, apiclient.ErrNoTarget) {
		return nil, errNoLocalNode
	}
	return t, err
}

// importTeam is a relay team that a signed-in profile is in, or that this node has a link to.
// Its id names it: a relay makes random ids, and one relay can have several URLs.
type importTeam struct {
	relay, id, slug, name string
	profiles              []string        // the signed-in profiles in it
	link                  *model.NodeLink // the link of this node, or nil
}

// String names the team and its relay. The quotes keep the name apart from the words around it.
func (t *importTeam) String() string {
	text := "team " + quoted(cmp.Or(t.name, t.id), maxLabel)
	if host := relayHost(t.relay); host != "" {
		text += " on " + word(host, maxLabel)
	}
	return text
}

// copyID is the id for a line to copy, or "" when it is too long or has a control character.
func (t *importTeam) copyID() string {
	if label(t.id) != t.id {
		return ""
	}
	return t.id
}

// isTeamID reports whether s has the form of the ids that a relay makes: 16 hex characters.
func isTeamID(s string) bool { return len(s) == 16 && strings.Trim(s, "0123456789abcdef") == "" }

func (t *importTeam) has(n model.NodeSummary) bool { return !n.Local && n.TeamID == t.id }

// silentProfile is a profile that gave no teams.
type silentProfile struct {
	model.Profile
	refused error // the error of its relay; nil when the relay did not answer or the session ended
}

// importer picks the node of `den import`. A local den has no team, so on a node with team links it
// asks first, or warns when it cannot ask.
type importer struct {
	cmd  *cobra.Command
	t    *apiclient.Target
	goos string // the printed commands are for its shell
	file string
	req  model.ImportDenRequest
	ask  bool // a terminal answers, and stdin is not the archive

	profile string // --profile or KNOLL_PROFILE; a --url target has none
	current string // profile, else the current one of the hub
	nodes   []model.NodeSummary
	teams   []*importTeam
	relays  map[string]string // the relay URL of each profile
	silent  []silentProfile
}

func (im *importer) node(ctx context.Context, local bool) (*model.NodeSummary, error) {
	im.ask = im.file != "-" && !cli.json && inputTTY(im.cmd) && questionTTY(im.cmd)
	hub, err := im.t.IsLocalHub(ctx)
	switch {
	case cli.team != "" && apiclient.IsNotFound(err): // a relay looks for the team first
		return nil, fmt.Errorf("team %q is not known at --url: %w. Use the id or the slug of a team that you are in", cli.team, err)
	case err != nil && (local || cli.team != ""):
		return nil, fmt.Errorf("check the hub at --url: %w", err)
	case local && !hub:
		return nil, errNoLocalNode
	}
	if im.nodes, err = im.t.Client.Nodes(ctx); err != nil {
		return nil, err
	}
	if local {
		if i := slices.IndexFunc(im.nodes, func(n model.NodeSummary) bool { return n.Local }); i >= 0 {
			return &im.nodes[i], nil
		}
		return nil, errNoLocalNode
	}
	if !hub {
		return chooseNode(ctx, im.cmd, im.nodes, im.ask)
	}
	if im.t.Kind != apiclient.TargetURL {
		im.profile = profileName()
	}
	// An import that works without the links must not fail on them.
	links, _ := im.t.Client.Links(ctx)
	im.addLinks(links)
	if cli.team != "" {
		if err := im.addProfiles(ctx); err != nil {
			return nil, err
		}
		return im.teamNode(ctx)
	}
	unclear := len(im.teams) > 0 && cli.node == "" && im.profile == ""
	if unclear && im.ask {
		_ = im.addProfiles(ctx) // without the profiles, each linked team asks for a sign-in
		return im.askNode(ctx)
	}
	n, err := chooseNode(ctx, im.cmd, im.nodes, im.ask)
	if err == nil && n.Local && unclear {
		im.warnLocal()
	}
	return n, err
}

// team returns the team with this id, and adds it when it is new. An empty id is no team: a link from an old
// config has none until its relay answers.
func (im *importer) team(id string) *importTeam {
	if i := slices.IndexFunc(im.teams, func(t *importTeam) bool { return t.id == id }); i >= 0 {
		return im.teams[i]
	}
	t := &importTeam{id: id}
	if id != "" {
		im.teams = append(im.teams, t)
	}
	return t
}

// addLinks adds the teams of the links. Of several links to one team, one that is connected counts.
func (im *importer) addLinks(links []model.NodeLink) {
	for i, l := range links {
		if t := im.team(l.TeamID); t.link == nil || l.Connected || !t.link.Connected {
			t.relay, t.name, t.link = l.RelayURL, l.TeamName, &links[i]
		}
	}
}

// addProfiles adds the teams of the profiles. A profile that lists a node of a team is in it, also when
// its list of teams fails.
func (im *importer) addProfiles(ctx context.Context) error {
	ps, err := im.t.Client.Profiles(ctx)
	if err != nil {
		return err
	}
	teams, errs := make([][]model.Team, len(ps)), make([]error, len(ps))
	tctx, cancel := context.WithTimeout(ctx, teamsTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range ps {
		if p.Valid {
			wg.Go(func() { teams[i], errs[i] = im.t.Client.ProfileTeams(tctx, p.Name) })
		}
	}
	wg.Wait()
	im.current, im.relays = im.profile, map[string]string{}
	for i, p := range ps {
		if p.Current {
			im.current = cmp.Or(im.current, p.Name)
		}
		im.relays[p.Name] = p.RelayURL
		if errors.Is(errs[i], context.DeadlineExceeded) {
			p.Valid, errs[i] = false, nil
		}
		if !p.Valid || errs[i] != nil {
			im.silent = append(im.silent, silentProfile{p, errs[i]})
		}
		for _, tm := range teams[i] {
			t := im.team(tm.ID)
			t.relay, t.slug, t.name = p.RelayURL, tm.Slug, tm.Name
			t.profiles = append(t.profiles, p.Name)
		}
	}
	for _, n := range im.nodes {
		if t := im.team(n.TeamID); !slices.Contains(t.profiles, n.Profile) {
			t.relay, t.name = cmp.Or(t.relay, im.relays[n.Profile]), cmp.Or(t.name, n.TeamName)
			t.profiles = append(t.profiles, n.Profile)
		}
	}
	return ctx.Err()
}

// askNode asks for the node: those that can create now, then each linked team that none of them is in.
func (im *importer) askNode(ctx context.Context) (*model.NodeSummary, error) {
	can := apiclient.CreateNodes(im.nodes)
	machine := "this machine"
	var lines []string
	for _, n := range can {
		line := label(n.Name) + "  " + nodeWhere(n)
		if n.Local {
			machine = label(n.Name)
			line += " · local den in no team: team secrets cannot attach"
		}
		lines = append(lines, line)
	}
	var open []*importTeam
	for _, t := range im.teams {
		if t.link != nil && !slices.ContainsFunc(can, t.has) {
			why, _ := im.problem(t)
			open, lines = append(open, t), append(lines, machine+"  "+t.String()+" · not usable now: "+why)
		}
	}
	if len(can) == 0 || len(lines) < 2 {
		return chooseNode(ctx, im.cmd, im.nodes, false)
	}
	i, err := pickLine(ctx, im.cmd, lines)
	if err != nil {
		return nil, err
	}
	if i >= len(can) {
		_, err = im.problem(open[i-len(can)])
		return nil, err
	}
	return &can[i], nil
}

// teamNode is the node of --team: with several and no question, this machine through that team.
func (im *importer) teamNode(ctx context.Context) (*model.NodeSummary, error) {
	t, err := im.findTeam()
	if err != nil {
		return nil, err
	}
	nodes := slices.DeleteFunc(slices.Clone(im.nodes), func(n model.NodeSummary) bool {
		return !t.has(n) || im.profile != "" && n.Profile != im.profile
	})
	can := apiclient.CreateNodes(nodes)
	if len(nodes) == 0 || cli.node == "" && len(can) == 0 {
		_, err := im.problem(t)
		return nil, err
	}
	if cli.node == "" && !im.ask && t.link != nil {
		self := func(n model.NodeSummary) bool { return n.Via == "self" && n.ID == t.link.NodeID }
		i := slices.IndexFunc(can, func(n model.NodeSummary) bool { return self(n) && n.Profile == im.current })
		if i < 0 { // the current profile is not in the team
			i = slices.IndexFunc(can, self)
		}
		if i >= 0 {
			return &can[i], nil
		}
	}
	return chooseNode(ctx, im.cmd, nodes, im.ask)
}

// findTeam is the team of --team. It does not look at the nodes: a team that is not usable now is still the
// team that the user named. The archive holds private files, so a value that several teams have is an error.
func (im *importer) findTeam() (*importTeam, error) {
	var hits, selected []*importTeam
	for _, t := range im.teams {
		if t.id == cli.team || strings.EqualFold(t.slug, cli.team) || strings.EqualFold(t.name, cli.team) {
			hits = append(hits, t)
			if slices.Contains(t.profiles, im.profile) {
				selected = append(selected, t)
			}
		}
	}
	if len(selected) > 0 {
		hits = selected // else problem says that the selected profile is not in the team
	}
	// A name can look like an id, so the id wins.
	if i := slices.IndexFunc(hits, func(t *importTeam) bool { return isTeamID(cli.team) && t.id == cli.team }); i >= 0 {
		return hits[i], nil
	}
	switch {
	case len(hits) == 0:
		return nil, im.unknownTeam()
	case len(hits) > 1:
		return nil, im.severalTeams(hits)
	}
	// Outside the current profile, a team that no profile shows can have this value as its slug.
	t := hits[0]
	if im.profile == "" && len(t.profiles) > 0 && !slices.Contains(t.profiles, im.current) {
		if others := im.linkedOnly() + im.silentSteps(im.silent); others != "" {
			return nil, im.nextSteps(t, fmt.Sprintf("it is not clear which team %q is", cli.team), others)
		}
	}
	return t, nil
}
