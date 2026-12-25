package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// questionTTY reports whether the user can see a question on stderr; tests replace it.
var questionTTY = func(cmd *cobra.Command) bool { return isTerminal(cmd.ErrOrStderr()) }

var errNoLocalNode = errors.New("--local needs a node on this machine: start `knoll serve` with the runner on")

// placeTarget resolves where `den import` goes. --local makes KNOLL_PROFILE of no effect.
func placeTarget(ctx context.Context, local bool) (*apiclient.Target, error) {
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

// placer picks the node of `den import`. A local den has no team, so on a node with team links it
// asks first, or warns when it cannot ask.
type placer struct {
	cmd  *cobra.Command
	t    *apiclient.Target
	goos string // the printed commands are for its shell
	file string
	req  model.ImportDenRequest
	ask  bool // a terminal answers, and stdin is not the archive

	apiclient.TeamSet // Profile is --profile or KNOLL_PROFILE; a --url target has none
	list              model.NodeList
	nodes             []model.NodeSummary // of list
}

func (pl *placer) node(ctx context.Context, local bool) (*model.NodeSummary, error) {
	pl.ask = pl.file != "-" && !cli.json && inputTTY(pl.cmd) && questionTTY(pl.cmd)
	hub, err := pl.t.IsLocalHub(ctx)
	switch {
	case cli.team != "" && apiclient.IsNotFound(err): // a relay looks for the team first
		return nil, fmt.Errorf("team %q is not known at --url: %w. Use the id or the slug of a team that you are in", cli.team, err)
	case err != nil && (local || cli.team != ""):
		return nil, fmt.Errorf("check the hub at --url: %w", err)
	case local && !hub:
		return nil, errNoLocalNode
	}
	if pl.list, err = pl.t.Client.NodeList(ctx); err != nil {
		return nil, err
	}
	pl.nodes = pl.list.Nodes
	if local {
		if i := slices.IndexFunc(pl.nodes, func(n model.NodeSummary) bool { return n.Local }); i >= 0 {
			return &pl.nodes[i], nil
		}
		return nil, errNoLocalNode
	}
	if !hub {
		return pl.choose(ctx, pl.ask)
	}
	if pl.AtURL = pl.t.Kind == apiclient.TargetURL; !pl.AtURL {
		pl.Profile = profileName()
	}
	// An import that works without the links must not fail on them.
	links, _ := pl.t.Client.Links(ctx)
	pl.AddLinks(links)
	if cli.team != "" {
		if err := pl.addProfiles(ctx); err != nil {
			return nil, err
		}
		return pl.teamNode(ctx)
	}
	unclear := len(pl.Teams) > 0 && cli.node == "" && pl.Profile == ""
	if unclear && pl.ask {
		if pl.addProfiles(ctx) != nil {
			pl.addKnown()
		}
		return pl.askNode(ctx)
	}
	n, err := pl.choose(ctx, pl.ask)
	if err == nil && n.Local && unclear {
		pl.addKnown()
		pl.warnLocal()
	}
	return n, err
}

// choose is chooseNode in the list of pl.
func (pl *placer) choose(ctx context.Context, ask bool) (*model.NodeSummary, error) {
	return chooseNode(ctx, pl.cmd, pl.t.Client, pl.list, ask)
}

// addProfiles adds the teams of the profiles and of the nodes.
func (pl *placer) addProfiles(ctx context.Context) error {
	if err := pl.AddProfiles(ctx, pl.t.Client); err != nil {
		return err
	}
	pl.AddNodes(pl.list)
	return nil
}

// addKnown adds what this command knows without a wait for a relay. The profiles of a hub at --url are in its own home.
func (pl *placer) addKnown() {
	var ps []model.Profile
	all := pl.list.Missing != nil // the node list names each profile that did not answer
	if pl.t.Store != nil {
		list, err := pl.t.Store.List()
		all = err == nil
		for _, p := range list {
			ps = append(ps, p.Profile)
		}
	}
	if !all {
		ps = append(ps, model.Profile{Name: model.AllProfiles})
	}
	pl.AddKnown(ps, pl.list)
}

// askNode asks for the node: those that can create now, then each linked team that none of them is in.
func (pl *placer) askNode(ctx context.Context) (*model.NodeSummary, error) {
	can := apiclient.CreateNodes(pl.nodes)
	machine := "this machine"
	var lines []string
	for _, n := range can {
		line := model.Quoted(n.Name, maxLabel) + "  " + nodeWhere(n)
		if n.Local {
			machine = model.Quoted(n.Name, maxLabel)
			line += " · local den in no team: team secrets cannot attach"
		}
		lines = append(lines, line)
	}
	var open []*apiclient.LinkedTeam
	for _, t := range pl.Teams {
		if t.Link != nil && !slices.ContainsFunc(can, t.Has) {
			why, _ := pl.problem(t)
			open, lines = append(open, t), append(lines, machine+"  "+t.String()+" · not usable now: "+why)
		}
	}
	if len(can) == 0 || len(lines) < 2 {
		return pl.choose(ctx, false)
	}
	i, err := pickLine(ctx, pl.cmd, lines)
	if err != nil {
		return nil, err
	}
	if i >= len(can) {
		_, err = pl.problem(open[i-len(can)])
		return nil, err
	}
	return &can[i], nil
}

// teamNode is the node of --team: with several and no question, this machine through that team.
func (pl *placer) teamNode(ctx context.Context) (*model.NodeSummary, error) {
	t, err := pl.findTeam()
	if err != nil {
		return nil, err
	}
	nodes := slices.DeleteFunc(slices.Clone(pl.nodes), func(n model.NodeSummary) bool { return !pl.Has(t, n) })
	can := apiclient.CreateNodes(nodes)
	if len(nodes) == 0 || cli.node == "" && len(can) == 0 {
		_, err := pl.problem(t)
		return nil, err
	}
	if cli.node == "" && !pl.ask && t.Link != nil {
		self := func(n model.NodeSummary) bool { return n.Via == "self" && n.ID == t.Link.NodeID }
		i := slices.IndexFunc(can, func(n model.NodeSummary) bool { return self(n) && n.Profile == pl.Current })
		if i < 0 { // the current profile is not in the team
			i = slices.IndexFunc(can, self)
		}
		if i >= 0 {
			return &can[i], nil
		}
	}
	return chooseNode(ctx, pl.cmd, pl.t.Client.InTeam(&pl.TeamSet, t), pl.list, pl.ask)
}

// findTeam is the team of --team, with the texts of `den import` for a value that selects none.
func (pl *placer) findTeam() (*apiclient.LinkedTeam, error) {
	t, err := pl.Find(cli.team)
	e, ok := errors.AsType[*apiclient.TeamError](err)
	switch {
	case !ok:
		return t, err
	case e.Problem == apiclient.TeamUnknown:
		return nil, pl.unknownTeam()
	case e.Problem == apiclient.TeamSeveral:
		return nil, pl.severalTeams(e)
	case e.Problem == apiclient.TeamOnRelays:
		return nil, textError(e.OneID() + ". Knoll made no den and sent no data. Use " + e.UseID() + ":\n  " +
			strings.Join(e.Choices(), "\n  "))
	}
	return nil, pl.nextSteps(e.Teams[0], fmt.Sprintf("it is not clear which team %q is", cli.team), pl.linkedOnly()+pl.silentSteps(pl.Silent))
}
