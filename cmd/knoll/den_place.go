package main

import (
	"cmp"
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

const localUsage = "make the den on this machine with no team: team secrets cannot attach to it"

var errNoLocalNode = errors.New("--local needs a node on this machine: start `knoll serve` with the runner on")

// placeTarget resolves where `den create` and `den import` go. --local makes KNOLL_PROFILE of no effect.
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

// placer picks the node of `den create` and `den import`. A local den has no team, so on a node that is in a
// team it asks first, or warns when it cannot ask.
type placer struct {
	placeWords
	cmd  *cobra.Command
	t    *apiclient.Target
	goos string // the printed commands are for its shell
	file string // the archive of `den import`
	ask  bool   // the command may ask for one of several nodes

	apiclient.TeamSet // Profile is --profile or KNOLL_PROFILE; a --url target has none
	list              model.NodeList
	nodes             []model.NodeSummary // of list
}

func (pl *placer) node(ctx context.Context, local bool) (*model.NodeSummary, error) {
	hub, err := pl.t.IsLocalHub(ctx)
	switch {
	case cli.team != "" && apiclient.IsNotFound(err): // a relay looks for the team first
		return nil, fmt.Errorf("team %q is not known at --url: %w. Use the id or the slug of a team that you are in", cli.team, err)
	case err != nil && (local || cli.team != ""):
		return nil, fmt.Errorf("check the hub at --url: %w", err)
	case local && !hub:
		return nil, errNoLocalNode
	}
	unclear := false // the user must know where the den goes
	if hub && !local {
		if pl.AtURL = pl.t.Kind == apiclient.TargetURL; !pl.AtURL {
			pl.Profile = profileName()
		}
		err := pl.ReadLinks(ctx, pl.t.Client)
		if cli.team != "" {
			if err != nil { // the value can mean the team of a link
				return nil, fmt.Errorf("Knoll cannot read the links of this node: %w", err)
			}
			if perr, err := pl.readProfiles(ctx); err != nil || perr != nil {
				return nil, cmp.Or(err, perr)
			}
			return pl.teamNode(ctx)
		}
		pl.AddHost()
		unclear = len(pl.Teams) > 0 && cli.node == "" && pl.Profile == ""
	}
	if unclear && pl.ask && questionTTY(pl.cmd) {
		perr, err := pl.readProfiles(ctx)
		if err != nil {
			return nil, err
		}
		if perr != nil {
			pl.addKnown()
		}
		return pl.askNode(ctx)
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

// readProfiles reads the nodes, and the teams that the profiles are in. err is about the nodes.
func (pl *placer) readProfiles(ctx context.Context) (profilesErr, err error) {
	pl.list, profilesErr, err = pl.ReadProfiles(ctx, pl.t.Client, cli.team)
	pl.nodes = pl.list.Nodes
	return profilesErr, err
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

// findTeam is the team of --team, with the texts of the command for a value that selects none.
func (pl *placer) findTeam() (*apiclient.LinkedTeam, error) {
	t, err := pl.Find(cli.team)
	e, ok := errors.AsType[*apiclient.TeamError](err)
	if ok && e.Problem == apiclient.TeamUnknown && pl.AddHost() {
		t, err = pl.Find(cli.team)
		e, ok = errors.AsType[*apiclient.TeamError](err)
	}
	switch {
	case !ok:
		return t, err
	case e.Problem == apiclient.TeamUnknown:
		return nil, pl.unknownTeam()
	case e.Problem == apiclient.TeamSeveral:
		return nil, pl.severalTeams(e)
	case e.Problem == apiclient.TeamOnRelays:
		return nil, placeError(apiclient.ErrorCode(e), e.OneID(), ". "+pl.nothing+". Use "+e.UseID()+":\n  "+strings.Join(e.Choices(), "\n  "))
	}
	return nil, pl.nextSteps(e.Teams[0], apiclient.ErrorCode(e), fmt.Sprintf("it is not clear which team %q is", cli.team), pl.linkedOnly()+pl.silentSteps(pl.Silent))
}
