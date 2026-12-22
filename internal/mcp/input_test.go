package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// An agent with an old skill or a cached tool schema sends the old mode names. The tools show only "human".
func TestOldModeNames(t *testing.T) {
	hub, cs, ctx := setup(t)
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"fuzzy", "realistic"} {
		if strings.Contains(strings.ToLower(string(raw)), old) {
			t.Errorf("the tool list shows the old mode name %s", old)
		}
	}

	calls := []struct {
		tool, field, mode string
		args              map[string]any
	}{
		{"type_text", "typing", "fuzzy", map[string]any{"text": "a&b"}},
		{"press_keys", "typing", "fuzzy", map[string]any{"keys": "a b"}},
		{"click", "motion", "realistic", map[string]any{"x": 1, "y": 2}},
		{"double_click", "motion", "realistic", map[string]any{"x": 1, "y": 2}},
		{"move_mouse", "motion", "realistic", map[string]any{"x": 1, "y": 2}},
		{"drag", "motion", "realistic", map[string]any{"from_x": 1, "from_y": 2, "to_x": 3, "to_y": 4}},
	}
	other := map[string]string{"fuzzy": "realistic", "realistic": "fuzzy"}
	for _, node := range []struct{ version, typing, motion string }{{"", "human", "human"}, {"0.3.1", "fuzzy", "realistic"}} {
		if node.version != "" {
			hub.SetNodeVersion("n1", node.version)
		}
		for _, c := range calls {
			c.args["den"] = "desk"
			for _, mode := range []string{c.mode, "human"} {
				c.args[c.field] = map[string]any{"mode": mode}
				res := call(t, ctx, cs, c.tool, c.args)
				if res.IsError || !strings.Contains(text(res), "("+c.field+" human") {
					t.Fatalf("%s %s on node %q: %s", c.tool, mode, node.version, text(res))
				}
				in := hub.Inputs()
				last := in[len(in)-1]
				if last.Typing != nil && last.Typing.Mode != node.typing || last.Motion != nil && last.Motion.Mode != node.motion ||
					last.Typing == nil && last.Motion == nil {
					t.Fatalf("%s %s on node %q: sent %+v %+v", c.tool, mode, node.version, last.Typing, last.Motion)
				}
			}
			n := len(hub.Inputs())
			c.args[c.field] = map[string]any{"mode": other[c.mode]}
			if res := call(t, ctx, cs, c.tool, c.args); !res.IsError || len(hub.Inputs()) != n {
				t.Fatalf("%s must reject %s: %s", c.tool, other[c.mode], text(res))
			}
		}
	}

	// The other fields of the object stay as the agent sent them.
	if res := call(t, ctx, cs, "type_text", map[string]any{"den": "desk", "text": "x", "typing": map[string]any{"mode": "fuzzy", "min_ms": 70, "pause_ms": 0}}); res.IsError {
		t.Fatal(text(res))
	}
	in := hub.Inputs()
	if ty := in[len(in)-1].Typing; ty.MinMS != 70 || ty.PauseMS == nil || *ty.PauseMS != 0 {
		t.Fatalf("typing %+v", ty)
	}
	for _, bad := range []any{"fuzzy", nil, []any{"fuzzy"}, map[string]any{"mode": 5}, map[string]any{"mode": "fuzzy", "speed": 1}} {
		n := len(hub.Inputs())
		if res := call(t, ctx, cs, "type_text", map[string]any{"den": "desk", "text": "x", "typing": bad}); !res.IsError && bad != nil {
			t.Fatalf("typing %v must be rejected, %d inputs", bad, len(hub.Inputs())-n)
		}
	}
}
