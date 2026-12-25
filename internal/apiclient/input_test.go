package apiclient_test

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The node gets the mode name that it knows. The caller always sees "human" and keeps its own options.
func TestInputHumanModeName(t *testing.T) {
	for _, tt := range []struct {
		name, version        string
		typing, motion       string // of the call
		sentTyping, sentMove string
	}{
		{"new node", "", "human", "human", "human", "human"},
		{"new node, old names", "", "fuzzy", "realistic", "human", "human"},
		{"old node", "0.3.1", "human", "human", "fuzzy", "realistic"},
		{"old node, old names", "0.3.1", "fuzzy", "realistic", "fuzzy", "realistic"},
		{"old node, other case", "0.3.1", " Human ", "HUMAN", "fuzzy", "realistic"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			hub, c := recordHub(t)
			if tt.version != "" {
				hub.SetNodeVersion("n1", tt.version)
			}
			typing := &model.TypingOptions{Mode: tt.typing, MinMS: 50, PauseMS: new(0)}
			motion := &model.MotionOptions{Mode: tt.motion, Precision: new(1.0)}
			for _, req := range []model.InputRequest{
				{Action: model.InputType, Text: "a&b", Typing: typing},
				{Action: model.InputKey, Keys: "a b", Typing: &model.TypingOptions{Mode: tt.typing}},
				{Action: model.InputMove, X: 1, Y: 2, Motion: motion},
			} {
				res, err := c.Input(ctx(t), "n1", deskID, req)
				if err != nil || res.Mode != "human" {
					t.Fatalf("%s: %+v %v", req.Action, res, err)
				}
			}
			in := hub.Inputs()
			if len(in) != 3 || in[0].Typing.Mode != tt.sentTyping || in[1].Typing.Mode != tt.sentTyping || in[2].Motion.Mode != tt.sentMove {
				t.Fatalf("sent %+v %+v %+v", in[0].Typing, in[1].Typing, in[2].Motion)
			}
			if in[0].Typing.MinMS != 50 || in[0].Typing.PauseMS == nil || *in[2].Motion.Precision != 1 {
				t.Fatalf("the other options changed: %+v %+v", in[0].Typing, in[2].Motion)
			}
			if typing.Mode != tt.typing || motion.Mode != tt.motion {
				t.Fatalf("the options of the caller changed: %q %q", typing.Mode, motion.Mode)
			}
		})
	}
}

// Only the rare waits bring this text over 5 minutes. A v0.3.1 node has no such wait and takes the text, so the client sends it.
func TestInputRareTextBelowLimitOldNode(t *testing.T) {
	hub, c := recordHub(t)
	hub.SetNodeVersion("n1", "0.3.1")
	req := model.InputRequest{Action: model.InputType, Text: strings.Repeat("a", 3000) + "&",
		Typing: &model.TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100, PauseMS: new(0)}}
	res, err := c.Input(ctx(t), "n1", deskID, req)
	if err != nil || res.Mode != "human" || res.Keys != 3001 || len(hub.Inputs()) != 1 {
		t.Fatalf("%+v %v, %d calls", res, err, len(hub.Inputs()))
	}
	req.Text += "a"
	if _, err := c.Input(ctx(t), "n1", deskID, req); !apiclient.IsBadRequest(err) || len(hub.Inputs()) != 1 {
		t.Fatalf("over the limit of every version: %v, %d calls", err, len(hub.Inputs()))
	}
}

// The other modes go to an old node as before, and the feature gates stay.
func TestInputOtherModesOldNode(t *testing.T) {
	hub, c := recordHub(t)
	hub.SetNodeVersion("n1", "0.3.1")
	res, err := c.Input(ctx(t), "n1", deskID, model.InputRequest{Action: model.InputType, Text: "a", Typing: &model.TypingOptions{Mode: "fixed"}})
	if err != nil || res.Mode != "fixed" || hub.Inputs()[0].Typing.Mode != "fixed" {
		t.Fatalf("fixed: %+v %v", res, err)
	}
	res, err = c.Input(ctx(t), "n1", deskID, model.InputRequest{Action: model.InputMove, Motion: &model.MotionOptions{Mode: "linear"}})
	if err != nil || res.Mode != "linear" || hub.Inputs()[1].Motion.Mode != "linear" {
		t.Fatalf("linear: %+v %v", res, err)
	}
	for _, req := range []model.InputRequest{
		{Action: model.InputType, Text: "a", Typing: &model.TypingOptions{Mode: "realistic"}},
		{Action: model.InputMove, Motion: &model.MotionOptions{Mode: "fuzzy"}},
	} {
		if _, err := c.Input(ctx(t), "n1", deskID, req); !apiclient.IsBadRequest(err) {
			t.Fatalf("an old name of the other device: %v", err)
		}
	}
	hub.SetNodeVersion("n1", "0.2.14")
	_, err = c.Input(ctx(t), "n1", deskID, model.InputRequest{Action: model.InputMove, Motion: &model.MotionOptions{Mode: "human"}})
	if err == nil || !strings.Contains(err.Error(), "motion mode human needs Knoll v0.2.15") {
		t.Fatalf("a node without motion: %v", err)
	}
	if len(hub.Inputs()) != 2 {
		t.Fatalf("refused calls must not reach the node: %+v", hub.Inputs())
	}
}
