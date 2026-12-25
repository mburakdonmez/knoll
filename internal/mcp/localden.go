package mcp

import (
	"cmp"
	"context"
	"fmt"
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
// caller gave no node. A failure to read the teams adds nothing: the den is there.
func addLocalNote(ctx context.Context, c *apiclient.Client, res *sdk.CallToolResult, tool, node string, n *model.NodeSummary) {
	if node != "" || !n.Local {
		return
	}
	s := &apiclient.TeamSet{}
	s.ReadLinks(ctx, c)
	s.AddHost()
	if len(s.Teams) == 0 {
		return
	}
	teams := make([]string, len(s.Teams))
	for i, t := range s.Teams {
		relay, _ := apiclient.NormalizeRelayURL(t.Relay, true) // this drops a user name and a password
		teams[i] = fmt.Sprintf("team %s (id %s, relay %s)", model.Quoted(cmp.Or(t.Name, t.ID), model.MaxLabel), model.Word(t.ID, model.MaxLabel), model.Word(relay, maxRelayURL))
	}
	res.Content = append(res.Content, &sdk.TextContent{Text: fmt.Sprintf("This den is local: it is in no team, and team secrets cannot attach to it. "+
		"This machine is in %s. To make a den in a team, call %s with `node`: a ref from list_nodes of a node in that team. "+
		"This den stays, so use another name or delete it first. "+
		"If list_nodes has no node of the team, no signed-in profile is in the team, or its relay did not answer. "+
		"Then ask the user to sign in with `knoll login --relay <relay URL>`, and call list_nodes again.", strings.Join(teams, ", "), tool)})
}
