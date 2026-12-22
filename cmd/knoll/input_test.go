package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestDenInputMapsToRequests(t *testing.T) {
	hub := newHub(t)
	pause, zero := 400, 0
	tests := []struct {
		args []string
		want model.InputRequest
		out  string
	}{
		{[]string{"type", "héllo -rf"}, model.InputRequest{Action: model.InputType, Text: "héllo -rf"}, "Typed 9 characters in 0.0 s (typing immediate).\n"},
		{[]string{"type", "slow", "--typing", "fixed", "--delay-ms", "120"},
			model.InputRequest{Action: model.InputType, Text: "slow", Typing: &model.TypingOptions{Mode: "fixed", DelayMS: 120}}, "(typing fixed)"},
		{[]string{"type", "hi you", "--typing", "human", "--min-ms", "50", "--max-ms", "90", "--pause-ms", "400"},
			model.InputRequest{Action: model.InputType, Text: "hi you", Typing: &model.TypingOptions{Mode: "human", MinMS: 50, MaxMS: 90, PauseMS: &pause}}, "(typing human)"},
		{[]string{"type", "x", "--typing", "human", "--pause-ms", "0"},
			model.InputRequest{Action: model.InputType, Text: "x", Typing: &model.TypingOptions{Mode: "human", PauseMS: &zero}}, ""},
		{[]string{"keys", " ctrl+a Delete ", "--typing", "fixed"},
			model.InputRequest{Action: model.InputKey, Keys: "ctrl+a Delete", Typing: &model.TypingOptions{Mode: "fixed"}}, "Pressed ctrl+a Delete in"},
		{[]string{"click", "10", "20"}, model.InputRequest{Action: model.InputClick, X: 10, Y: 20, Button: "left"}, "Clicked left at (10, 20).\n"},
		{[]string{"click", "10", "20", "--button", "right"}, model.InputRequest{Action: model.InputClick, X: 10, Y: 20, Button: "right"}, ""},
		{[]string{"click", "5", "6", "--double"}, model.InputRequest{Action: model.InputDoubleClick, X: 5, Y: 6}, "Double-clicked"},
		{[]string{"move", "7", "8"}, model.InputRequest{Action: model.InputMove, X: 7, Y: 8}, ""},
		{[]string{"drag", "1", "2", "3", "4"}, model.InputRequest{Action: model.InputDrag, X: 1, Y: 2, ToX: 3, ToY: 4, Button: "left"}, ""},
		{[]string{"scroll", "5", "6", "up"}, model.InputRequest{Action: model.InputScroll, X: 5, Y: 6, DY: -3}, ""},
		{[]string{"scroll", "5", "6", "right", "--steps", "9"}, model.InputRequest{Action: model.InputScroll, X: 5, Y: 6, DX: 9}, ""},
	}
	for i, tt := range tests {
		res := run(t, hub, "", append([]string{"input", "desk"}, tt.args...)...)
		if res.err != nil {
			t.Fatalf("%v: %v", tt.args, res.err)
		}
		got := hub.Inputs()
		if len(got) != i+1 || !reflect.DeepEqual(got[i], tt.want) {
			t.Fatalf("%v: sent %+v, want %+v", tt.args, got[len(got)-1], tt.want)
		}
		if !strings.Contains(res.stdout, tt.out) {
			t.Fatalf("%v: output %q, want %q", tt.args, res.stdout, tt.out)
		}
	}
}

func TestDenInputFileAndJSON(t *testing.T) {
	hub := newHub(t)
	res := run(t, hub, "line one\nline two\n", "input", "desk", "type", "--file", "-", "--typing", "human", "--json")
	if res.err != nil {
		t.Fatal(res.err)
	}
	var out model.InputResult
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil || out.Keys != 18 || out.Mode != "human" {
		t.Fatalf("json %q: %+v %v", res.stdout, out, err)
	}
	if got := hub.Inputs(); len(got) != 1 || got[0].Text != "line one\nline two\n" {
		t.Fatalf("sent %+v", got)
	}
}

func TestDenInputOldNode(t *testing.T) {
	hub := newHub(t)
	hub.SetNodeVersion("n1", "0.2.3")
	if res := run(t, hub, "", "input", "desk", "type", "hi"); res.err != nil || res.stdout != "Typed 2 characters.\n" {
		t.Fatalf("immediate typing on an old node: %q %v", res.stdout, res.err)
	}
	res := run(t, hub, "", "input", "desk", "type", "hi", "--typing", "fixed")
	if res.err == nil || !strings.Contains(res.err.Error(), "needs Knoll v0.2.4") {
		t.Fatalf("fixed typing on an old node must ask for an update: %v", res.err)
	}
	if len(hub.Inputs()) != 1 {
		t.Fatalf("an old node must not get the fixed typing: %+v", hub.Inputs())
	}
}

func TestDenInputRejects(t *testing.T) {
	hub := newHub(t)
	for _, args := range [][]string{
		{"tap"},
		{"type"},
		{"type", "a", "b"},
		{"type", "a", "--file", "x.txt"},
		{"type", ""},
		{"keys", "  "},
		{"click", "1"},
		{"click", "a", "b"},
		{"click", "1", "2", "--typing", "fixed"},
		{"type", "a", "--button", "right"},
		{"type", "a", "--steps", "2"},
		{"scroll", "1", "2", "sideways"},
		{"scroll", "1", "2", "up", "--steps", "0"},
		{"type", "a", "--typing", "slow"},
		{"type", "a", "--delay-ms", "50"},
		{"type", "a", "--typing", "fixed", "--delay-ms", "2001"},
		{"type", "a", "--typing", "fixed", "--min-ms", "10"},
		{"type", "a", "--typing", "human", "--min-ms", "300", "--max-ms", "200"},
		{"type", "a", "--typing", "human", "--pause-ms", "5001"},
		{"keys", "a b", "--typing", "human", "--pause-ms", "100"},
		{"type", strings.Repeat("a", 4000), "--typing", "fixed", "--delay-ms", "100"},
	} {
		if res := run(t, hub, "", append([]string{"input", "desk"}, args...)...); res.err == nil {
			t.Errorf("%v must fail", args)
		}
	}
	if got := hub.Inputs(); len(got) != 0 {
		t.Fatalf("rejected calls must not reach the node: %+v", got)
	}
}

func TestDenInputMotionFlags(t *testing.T) {
	hub := newHub(t)
	tests := []struct {
		args []string
		want model.InputRequest
		out  string
	}{
		{[]string{"move", "7", "8", "--motion", "linear"},
			model.InputRequest{Action: model.InputMove, X: 7, Y: 8, Motion: &model.MotionOptions{Mode: "linear"}},
			"Moved the mouse to (7, 8) in 0.3 s (motion linear, 36 steps).\n"},
		{[]string{"move", "7", "8", "--motion", "linear-ease", "--duration", "250ms", "--rate", "60"},
			model.InputRequest{Action: model.InputMove, X: 7, Y: 8, Motion: &model.MotionOptions{Mode: "linear-ease", DurationMS: 250, StepsPerSec: 60}}, "(motion linear-ease"},
		{[]string{"click", "10", "20", "--motion", "human", "--curvature", "0", "--jitter", "2.5", "--speed-variance", "1", "--precision", "0.5"},
			model.InputRequest{Action: model.InputClick, X: 10, Y: 20, Button: "left", Motion: &model.MotionOptions{Mode: "human",
				Curvature: new(0.0), JitterPX: new(2.5), SpeedVariance: new(1.0), Precision: new(0.5)}}, "Clicked left at (10, 20) in 0.6 s (motion human"},
		{[]string{"click", "5", "6", "--double", "--motion", "human", "--duration", "1.5s"},
			model.InputRequest{Action: model.InputDoubleClick, X: 5, Y: 6, Motion: &model.MotionOptions{Mode: "human", DurationMS: 1500}}, "Double-clicked"},
		{[]string{"drag", "1", "2", "3", "4", "--motion", "instant"},
			model.InputRequest{Action: model.InputDrag, X: 1, Y: 2, ToX: 3, ToY: 4, Button: "left", Motion: &model.MotionOptions{Mode: "instant"}}, "Dragged from (1, 2) to (3, 4).\n"},
	}
	for i, tt := range tests {
		res := run(t, hub, "", append([]string{"input", "desk"}, tt.args...)...)
		if res.err != nil {
			t.Fatalf("%v: %v", tt.args, res.err)
		}
		got := hub.Inputs()
		if len(got) != i+1 || !reflect.DeepEqual(got[i], tt.want) {
			t.Fatalf("%v: sent %+v, want %+v", tt.args, got[len(got)-1], tt.want)
		}
		if !strings.Contains(res.stdout, tt.out) {
			t.Fatalf("%v: output %q, want %q", tt.args, res.stdout, tt.out)
		}
	}
	res := run(t, hub, "", "input", "desk", "move", "9", "9", "--motion", "linear", "--json")
	var out model.InputResult
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil || out.Mode != "linear" || out.Final == nil || *out.Final != (model.Position{X: 9, Y: 9}) {
		t.Fatalf("json %q: %+v %v", res.stdout, out, err)
	}

	hub.SetNodeVersion("n1", "0.2.14")
	res = run(t, hub, "", "input", "desk", "click", "1", "2", "--motion", "human")
	if res.err == nil || !strings.Contains(res.err.Error(), "motion mode human needs Knoll v0.2.15") {
		t.Fatalf("motion on an old node must ask for an update: %v", res.err)
	}
	if res := run(t, hub, "", "input", "desk", "click", "1", "2", "--motion", "instant"); res.err != nil {
		t.Fatalf("instant motion works on an old node: %v", res.err)
	}

	for _, args := range [][]string{
		{"type", "a", "--motion", "linear"},
		{"scroll", "1", "2", "up", "--duration", "1s"},
		{"keys", "a", "--rate", "50"},
		{"move", "1", "2", "--motion", "fast"},
		{"move", "1", "2", "--duration", "300ms"},
		{"move", "1", "2", "--motion", "linear", "--precision", "0.5"},
		{"move", "1", "2", "--motion", "linear", "--duration", "0s"},
		{"move", "1", "2", "--motion", "linear", "--duration", "11s"},
		{"move", "1", "2", "--motion", "human", "--rate", "5"},
		{"move", "1", "2", "--motion", "human", "--curvature", "2"},
		{"move", "1", "2", "--motion", "human", "--jitter", "-1"},
	} {
		if res := run(t, hub, "", append([]string{"input", "desk"}, args...)...); res.err == nil {
			t.Errorf("%v must fail", args)
		}
	}
	if got := hub.Inputs(); len(got) != len(tests)+2 {
		t.Fatalf("rejected calls must not reach the node: %d inputs", len(got))
	}
}

// The old mode names work as before, on a new and on an old node. The output shows only "human".
func TestDenInputOldModeNames(t *testing.T) {
	hub := newHub(t)
	for _, node := range []struct{ version, typing, motion string }{{"", "human", "human"}, {"0.3.1", "fuzzy", "realistic"}} {
		if node.version != "" {
			hub.SetNodeVersion("n1", node.version)
		}
		for _, mode := range []string{"human", "fuzzy"} {
			res := run(t, hub, "", "input", "desk", "type", "a&b", "--typing", mode, "--min-ms", "50")
			in := hub.Inputs()
			if res.err != nil || !strings.Contains(res.stdout, "(typing human)") || in[len(in)-1].Typing.Mode != node.typing {
				t.Fatalf("--typing %s on node %q: %q %v", mode, node.version, res.stdout, res.err)
			}
		}
		for _, mode := range []string{"human", "realistic"} {
			res := run(t, hub, "", "input", "desk", "click", "1", "2", "--motion", mode, "--precision", "1")
			in := hub.Inputs()
			if res.err != nil || !strings.Contains(res.stdout, "(motion human,") || in[len(in)-1].Motion.Mode != node.motion {
				t.Fatalf("--motion %s on node %q: %q %v", mode, node.version, res.stdout, res.err)
			}
		}
	}
	n := len(hub.Inputs())
	for _, args := range [][]string{{"type", "a", "--typing", "realistic"}, {"click", "1", "2", "--motion", "fuzzy"}} {
		if res := run(t, hub, "", append([]string{"input", "desk"}, args...)...); res.err == nil || !strings.Contains(res.err.Error(), "or human (got") {
			t.Errorf("%v must fail: %v", args, res.err)
		}
	}
	if len(hub.Inputs()) != n {
		t.Fatal("rejected calls must not reach the node")
	}
	if help := denInputCmd(); strings.Contains(help.Long+help.Example+help.Flags().FlagUsages(), "fuzzy") ||
		strings.Contains(help.Long+help.Example+help.Flags().FlagUsages(), "realistic") {
		t.Error("the help shows an old mode name")
	}
}
