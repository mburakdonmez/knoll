package mcp

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// localDenHint is the part of a tool description about local dens.
const localDenHint = "Without `node`, it can make a local den: a den in no team, to which team secrets cannot attach. When this machine is in a team, the result says so."

// maxRelayURL is the longest relay URL in a note, in characters.
const maxRelayURL = 200

// addLocalNote adds a text to the result of tool when it made a local den on a node that is in a team, and the
// caller gave no node. A failure to read the teams adds nothing, and one limit covers all requests: the den is there.
// A relay that does not say that it is a local hub gets no note.
func addLocalNote(ctx context.Context, t *apiclient.Target, res *sdk.CallToolResult, tool, node string, n *model.NodeSummary) {
	if node != "" || !n.Local {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, apiclient.TeamsTimeout)
	defer cancel()
	if !t.LocalHub(ctx) {
		return
	}
	s := &apiclient.TeamSet{}
	_ = s.ReadLinks(ctx, t.Client)
	s.AddHost()
	if len(s.Teams) == 0 {
		return
	}
	var teams, signIns, notes []string
	add := func(list *[]string, text string) {
		if !slices.Contains(*list, text) {
			*list = append(*list, text)
		}
	}
	for _, t := range s.Teams[:min(len(s.Teams), apiclient.MaxTeams)] {
		text, relay, plainHTTP := noteTeam(t)
		teams = append(teams, text)
		switch {
		case relay == "" && t.Host():
			add(&notes, " The URL of the relay of this machine is in the settings of `knoll serve` (--public-url or --relay-listen).")
		case relay == "":
			add(&notes, " For a relay with no command here, `knoll link ls` shows the URL.")
		case plainHTTP:
			add(&signIns, "`knoll login --relay "+relay+" --insecure-relay`")
			add(&notes, " For a relay with plain HTTP, sign in only on a network that you trust. `knoll serve` must also run with --insecure-relay or KNOLL_INSECURE_RELAY=1.")
		default:
			add(&signIns, "`knoll login --relay "+relay+"`")
		}
	}
	check := "`knoll profile ls --check`"
	if slices.ContainsFunc(s.Teams, func(t *apiclient.LinkedTeam) bool { return !t.Host() }) {
		check += " (for a link also with `knoll link ls`)"
	}
	signIn := "the user must sign in to its relay"
	if len(signIns) > 0 {
		signIn += ": " + strings.Join(signIns, ", ")
	}
	res.Content = append(res.Content, &sdk.TextContent{Text: fmt.Sprintf("This den is local: it is in no team, and team secrets cannot attach to it. "+
		"That is correct when the task needs no team. This machine is in %s. "+
		"People in a team can see its dens, so ask the user before you make the den in a team or delete a den. "+
		"To make a den in a team, call %s with another name and with `node`: a ref from list_nodes of a node in that team. "+
		"If list_nodes has no such node, ask the user to check the relay with %s. "+
		"If the relay answers and no signed-in profile is in the team, %s.%s",
		strings.Join(teams, ", ")+apiclient.MoreTeams(len(s.Teams)), tool, check, signIn, strings.Join(notes, ""))})
}

// noteTeam names t in a note, and gives its relay URL for a sign-in, or "". An agent can put each value into a
// command, so it has no value that a shell can read in another way.
func noteTeam(t *apiclient.LinkedTeam) (text, relay string, plainHTTP bool) {
	text = "a team"
	if name := cmp.Or(t.Name, t.ID); !strings.ContainsAny(name, "$`") { // they work in the quotes of Quoted too
		text = "team " + model.Quoted(name, model.MaxLabel)
	}
	var facts []string
	if model.PlainArg(t.ID) && len(t.ID) <= model.MaxLabel {
		facts = append(facts, "id "+t.ID)
	}
	if relay, plainHTTP = apiclient.SignInURL(t.Relay); len(relay) > maxRelayURL || strings.Trim(relay, model.PlainChars) != "" {
		relay = ""
	}
	if relay != "" {
		facts = append(facts, "relay "+relay)
	}
	if !t.Link.Connected {
		facts = append(facts, "offline")
	}
	if len(facts) > 0 {
		text += " (" + strings.Join(facts, ", ") + ")"
	}
	return text, relay, plainHTTP
}
