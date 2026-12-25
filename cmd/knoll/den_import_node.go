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

// importer picks the node of `den import`. A local den has no team, so on a node with team links it
// asks first, or warns when it cannot ask.
type importer struct {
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
	if im.list, err = im.t.Client.NodeList(ctx); err != nil {
		return nil, err
	}
	im.nodes = im.list.Nodes
	if local {
		if i := slices.IndexFunc(im.nodes, func(n model.NodeSummary) bool { return n.Local }); i >= 0 {
			return &im.nodes[i], nil
		}
		return nil, errNoLocalNode
	}
	if !hub {
		return im.choose(ctx, im.ask)
	}
	if im.AtURL = im.t.Kind == apiclient.TargetURL; !im.AtURL {
		im.Profile = profileName()
	}
	// An import that works without the links must not fail on them.
	links, _ := im.t.Client.Links(ctx)
	im.AddLinks(links)
	if cli.team != "" {
		if err := im.addProfiles(ctx); err != nil {
			return nil, err
		}
		return im.teamNode(ctx)
	}
	unclear := len(im.Teams) > 0 && cli.node == "" && im.Profile == ""
	if unclear && im.ask {
		if im.addProfiles(ctx) != nil {
			im.addKnown()
		}
		return im.askNode(ctx)
	}
	n, err := im.choose(ctx, im.ask)
	if err == nil && n.Local && unclear {
		im.addKnown()
		im.warnLocal()
	}
	return n, err
}

// choose is chooseNode in the list of im.
func (im *importer) choose(ctx context.Context, ask bool) (*model.NodeSummary, error) {
	return chooseNode(ctx, im.cmd, im.t.Client, im.list, ask)
}

// addProfiles adds the teams of the profiles and of the nodes.
func (im *importer) addProfiles(ctx context.Context) error {
	if err := im.AddProfiles(ctx, im.t.Client); err != nil {
		return err
	}
	im.AddNodes(im.list)
	return nil
}

// addKnown adds what this command knows without a wait for a relay. The profiles of a hub at --url are in its own home.
func (im *importer) addKnown() {
	var ps []model.Profile
	all := im.list.Missing != nil // the node list names each profile that did not answer
	if im.t.Store != nil {
		list, err := im.t.Store.List()
		all = err == nil
		for _, p := range list {
			ps = append(ps, p.Profile)
		}
	}
	if !all {
		ps = append(ps, model.Profile{Name: model.AllProfiles})
	}
	im.AddKnown(ps, im.list)
}

// askNode asks for the node: those that can create now, then each linked team that none of them is in.
func (im *importer) askNode(ctx context.Context) (*model.NodeSummary, error) {
	can := apiclient.CreateNodes(im.nodes)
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
	for _, t := range im.Teams {
		if t.Link != nil && !slices.ContainsFunc(can, t.Has) {
			why, _ := im.problem(t)
			open, lines = append(open, t), append(lines, machine+"  "+t.String()+" · not usable now: "+why)
		}
	}
	if len(can) == 0 || len(lines) < 2 {
		return im.choose(ctx, false)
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
	nodes := slices.DeleteFunc(slices.Clone(im.nodes), func(n model.NodeSummary) bool { return !im.Has(t, n) })
	can := apiclient.CreateNodes(nodes)
	if len(nodes) == 0 || cli.node == "" && len(can) == 0 {
		_, err := im.problem(t)
		return nil, err
	}
	if cli.node == "" && !im.ask && t.Link != nil {
		self := func(n model.NodeSummary) bool { return n.Via == "self" && n.ID == t.Link.NodeID }
		i := slices.IndexFunc(can, func(n model.NodeSummary) bool { return self(n) && n.Profile == im.Current })
		if i < 0 { // the current profile is not in the team
			i = slices.IndexFunc(can, self)
		}
		if i >= 0 {
			return &can[i], nil
		}
	}
	return chooseNode(ctx, im.cmd, im.t.Client.InTeam(&im.TeamSet, t), im.list, im.ask)
}

// findTeam is the team of --team, with the texts of `den import` for a value that selects none.
func (im *importer) findTeam() (*apiclient.LinkedTeam, error) {
	t, err := im.Find(cli.team)
	e, ok := errors.AsType[*apiclient.TeamError](err)
	switch {
	case !ok:
		return t, err
	case e.Problem == apiclient.TeamUnknown:
		return nil, im.unknownTeam()
	case e.Problem == apiclient.TeamSeveral:
		return nil, im.severalTeams(e)
	case e.Problem == apiclient.TeamOnRelays:
		return nil, importText(e.OneID() + ". Knoll made no den and sent no data. Use " + e.UseID() + ":\n  " +
			strings.Join(e.Choices(), "\n  "))
	}
	return nil, im.nextSteps(e.Teams[0], fmt.Sprintf("it is not clear which team %q is", cli.team), im.linkedOnly()+im.silentSteps(im.Silent))
}
