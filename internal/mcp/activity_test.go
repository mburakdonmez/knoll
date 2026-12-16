package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
)

// connectAs runs an MCP server with c and connects a client named name.
func connectAs(t *testing.T, ctx context.Context, c *apiclient.Client, name string) *sdk.ClientSession {
	t.Helper()
	srv := knollmcp.New(knollmcp.Static(c))
	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: name}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestDenActivityTool(t *testing.T) {
	hub, _, ctx := setup(t)
	hub.AddActivity("aaaaaaaaaaaa",
		model.ActivityEvent{Group: model.ActivityGroupLifecycle, Action: "den.start", Text: "Started"},
		model.ActivityEvent{Group: model.ActivityGroupCommands, Action: "exec.run", Target: "make test", Text: "Ran make test"},
		model.ActivityEvent{Group: model.ActivityGroupInput, Action: "terminal.input", Detailed: true, Text: "ls"},
	)
	cs := connectAs(t, ctx, apiclient.New(hub.URL(), "tok"), "Claude Code/1.0 (beta)")

	res := call(t, ctx, cs, "get_den_activity", map[string]any{"den": "desk"})
	var out struct {
		Den     string                `json:"den"`
		NodeRef string                `json:"node_ref"`
		Events  []model.ActivityEvent `json:"events"`
		Latest  int64                 `json:"latest"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &out) != nil || out.Den != "desk" || len(out.Events) != 2 ||
		out.Events[0].Action != "exec.run" || out.Latest != 3 {
		t.Fatalf("basic: %s", text(res))
	}
	res = call(t, ctx, cs, "get_den_activity", map[string]any{"den": "desk", "detailed": true, "group": "input, commands", "limit": 1})
	if res.IsError || json.Unmarshal([]byte(text(res)), &out) != nil || len(out.Events) != 1 || out.Events[0].Action != "terminal.input" {
		t.Fatalf("detailed: %s", text(res))
	}
	if res = call(t, ctx, cs, "get_den_activity", map[string]any{"den": "desk", "since": "soon"}); !res.IsError {
		t.Fatalf("bad since must fail: %s", text(res))
	}

	callers := hub.ActivityCallers()
	if len(callers) == 0 || callers[len(callers)-1] != "mcp/claude-code-1.0-beta" {
		t.Fatalf("callers %q", callers)
	}
}

func TestDenActivityDetailedNeedsManage(t *testing.T) {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddUser("bob@example.com", "password2")
	ops := hub.AddTeam("ops", "ann@example.com")
	hub.AddMember(ops, "bob@example.com", model.RoleViewer)
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: ops, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	_, _, ctx := setup(t)
	cs := connectAs(t, ctx, apiclient.New(hub.URL(), hub.Session("bob@example.com")).WithTeam(ops), "cursor")

	if res := call(t, ctx, cs, "get_den_activity", map[string]any{"den": "dev"}); res.IsError {
		t.Fatalf("basic as viewer: %s", text(res))
	}
	res := call(t, ctx, cs, "get_den_activity", map[string]any{"den": "dev", "detailed": true})
	if !res.IsError || !strings.Contains(text(res), "Detailed entries need manage") || strings.Contains(text(res), "ask a manager") {
		t.Fatalf("detailed as viewer: %s", text(res))
	}
}
