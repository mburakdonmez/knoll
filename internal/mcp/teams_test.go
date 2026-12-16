package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// connect serves the MCP tools through profiles in home, like `knoll mcp --profile`.
func connect(t *testing.T, o apiclient.Options) (*sdk.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	t.Setenv("KNOLL_LISTEN", "127.0.0.1:1")
	srv := knollmcp.New(func(ctx context.Context) (*apiclient.Target, error) { return apiclient.Resolve(ctx, o) })
	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, ctx
}

func TestListTeamsProfilesAndErrors(t *testing.T) {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddUser("bob@example.com", "password2")
	ops := hub.AddTeam("ops", "ann@example.com")
	hub.AddMember(ops, "bob@example.com", model.RoleViewer)
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: ops, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning, Tags: []string{"prod"}})
	hub.SetMaxDens(1)

	home := t.TempDir()
	store, _ := profiles.Open(home)
	for _, e := range []profiles.Entry{
		{Profile: model.Profile{Name: "ann", RelayURL: hub.URL()}, Session: hub.Session("ann@example.com")},
		{Profile: model.Profile{Name: "bob", RelayURL: hub.URL(), Team: ops}, Session: hub.Session("bob@example.com")},
	} {
		if err := store.Put(e); err != nil {
			t.Fatal(err)
		}
	}

	cs, ctx := connect(t, apiclient.Options{Home: home, Profile: "bob"})
	res := call(t, ctx, cs, "list_teams", nil)
	var out struct {
		Teams []apiclient.ProfileTeam `json:"teams"`
	}
	if err := json.Unmarshal([]byte(text(res)), &out); err != nil {
		t.Fatalf("list_teams: %v %s", err, text(res))
	}
	if len(out.Teams) != 2 || out.Teams[0].Profile != "bob" {
		t.Fatalf("teams = %+v", out.Teams)
	}
	var cur *apiclient.ProfileTeam
	for i := range out.Teams {
		if out.Teams[i].Current {
			cur = &out.Teams[i]
		}
	}
	if cur == nil || cur.Slug != "ops" || cur.Role != model.RoleViewer {
		t.Fatalf("current team = %+v", cur)
	}

	res = call(t, ctx, cs, "list_dens", map[string]any{})
	if res.IsError || !strings.Contains(text(res), `"node_ref": "n1"`) || !strings.Contains(text(res), `"prod"`) {
		t.Fatalf("list_dens through the profile's team: %s", text(res))
	}

	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "shell", "node": "box"})
	if !res.IsError || !strings.Contains(text(res), "allows 1 dens") || !strings.Contains(text(res), "quota_exceeded") || !strings.Contains(text(res), "plan") {
		t.Fatalf("quota error lost its API message: %s", text(res))
	}

	// The ann profile's default team is her first one; ops nodes are not there.
	cs, ctx = connect(t, apiclient.Options{Home: home, Profile: "ann", Team: "ops"})
	res = call(t, ctx, cs, "list_nodes", nil)
	if res.IsError || !strings.Contains(text(res), `"name": "box"`) {
		t.Fatalf("--team ops: %s", text(res))
	}
}

func TestListTeamsShowsThePlanOnlyWithPlansOn(t *testing.T) {
	for _, tt := range []struct {
		name     string
		plansOff bool
	}{{"plans on", false}, {"plans off", true}} {
		t.Run(tt.name, func(t *testing.T) {
			hub := apiclienttest.New(t, "")
			hub.AddUser("ann@example.com", "password1")
			if tt.plansOff {
				hub.SetPlansOff()
			}
			home := t.TempDir()
			store, _ := profiles.Open(home)
			if err := store.Put(profiles.Entry{Profile: model.Profile{Name: "ann", RelayURL: hub.URL()}, Session: hub.Session("ann@example.com")}); err != nil {
				t.Fatal(err)
			}
			cs, ctx := connect(t, apiclient.Options{Home: home, Profile: "ann"})
			res := call(t, ctx, cs, "list_teams", nil)
			var out struct {
				Teams []map[string]json.RawMessage `json:"teams"`
			}
			if err := json.Unmarshal([]byte(text(res)), &out); err != nil || len(out.Teams) != 1 {
				t.Fatalf("list_teams: %v %s", err, text(res))
			}
			plan, ok := out.Teams[0]["plan"]
			if tt.plansOff == ok || !tt.plansOff && !strings.Contains(string(plan), `"max_members": 2`) {
				t.Fatalf("plan = %s, %v", plan, ok)
			}
			if _, ok := out.Teams[0]["usage"]; !ok {
				t.Fatalf("no usage: %s", text(res))
			}
		})
	}
}
