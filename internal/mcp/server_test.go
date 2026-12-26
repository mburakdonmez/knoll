package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	knollmcp "github.com/mburakdonmez/knoll/internal/mcp"
	"github.com/mburakdonmez/knoll/internal/model"
)

func setup(t *testing.T) (*apiclienttest.Hub, *sdk.ClientSession, context.Context) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "server", Online: true, TeamName: "Acme", Allowed: []string{"view", "use", "delete"}})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning, VNCPassword: "hunter2"})
	hub.AddDen("n2", model.Den{ID: "bbbbbbbbbbbb", Name: "box", Kind: model.KindShell, State: model.StateRunning})
	return hub, connectHub(t, ctx, hub), ctx
}

// connectHub runs an MCP server against hub and returns a client session.
func connectHub(t *testing.T, ctx context.Context, hub *apiclienttest.Hub) *sdk.ClientSession {
	t.Helper()
	return connectSource(t, ctx, knollmcp.Static(apiclient.New(hub.URL(), "tok")))
}

func connectSource(t *testing.T, ctx context.Context, src knollmcp.ClientSource) *sdk.ClientSession {
	t.Helper()
	srv := knollmcp.New(src)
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
	return cs
}

func call(t *testing.T, ctx context.Context, cs *sdk.ClientSession, name string, args map[string]any) *sdk.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error %v", name, err)
	}
	return res
}

func text(res *sdk.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			parts = append(parts, tc.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestListTools(t *testing.T) {
	_, cs, ctx := setup(t)
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	byName := map[string]*sdk.Tool{}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		byName[tool.Name] = tool
		if tool.Description == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
	}
	want := []string{"list_teams", "list_nodes", "list_dens", "list_runtimes", "prepare_node", "list_jobs", "cancel_job", "create_den", "clone_den", "delete_den", "start_den", "stop_den",
		"exec", "read_file", "write_file", "screenshot", "click", "double_click", "move_mouse", "drag",
		"type_text", "press_keys", "scroll", "wait", "start_recording", "stop_recording", "list_recordings", "get_den_usage", "get_node_usage"}
	for _, w := range want {
		if !slices.Contains(names, w) {
			t.Errorf("missing tool %s (have %v)", w, names)
		}
	}

	raw, err := json.Marshal(byName["click"].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"den", "x", "y"} {
		if !slices.Contains(schema.Required, r) {
			t.Errorf("click must require %s, required=%v", r, schema.Required)
		}
	}
	if slices.Contains(schema.Required, "node") || slices.Contains(schema.Required, "button") {
		t.Errorf("node and button are optional, required=%v", schema.Required)
	}
	if !strings.Contains(string(schema.Properties["button"]), `"right"`) {
		t.Errorf("button enum missing: %s", schema.Properties["button"])
	}

	type typingSchema struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Description string   `json:"description"`
				Enum        []string `json:"enum"`
				Minimum     *float64 `json:"minimum"`
				Maximum     *float64 `json:"maximum"`
			} `json:"properties"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	for tool, fields := range map[string]map[string]string{
		"type_text":  {"delay_ms": "default 60.", "min_ms": "default 40.", "max_ms": "default 160.", "pause_ms": "default 250."},
		"press_keys": {"delay_ms": "default 60.", "min_ms": "default 40.", "max_ms": "default 160."},
	} {
		raw, err := json.Marshal(byName[tool].InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var s typingSchema
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		props := s.Properties["typing"].Properties
		if slices.Contains(s.Required, "typing") || !slices.Equal(props["mode"].Enum, []string{"immediate", "fixed", "human"}) ||
			!strings.Contains(props["mode"].Description, "immediate (default)") || len(props) != len(fields)+1 {
			t.Errorf("%s typing schema: %s", tool, raw)
		}
		if got := strings.Contains(props["mode"].Description, "rare symbol"); got != (tool == "type_text") {
			t.Errorf("only type_text waits longer before a rare symbol, %s says: %s", tool, props["mode"].Description)
		}
		for f, def := range fields {
			if p := props[f]; !strings.Contains(p.Description, def) || p.Minimum == nil || p.Maximum == nil {
				t.Errorf("%s typing.%s: %+v", tool, f, p)
			}
		}
	}
	motionFields := map[string]string{"duration_ms": "Default: linear 300, linear-ease 400, human 600", "steps_per_sec": "default 120.",
		"curvature": "default 0.3.", "jitter_px": "default 1.5.", "speed_variance": "default 0.3.", "precision": "default 0.8."}
	for _, tool := range []string{"click", "double_click", "move_mouse", "drag"} {
		raw, err := json.Marshal(byName[tool].InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var s typingSchema
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		props := s.Properties["motion"].Properties
		if slices.Contains(s.Required, "motion") || !slices.Equal(props["mode"].Enum, []string{"instant", "linear", "linear-ease", "human"}) ||
			!strings.Contains(props["mode"].Description, "instant (default)") || len(props) != len(motionFields)+1 ||
			!strings.Contains(byName[tool].Description, "human for sites that watch the pointer") {
			t.Errorf("%s motion schema: %s", tool, raw)
		}
		for f, def := range motionFields {
			if p := props[f]; !strings.Contains(p.Description, def) || p.Minimum == nil || p.Maximum == nil {
				t.Errorf("%s motion.%s: %+v", tool, f, p)
			}
		}
	}
}

func TestMouseMotion(t *testing.T) {
	hub, cs, ctx := setup(t)
	for _, c := range []struct {
		tool string
		args map[string]any
		out  string
	}{
		{"move_mouse", map[string]any{"den": "desk", "x": 7, "y": 8, "motion": map[string]any{"mode": "linear-ease", "duration_ms": 250}},
			"Moved the mouse to (7, 8) in 0.2 s (motion linear-ease, 30 steps)."},
		{"click", map[string]any{"den": "desk", "x": 10, "y": 20, "motion": map[string]any{"mode": "human", "precision": 1, "curvature": 0}},
			"Clicked left at (10, 20) in 0.6 s (motion human, 72 steps)."},
		{"double_click", map[string]any{"den": "desk", "x": 5, "y": 6, "motion": map[string]any{"mode": "linear", "steps_per_sec": 60}}, "Double-clicked at (5, 6) in 0.3 s"},
		{"drag", map[string]any{"den": "desk", "from_x": 1, "from_y": 2, "to_x": 3, "to_y": 4, "motion": map[string]any{"mode": "human", "jitter_px": 0, "speed_variance": 1}},
			"Dragged from (1, 2) to (3, 4) in 0.6 s"},
		{"click", map[string]any{"den": "desk", "x": 1, "y": 1, "motion": map[string]any{"mode": "instant"}}, "Clicked left at (1, 1)."},
	} {
		res := call(t, ctx, cs, c.tool, c.args)
		if res.IsError || text(res) != c.out && !strings.HasPrefix(text(res), c.out) {
			t.Fatalf("%s %v: %s, want %q", c.tool, c.args, text(res), c.out)
		}
	}
	want := []model.InputRequest{
		{Action: model.InputMove, X: 7, Y: 8, Motion: &model.MotionOptions{Mode: "linear-ease", DurationMS: 250}},
		{Action: model.InputClick, X: 10, Y: 20, Button: "left", Motion: &model.MotionOptions{Mode: "human", Precision: new(1.0), Curvature: new(0.0)}},
		{Action: model.InputDoubleClick, X: 5, Y: 6, Motion: &model.MotionOptions{Mode: "linear", StepsPerSec: 60}},
		{Action: model.InputDrag, X: 1, Y: 2, ToX: 3, ToY: 4, Button: "left", Motion: &model.MotionOptions{Mode: "human", JitterPX: new(0.0), SpeedVariance: new(1.0)}},
		{Action: model.InputClick, X: 1, Y: 1, Button: "left", Motion: &model.MotionOptions{Mode: "instant"}},
	}
	if got := hub.Inputs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("inputs\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []map[string]any{
		{"mode": "fast"},
		{"mode": "linear", "precision": 0.5},
		{"mode": "human", "duration_ms": 5},
		{"mode": "human", "curvature": 3},
		{"mode": "linear", "speed": 2},
	} {
		if res := call(t, ctx, cs, "move_mouse", map[string]any{"den": "desk", "x": 1, "y": 1, "motion": bad}); !res.IsError {
			t.Fatalf("motion %v must be rejected", bad)
		}
	}
	if len(hub.Inputs()) != len(want) {
		t.Fatal("rejected calls must not reach the node")
	}
}

func TestExec(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetExec(func(req model.ExecRequest) model.ExecResult {
		return model.ExecResult{ExitCode: 2, Stdout: "hello\n", Stderr: "warn\n", DurationMS: 7}
	})

	res := call(t, ctx, cs, "exec", map[string]any{"den": "box", "script": "echo hello; exit 2"})
	if res.IsError {
		t.Fatalf("non-zero exit is not a tool error: %s", text(res))
	}
	out := text(res)
	for _, w := range []string{"exit_code: 2", "--- stdout ---\nhello\n", "--- stderr ---\nwarn\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("exec output %q lacks %q", out, w)
		}
	}
	execs := hub.Execs()
	if len(execs) != 1 || execs[0].Shell != "echo hello; exit 2" || execs[0].TimeoutSec != 120 {
		t.Fatalf("exec request sent to node n2: %+v", execs)
	}

	if res := call(t, ctx, cs, "exec", map[string]any{"den": "box", "command": []string{"ls"}, "timeout_sec": 9000}); !res.IsError {
		t.Fatal("timeout over the limit must be rejected")
	}
	call(t, ctx, cs, "exec", map[string]any{"den": "bbbbbbbbbbbb", "node": "server", "command": []string{"ls", "-la"}, "timeout_sec": 30})
	if got := hub.Execs(); len(got) != 2 || !slices.Equal(got[1].Cmd, []string{"ls", "-la"}) || got[1].TimeoutSec != 30 {
		t.Fatalf("command exec: %+v", got)
	}

	res = call(t, ctx, cs, "exec", map[string]any{"den": "box", "script": "x", "command": []string{"y"}})
	if !res.IsError || !strings.Contains(text(res), "exactly one") {
		t.Fatalf("both command and script must be a tool error: %s", text(res))
	}
	res = call(t, ctx, cs, "exec", map[string]any{"den": "ghost", "script": "true"})
	if !res.IsError || !strings.Contains(text(res), `den "ghost" not found`) {
		t.Fatalf("unknown den must be a tool error with the message: %s", text(res))
	}
}

func TestScreenshotAndInput(t *testing.T) {
	hub, cs, ctx := setup(t)

	res := call(t, ctx, cs, "screenshot", map[string]any{"den": "desk"})
	if res.IsError {
		t.Fatal(text(res))
	}
	var img *sdk.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*sdk.ImageContent); ok {
			img = ic
		}
	}
	if img == nil || img.MIMEType != "image/png" {
		t.Fatalf("screenshot must return PNG image content, got %#v", res.Content)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(img.Data))
	if err != nil || cfg.Width != apiclienttest.ScreenWidth || cfg.Height != apiclienttest.ScreenHeight {
		t.Fatalf("decoded image %+v %v", cfg, err)
	}
	if !strings.Contains(text(res), "64x40 pixels") {
		t.Fatalf("screenshot text must give the size: %q", text(res))
	}

	res = call(t, ctx, cs, "screenshot", map[string]any{"den": "box"})
	if !res.IsError || !strings.Contains(text(res), "has no display") {
		t.Fatalf("shell den screenshot must be a tool error with the API message: %s", text(res))
	}

	call(t, ctx, cs, "click", map[string]any{"den": "desk", "x": 0, "y": 5})
	call(t, ctx, cs, "click", map[string]any{"den": "desk", "x": 10, "y": 20, "button": "right"})
	call(t, ctx, cs, "drag", map[string]any{"den": "desk", "from_x": 1, "from_y": 2, "to_x": 3, "to_y": 4})
	call(t, ctx, cs, "scroll", map[string]any{"den": "desk", "x": 5, "y": 6, "direction": "up"})
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"type_text", map[string]any{"den": "desk", "text": "héllo"}},
		{"press_keys", map[string]any{"den": "desk", "keys": " ctrl+l "}},
		{"type_text", map[string]any{"den": "desk", "text": "slow", "typing": map[string]any{"mode": "fixed", "delay_ms": 90}}},
		{"type_text", map[string]any{"den": "desk", "text": "human", "typing": map[string]any{"mode": "human", "pause_ms": 0}}},
		{"press_keys", map[string]any{"den": "desk", "keys": "ctrl+a Delete", "typing": map[string]any{"mode": "fixed"}}},
	} {
		if res := call(t, ctx, cs, c.tool, c.args); res.IsError {
			t.Fatalf("%s %v: %s", c.tool, c.args, text(res))
		}
	}

	zero := 0
	want := []model.InputRequest{
		{Action: model.InputClick, X: 0, Y: 5, Button: "left"},
		{Action: model.InputClick, X: 10, Y: 20, Button: "right"},
		{Action: model.InputDrag, X: 1, Y: 2, ToX: 3, ToY: 4, Button: "left"},
		{Action: model.InputScroll, X: 5, Y: 6, DY: -3},
		{Action: model.InputType, Text: "héllo"},
		{Action: model.InputKey, Keys: "ctrl+l"},
		{Action: model.InputType, Text: "slow", Typing: &model.TypingOptions{Mode: "fixed", DelayMS: 90}},
		{Action: model.InputType, Text: "human", Typing: &model.TypingOptions{Mode: "human", PauseMS: &zero}},
		{Action: model.InputKey, Keys: "ctrl+a Delete", Typing: &model.TypingOptions{Mode: "fixed"}},
	}
	if got := hub.Inputs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("inputs\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []map[string]any{
		{"mode": "slow"},
		{"mode": "fixed", "delay_ms": 5000},
		{"mode": "fixed", "min_ms": 10},
		{"mode": "human", "min_ms": 300, "max_ms": 100},
	} {
		res := call(t, ctx, cs, "type_text", map[string]any{"den": "desk", "text": "x", "typing": bad})
		if !res.IsError {
			t.Fatalf("typing %v must be rejected", bad)
		}
	}
	res = call(t, ctx, cs, "type_text", map[string]any{"den": "desk", "text": strings.Repeat("a", 6000), "typing": map[string]any{"mode": "fixed", "delay_ms": 100}})
	if !res.IsError || !strings.Contains(text(res), "split the text or choose a faster mode") {
		t.Fatalf("10 minutes of typing must be rejected: %s", text(res))
	}

	res = call(t, ctx, cs, "click", map[string]any{"den": "desk", "x": -1, "y": 5})
	if !res.IsError {
		t.Fatal("negative coordinate must be rejected")
	}
	res = call(t, ctx, cs, "click", map[string]any{"den": "desk", "x": 1})
	if !res.IsError {
		t.Fatal("missing y must be rejected")
	}
	if len(hub.Inputs()) != len(want) {
		t.Fatal("rejected calls must not reach the node")
	}
}

func TestCreateListFilesAndDelete(t *testing.T) {
	hub, cs, ctx := setup(t)

	res := call(t, ctx, cs, "list_dens", nil)
	if res.IsError {
		t.Fatal(text(res))
	}
	if strings.Contains(text(res), "hunter2") {
		t.Fatal("list_dens must not leak VNC passwords")
	}
	var listed struct {
		Dens []map[string]any `json:"dens"`
	}
	if err := json.Unmarshal([]byte(text(res)), &listed); err != nil || len(listed.Dens) != 2 ||
		listed.Dens[1]["node_ref"] != "n2" || listed.Dens[1]["team"] != "Acme" {
		t.Fatalf("list_dens across nodes: %v %s", err, text(res))
	}

	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "shell", "name": "fresh"})
	if res.IsError {
		t.Fatal(text(res))
	}
	var created map[string]any
	if err := json.Unmarshal([]byte(text(res)), &created); err != nil {
		t.Fatal(err)
	}
	if created["state"] != "running" || created["node_id"] != "n1" {
		t.Fatalf("create waits until running on the local node: %v", created)
	}
	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "vm"})
	if !res.IsError {
		t.Fatal("kind outside the enum must be rejected")
	}

	hub.SetMaxDens(3)
	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "desktop", "node": "server"})
	if !res.IsError || !strings.Contains(text(res), "quota_exceeded") || !strings.Contains(text(res), "allows 3 dens") {
		t.Fatalf("quota must be a tool error with the API message: %s", text(res))
	}

	res = call(t, ctx, cs, "write_file", map[string]any{"den": "fresh", "path": "/home/knoll/a.txt", "content": "hi there"})
	if res.IsError {
		t.Fatal(text(res))
	}
	if res = call(t, ctx, cs, "read_file", map[string]any{"den": "fresh", "path": "/home/knoll/a.txt"}); text(res) != "hi there" {
		t.Fatalf("read back %q", text(res))
	}
	call(t, ctx, cs, "write_file", map[string]any{"den": "fresh", "path": "/bin.dat", "content": "AP8A/w==", "base64": true})
	if got, _ := hub.File("n1", created["id"].(string), "/bin.dat"); !bytes.Equal(got, []byte{0, 255, 0, 255}) {
		t.Fatalf("base64 write stored %v", got)
	}
	if res = call(t, ctx, cs, "read_file", map[string]any{"den": "fresh", "path": "/bin.dat"}); !strings.Contains(text(res), "AP8A/w==") {
		t.Fatalf("binary read must be base64: %q", text(res))
	}
	if res = call(t, ctx, cs, "read_file", map[string]any{"den": "fresh", "path": "/home/knoll/a.txt", "max_bytes": 3}); !res.IsError {
		t.Fatal("file over max_bytes must fail")
	}
	if res = call(t, ctx, cs, "read_file", map[string]any{"den": "fresh", "path": "relative.txt"}); !res.IsError {
		t.Fatal("relative path must fail")
	}

	if res = call(t, ctx, cs, "stop_den", map[string]any{"den": "fresh"}); !strings.Contains(text(res), `"stopped"`) {
		t.Fatalf("stop: %s", text(res))
	}
	if res = call(t, ctx, cs, "delete_den", map[string]any{"den": "fresh", "forget": true}); !res.IsError {
		t.Fatal("forget of a den that Knoll can delete must fail")
	}
	if res = call(t, ctx, cs, "delete_den", map[string]any{"den": "fresh"}); res.IsError {
		t.Fatal(text(res))
	}
	if res = call(t, ctx, cs, "start_den", map[string]any{"den": "fresh"}); !res.IsError {
		t.Fatal("deleted den must be gone")
	}
}

func TestWait(t *testing.T) {
	_, cs, ctx := setup(t)
	start := time.Now()
	res := call(t, ctx, cs, "wait", map[string]any{"seconds": 0.2})
	if res.IsError || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("wait returned early or failed: %s", text(res))
	}
	if res = call(t, ctx, cs, "wait", map[string]any{"seconds": 301}); !res.IsError {
		t.Fatal("wait over the limit must be rejected")
	}
}

func TestRuntimesAndNoRuntime(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetEngines("n1", []model.Engine{
		{ID: model.EngineDocker, Status: model.EngineNotFound, Detail: "No Docker engine found", Actions: []string{model.EngineActionRefresh}},
		{ID: model.EngineBuiltin, Status: model.EngineRunning, Default: true, Isolations: []string{"runsc", "runc"}},
	})
	hub.SetEngines("n2", []model.Engine{{ID: model.EngineDocker, Status: model.EngineRunning, Default: true}})

	res := call(t, ctx, cs, "list_runtimes", map[string]any{"node": "laptop"})
	var one []struct {
		NodeID   string         `json:"node_id"`
		Runtimes []model.Engine `json:"runtimes"`
	}
	if err := json.Unmarshal([]byte(text(res)), &one); err != nil || len(one) != 1 || one[0].NodeID != "n1" || len(one[0].Runtimes) != 2 {
		t.Fatalf("list_runtimes for one node: %v %s", err, text(res))
	}
	if !strings.Contains(text(res), "No Docker engine found") {
		t.Fatal("list_runtimes must carry the detail")
	}
	res = call(t, ctx, cs, "list_runtimes", nil)
	if err := json.Unmarshal([]byte(text(res)), &one); err != nil || len(one) != 2 {
		t.Fatalf("list_runtimes for all nodes: %v %s", err, text(res))
	}

	hub.SetNoRuntime(true)
	res = call(t, ctx, cs, "exec", map[string]any{"den": "box", "script": "true"})
	if !res.IsError || !strings.Contains(text(res), apiclienttest.NoRuntimeMessage) || !strings.Contains(text(res), "prepare_node") {
		t.Fatalf("no runtime must be a tool error with the API message and the next step: %s", text(res))
	}
	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "shell"})
	if !res.IsError || !strings.Contains(text(res), "No runtime on this node") {
		t.Fatalf("create without runtime: %s", text(res))
	}
}

func TestListNodesShowsReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true, DefaultEngine: model.EngineDocker,
		Engines: []model.NodeEngine{
			{ID: model.EngineDocker, Default: true, Ready: true, Isolations: []string{"runc"}, Kinds: []model.DenKind{model.KindShell}},
			{ID: model.EngineBuiltin},
		},
		Images: []model.NodeImage{{Kind: model.KindDesktop, Status: model.ImageMissing}, {Kind: model.KindShell, Status: model.ImageReady}},
	})
	cs := connectHub(t, ctx, hub)
	res := call(t, ctx, cs, "list_nodes", nil)
	var nodes []struct {
		Ready          bool   `json:"ready"`
		DefaultRuntime string `json:"default_runtime"`
		Runtimes       []struct {
			ID      string `json:"id"`
			Ready   bool   `json:"ready"`
			Default bool   `json:"default"`
		} `json:"runtimes"`
		Images []model.NodeImage `json:"images"`
	}
	if err := json.Unmarshal([]byte(text(res)), &nodes); err != nil || len(nodes) != 1 {
		t.Fatalf("list_nodes: %v %s", err, text(res))
	}
	n := nodes[0]
	if n.Ready || n.DefaultRuntime != "docker" || len(n.Runtimes) != 2 || !n.Runtimes[0].Default || !n.Runtimes[0].Ready || n.Runtimes[1].Ready ||
		len(n.Images) != 2 || n.Images[0].Status != model.ImageMissing {
		t.Fatalf("list_nodes view: %+v", n)
	}
}

func TestCreateNeedsNodeWhenSeveralCanAndListErrors(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.AddNode(model.NodeSummary{ID: "n3", Ref: "p:t1:n3", Name: "gpu", Online: true, Allowed: []string{"view", "create"}})
	hub.AddNode(model.NodeSummary{ID: "n4", Ref: "p:t1:n4", Name: "old", Online: false})
	res := call(t, ctx, cs, "create_den", map[string]any{"kind": "shell"})
	if !res.IsError || !strings.Contains(text(res), `n1 ("laptop"), p:t1:n3 ("gpu")`) || !strings.Contains(text(res), "Give `node`") {
		t.Fatalf("two create nodes need node: %s", text(res))
	}
	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "shell", "node": "gpu", "name": "g"})
	var b map[string]any
	if res.IsError || json.Unmarshal([]byte(text(res)), &b) != nil || b["node_ref"] != "p:t1:n3" {
		t.Fatalf("create on gpu: %s", text(res))
	}
	res = call(t, ctx, cs, "list_dens", nil)
	if res.IsError || !strings.Contains(text(res), `"node_ref": "p:t1:n4"`) || !strings.Contains(text(res), "node is offline") || !strings.Contains(text(res), `"name": "g"`) {
		t.Fatalf("list with errors: %s", text(res))
	}
	if res = call(t, ctx, cs, "list_dens", map[string]any{"node": "gpu"}); strings.Contains(text(res), "laptop") || !strings.Contains(text(res), `"name": "g"`) {
		t.Fatalf("list one node: %s", text(res))
	}
}

func TestPrepareNodeAndImageMissing(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetImages("n1", model.EngineDocker, []model.ImageStatus{
		{Kind: model.KindDesktop, Status: model.ImageMissing, AvailableSources: []string{model.ImageSourceBuild}, ReleaseDetail: "offline"},
	})

	res := call(t, ctx, cs, "create_den", map[string]any{"kind": "desktop", "isolation": "runc"})
	for _, want := range []string{"prepare_node", `source "release"`, `source "build"`, "knoll image prepare desktop --runtime docker --node n1 --source release",
		"--source build", "ask a team manager"} {
		if !res.IsError || !strings.Contains(text(res), want) {
			t.Fatalf("image missing must name both options (%s): %s", want, text(res))
		}
	}
	if res = call(t, ctx, cs, "create_den", map[string]any{"kind": "desktop", "runtime": "qemu"}); !res.IsError {
		t.Fatal("runtime outside the enum must be rejected")
	}

	res = call(t, ctx, cs, "prepare_node", map[string]any{"runtime": "docker", "images": []string{"desktop"}})
	if !res.IsError || !strings.Contains(text(res), "offline") || !strings.Contains(text(res), `source "build"`) {
		t.Fatalf("release missing must offer build: %s", text(res))
	}
	res = call(t, ctx, cs, "prepare_node", map[string]any{"runtime": "docker", "images": []string{"desktop"}, "source": "build"})
	var st model.PrepareResponse
	if res.IsError || json.Unmarshal([]byte(text(res)), &st) != nil || len(st.Jobs) != 1 || st.Jobs[0].Kind != model.JobImageBuild || st.Jobs[0].State != model.JobDone {
		t.Fatalf("prepare_node: %s", text(res))
	}
	reqs := hub.PrepareRequests()
	if len(reqs) != 1 || reqs[0].Engine == nil || reqs[0].Engine.ID != model.EngineDocker || !reqs[0].Engine.MakeDefault || reqs[0].Source != model.ImageSourceBuild {
		t.Fatalf("prepare request %+v", reqs)
	}

	res = call(t, ctx, cs, "create_den", map[string]any{"kind": "desktop", "isolation": "runc"})
	var b map[string]any
	if res.IsError || json.Unmarshal([]byte(text(res)), &b) != nil || b["runtime"] != "docker" || b["isolation"] != "runc" {
		t.Fatalf("create after prepare: %s", text(res))
	}

	hub.FailNextJob(model.JobImageBuild, "disk full")
	if res = call(t, ctx, cs, "prepare_node", map[string]any{"images": []string{"shell"}, "source": "build"}); !res.IsError || !strings.Contains(text(res), "disk full") {
		t.Fatalf("a failed job is a tool error: %s", text(res))
	}
	if res = call(t, ctx, cs, "prepare_node", map[string]any{"images": []string{"desktop"}}); res.IsError || !strings.Contains(text(res), "Nothing to do") {
		t.Fatalf("ready images: %s", text(res))
	}
	if res = call(t, ctx, cs, "prepare_node", map[string]any{"images": []string{"shell"}, "source": "build", "wait": false}); res.IsError || !strings.Contains(text(res), "still run") {
		t.Fatalf("no wait: %s", text(res))
	}
}

func TestJobTools(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.SetJobs("n1", []model.Job{
		{ID: "job0001", Kind: model.JobImageDownload, Title: "Download Desktop image", State: model.JobRunning, Progress: &model.Progress{Percent: 40}},
		{ID: "job0002", Kind: model.JobImageLoad, Title: "Load Desktop image", State: model.JobFailed, Error: "disk full"},
	})
	hub.SetJobs("n2", []model.Job{{ID: "job0001", Kind: model.JobImageBuild, Title: "Build Shell image", State: model.JobQueued}})

	var all []struct {
		NodeName string      `json:"node_name"`
		Jobs     []model.Job `json:"jobs"`
	}
	res := call(t, ctx, cs, "list_jobs", nil)
	if res.IsError || json.Unmarshal([]byte(text(res)), &all) != nil || len(all) != 2 || len(all[0].Jobs) != 2 || all[0].Jobs[1].Error != "disk full" {
		t.Fatalf("list_jobs: %s", text(res))
	}
	res = call(t, ctx, cs, "list_jobs", map[string]any{"node": "server"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &all) != nil || len(all) != 1 || all[0].NodeName != "server" || all[0].Jobs[0].Title != "Build Shell image" {
		t.Fatalf("list_jobs one node: %s", text(res))
	}

	res = call(t, ctx, cs, "cancel_job", map[string]any{"job": "job0001"})
	var j model.Job
	if res.IsError || json.Unmarshal([]byte(text(res)), &j) != nil || j.State != model.JobCanceled || j.NodeID != "n1" {
		t.Fatalf("cancel_job: %s", text(res))
	}
	if res = call(t, ctx, cs, "cancel_job", map[string]any{"job": "job0002"}); !res.IsError {
		t.Fatalf("a failed job cannot be canceled: %s", text(res))
	}
	if res = call(t, ctx, cs, "cancel_job", map[string]any{"node": "server", "job": "nope"}); !res.IsError || !strings.Contains(text(res), "not found") {
		t.Fatalf("unknown job: %s", text(res))
	}
	if jobs := hub.Jobs("n2"); jobs[0].State != model.JobQueued {
		t.Fatalf("other node untouched: %+v", jobs)
	}
}
