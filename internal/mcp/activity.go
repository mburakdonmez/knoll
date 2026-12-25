package mcp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	defaultActivityLimit = 50
	maxActivityLimit     = 1000
	maxAgentName         = 40
)

type agentKey struct{}

// withAgent puts the cleaned MCP client name of the session (from
// initialize) into the context of every request.
func withAgent(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if ss, ok := req.GetSession().(*sdk.ServerSession); ok {
			if p := ss.InitializeParams(); p != nil && p.ClientInfo != nil {
				ctx = context.WithValue(ctx, agentKey{}, cleanAgent(p.ClientInfo.Name))
			}
		}
		return next(ctx, method, req)
	}
}

// asAgent makes the calls of src report the MCP server and the agent, so
// activity logs show the agent as the actor.
func asAgent(src ClientSource) ClientSource {
	return func(ctx context.Context) (*apiclient.Target, error) {
		t, err := src(ctx)
		if err != nil {
			return nil, err
		}
		agent, _ := ctx.Value(agentKey{}).(string)
		return t.WithProgram("mcp", agent), nil
	}
}

// cleanAgent turns an MCP client name into an X-Knoll-Agent value:
// lowercase, [a-z0-9._:-] (other runs become "-"), at most 40 characters.
func cleanAgent(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == ':', r == '-':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	s := b.String()
	if len(s) > maxAgentName {
		s = s[:maxAgentName]
	}
	return strings.TrimRight(s, "-")
}

type activityInput struct {
	Node     string `json:"node,omitempty" jsonschema:"Node ref, id or name. Optional: without it the den is looked up on every node; a name on several nodes needs it."`
	Den      string `json:"den" jsonschema:"Den id or name."`
	Since    string `json:"since,omitempty" jsonschema:"Optional: only entries after this time: a duration back from now (30m, 2h, 7d) or an RFC 3339 time."`
	Group    string `json:"group,omitempty" jsonschema:"Optional: only these groups, comma separated: lifecycle, commands, files, ports, display, secrets, input, log."`
	Actor    string `json:"actor,omitempty" jsonschema:"Optional: only entries of actors whose label, email or id contains this text."`
	Query    string `json:"query,omitempty" jsonschema:"Optional: only entries whose action, target, text or details contain this text."`
	Limit    int    `json:"limit,omitempty" jsonschema:"Optional: the newest N entries. Default 50, max 1000."`
	Detailed bool   `json:"detailed,omitempty" jsonschema:"Optional: add detailed entries (terminal and display input, clipboard). Needs manage on the den."`
}

// activityResult is what get_den_activity returns.
type activityResult struct {
	Den     string                `json:"den"`
	NodeRef string                `json:"node_ref"`
	Events  []model.ActivityEvent `json:"events"`
	Before  int64                 `json:"before,omitempty"`
	Latest  int64                 `json:"latest"`
}

func registerActivity(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_den_activity",
		Description: "Get the activity log of a den, newest first: who did what and when (lifecycle, commands, files, ports, display, secrets). " +
			"Each entry has time, group, action (for example exec.run, file.upload), actor.label, result, text and details. " +
			"Your own calls show as agent:<your name>. `before` is the seq to pass for older entries.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[activityInput](func(p map[string]*jsonschema.Schema) {
			p["limit"].Minimum = new(1.0)
			p["limit"].Maximum = new(float64(maxActivityLimit))
		}),
	}, bind(src, getDenActivity))
}

func getDenActivity(ctx context.Context, c *apiclient.Client, in activityInput) (*sdk.CallToolResult, any, error) {
	since, err := apiclient.ParseSince(in.Since, time.Now())
	if err != nil {
		return nil, nil, err
	}
	q := apiclient.ActivityQuery{Limit: in.Limit, Since: since, Actor: in.Actor, Query: in.Query, Detailed: in.Detailed}
	if q.Limit <= 0 {
		q.Limit = defaultActivityLimit
	}
	q.Limit = min(q.Limit, maxActivityLimit)
	for _, g := range strings.Split(in.Group, ",") {
		if g = strings.TrimSpace(g); g != "" {
			q.Groups = append(q.Groups, g)
		}
	}
	n, b, err := c.FindDen(ctx, in.Node, in.Den, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	node := apiclient.NodeRef(n)
	page, err := c.Activity(ctx, node, b.ID, q)
	if in.Detailed && apiclient.IsForbidden(err) {
		// Not wrapped: explain would add the generic forbidden hint.
		return nil, nil, fmt.Errorf("%s. Detailed entries need manage on the den: call again without detailed", err)
	}
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(activityResult{Den: b.Name, NodeRef: node, Events: page.Events, Before: page.Before, Latest: page.Latest})
	return res, nil, err
}
