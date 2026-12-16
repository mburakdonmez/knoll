package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
)

// lastJSON decodes the last text content of a result.
func lastJSON(t *testing.T, res *sdk.CallToolResult, v any) {
	t.Helper()
	tc, ok := res.Content[len(res.Content)-1].(*sdk.TextContent)
	if !ok || json.Unmarshal([]byte(tc.Text), v) != nil {
		t.Fatalf("no JSON in %s", text(res))
	}
}

func TestScreenshotSaveOnNode(t *testing.T) {
	hub, cs, ctx := setup(t)
	dir := apiclienttest.RecordDefaultFolder + "/shots"
	res := call(t, ctx, cs, "screenshot", map[string]any{"den": "desk", "save_on_node_dir": dir})
	if res.IsError || len(res.Content) != 2 || !strings.Contains(text(res), "Saved on node laptop: "+dir+"/desk-") {
		t.Fatalf("screenshot save: %s", text(res))
	}
	if saves := hub.ScreenshotSaves(); len(saves) != 1 || saves[0].Dir != dir {
		t.Fatalf("saves %+v", saves)
	}
	res = call(t, ctx, cs, "screenshot", map[string]any{"den": "desk", "save_on_node_dir": "/etc"})
	msg := text(res)
	if !res.IsError || !strings.Contains(msg, "Node laptop writes only into "+apiclienttest.RecordDefaultFolder) || strings.Contains(msg, "Your role") {
		t.Fatalf("forbidden folder: %s", msg)
	}
}

func TestRecordingTools(t *testing.T) {
	hub, cs, ctx := setup(t)

	res := call(t, ctx, cs, "start_recording", map[string]any{"den": "desk", "name": "demo", "fps": 10, "format": "webm", "max_duration_sec": 60})
	var rec model.Recording
	lastJSON(t, res, &rec)
	if res.IsError || rec.Where != model.RecordOnNode || rec.Path != apiclienttest.RecordDefaultFolder+"/desk/demo.webm" || !strings.Contains(text(res), "Call stop_recording with recording "+rec.ID) {
		t.Fatalf("start_recording: %s", text(res))
	}
	if req := hub.RecordingRequests()[0]; req.FPS != 10 || req.MaxDurationSec != 60 || req.Name != "demo" {
		t.Fatalf("request %+v", req)
	}

	res = call(t, ctx, cs, "start_recording", map[string]any{"den": "desk", "where": "local", "path": "/tmp/clips/", "name": "mine"})
	var local model.Recording
	lastJSON(t, res, &local)
	if res.IsError || local.Where != model.RecordLocal || local.Path != "/tmp/clips/mine.mp4" {
		t.Fatalf("start_recording local: %s", text(res))
	}
	res = call(t, ctx, cs, "start_recording", map[string]any{"den": "desk", "where": "local"})
	if res.IsError || !strings.Contains(text(res), apiclienttest.LocalDefaultFolder+"/desk-") {
		t.Fatalf("start_recording local default: %s", text(res))
	}

	res = call(t, ctx, cs, "list_recordings", map[string]any{"den": "desk"})
	var list []model.Recording
	lastJSON(t, res, &list)
	if res.IsError || len(list) != 3 {
		t.Fatalf("list_recordings: %s", text(res))
	}

	for _, id := range []string{rec.ID, local.ID} {
		res = call(t, ctx, cs, "stop_recording", map[string]any{"den": "desk", "recording": id})
		var stopped model.Recording
		lastJSON(t, res, &stopped)
		if res.IsError || stopped.ID != id || stopped.State != model.RecordingDone {
			t.Fatalf("stop_recording %s: %s", id, text(res))
		}
	}
	if hub.Recordings("aaaaaaaaaaaa")[0].State != model.RecordingDone || hub.LocalRecordings()[1].State != model.RecordingDone {
		t.Fatal("stop must reach the node and the local hub")
	}

	for args, want := range map[string]map[string]any{
		"no display": {"den": "box"},
		"fps":        {"den": "desk", "fps": 60},
		"where":      {"den": "desk", "where": "moon"},
		"not inside": {"den": "desk", "dir": "/etc"},
	} {
		if res = call(t, ctx, cs, "start_recording", want); !res.IsError || !strings.Contains(text(res), args) {
			t.Errorf("start_recording %v: %s", want, text(res))
		}
	}
	if res = call(t, ctx, cs, "stop_recording", map[string]any{"den": "desk", "recording": "rec_000000000999"}); !res.IsError {
		t.Fatalf("unknown recording: %s", text(res))
	}
}

func TestRecordingToolsWithoutLocalHub(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddUser("ann@example.com", "pw")
	team := hub.AddTeam("acme", "ann@example.com")
	hub.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team})
	hub.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	_, _, ctx := setup(t)
	srv := knollmcp.New(knollmcp.Static(apiclient.New(hub.URL(), hub.Session("ann@example.com"))))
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

	res := call(t, ctx, cs, "start_recording", map[string]any{"den": "desk", "where": "local"})
	if !res.IsError || !strings.Contains(text(res), "Use where node") {
		t.Fatalf("local without a local hub: %s", text(res))
	}
	if res = call(t, ctx, cs, "start_recording", map[string]any{"den": "desk"}); res.IsError {
		t.Fatalf("node recording through a relay: %s", text(res))
	}
	res = call(t, ctx, cs, "list_recordings", map[string]any{"den": "desk"})
	var list []model.Recording
	lastJSON(t, res, &list)
	if res.IsError || len(list) != 1 || list[0].Where != model.RecordOnNode {
		t.Fatalf("list_recordings: %s", text(res))
	}
}

func TestRecordingNeedsUpgrade(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetNodeVersion("n1", "0.2.3")
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"start_recording", map[string]any{"den": "desk"}},
		{"list_recordings", map[string]any{"den": "desk"}},
		{"screenshot", map[string]any{"den": "desk", "save_on_node_dir": apiclienttest.RecordDefaultFolder}},
	} {
		if res := call(t, ctx, cs, tc.tool, tc.args); !res.IsError || !strings.Contains(text(res), "record needs Knoll v0.2.4") {
			t.Errorf("%s on 0.2.3: %s", tc.tool, text(res))
		}
	}
}
