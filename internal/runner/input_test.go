package runner

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestXdotoolArgs(t *testing.T) {
	disp := &model.Display{Width: 1280, Height: 800}
	tests := []struct {
		name string
		req  model.InputRequest
		want []string
	}{
		{"click default left", model.InputRequest{Action: "click", X: 10, Y: 20},
			[]string{"mousemove", "10", "20", "click", "1"}},
		{"click right", model.InputRequest{Action: "click", X: 0, Y: 0, Button: "right"},
			[]string{"mousemove", "0", "0", "click", "3"}},
		{"double click middle", model.InputRequest{Action: "double_click", X: 5, Y: 6, Button: "Middle"},
			[]string{"mousemove", "5", "6", "click", "--repeat", "2", "--delay", "80", "2"}},
		{"move", model.InputRequest{Action: "move", X: 1279, Y: 799},
			[]string{"mousemove", "1279", "799"}},
		{"drag", model.InputRequest{Action: "drag", X: 1, Y: 2, ToX: 300, ToY: 400},
			[]string{"mousemove", "1", "2", "mousedown", "1", "sleep", "0.1", "mousemove", "300", "400", "sleep", "0.1", "mouseup", "1"}},
		{"type keeps leading dash and unicode", model.InputRequest{Action: "type", Text: "-rf ünï"},
			[]string{"type", "--clearmodifiers", "--delay", "12", "--", "-rf ünï"}},
		{"key combo", model.InputRequest{Action: "key", Keys: "ctrl+c"},
			[]string{"key", "--clearmodifiers", "--", "ctrl+c"}},
		{"key aliases and sequence", model.InputRequest{Action: "key", Keys: "Control+Shift+t enter cmd+l esc"},
			[]string{"key", "--clearmodifiers", "--", "ctrl+shift+t", "Return", "super+l", "Escape"}},
		{"key single letters stay", model.InputRequest{Action: "key", Keys: "ctrl+A"},
			[]string{"key", "--clearmodifiers", "--", "ctrl+A"}},
		{"key plus sign", model.InputRequest{Action: "key", Keys: "+"},
			[]string{"key", "--clearmodifiers", "--", "plus"}},
		{"key symbols and key codes", model.InputRequest{Action: "key", Keys: "& ctrl+/ 7 08 255"},
			[]string{"key", "--clearmodifiers", "--", "ampersand", "ctrl+slash", "7", "08", "255"}},
		{"nine keys at the same time", model.InputRequest{Action: "key", Keys: "a+b+c+d+e+f+g+h+i"},
			[]string{"key", "--clearmodifiers", "--", "a+b+c+d+e+f+g+h+i"}},
		{"scroll down here", model.InputRequest{Action: "scroll", DY: 3},
			[]string{"click", "--repeat", "3", "--delay", "20", "5"}},
		{"scroll up and left at point", model.InputRequest{Action: "scroll", X: 100, Y: 50, DX: -2, DY: -1},
			[]string{"mousemove", "100", "50", "click", "--repeat", "1", "--delay", "20", "4", "click", "--repeat", "2", "--delay", "20", "6"}},
		{"scroll right", model.InputRequest{Action: "scroll", DX: 4},
			[]string{"click", "--repeat", "4", "--delay", "20", "7"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := xdotoolArgs(tt.req, disp)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestXdotoolArgsRejects(t *testing.T) {
	disp := &model.Display{Width: 1280, Height: 800}
	tests := []struct {
		name string
		req  model.InputRequest
	}{
		{"unknown action", model.InputRequest{Action: "tap"}},
		{"empty action", model.InputRequest{}},
		{"negative x", model.InputRequest{Action: "click", X: -1, Y: 3}},
		{"x at width", model.InputRequest{Action: "click", X: 1280, Y: 3}},
		{"y at height", model.InputRequest{Action: "move", X: 1, Y: 800}},
		{"drag target outside", model.InputRequest{Action: "drag", X: 1, Y: 1, ToX: 2000, ToY: 1}},
		{"bad button", model.InputRequest{Action: "click", Button: "back"}},
		{"empty text", model.InputRequest{Action: "type"}},
		{"text too long", model.InputRequest{Action: "type", Text: strings.Repeat("a", maxTypeText+1)}},
		{"invalid utf8", model.InputRequest{Action: "type", Text: "\xff"}},
		{"empty keys", model.InputRequest{Action: "key", Keys: "  "}},
		{"dangling plus", model.InputRequest{Action: "key", Keys: "ctrl+"}},
		{"ten keys at the same time", model.InputRequest{Action: "key", Keys: "a+b+c+d+e+f+g+h+i+j"}},
		{"key code too high", model.InputRequest{Action: "key", Keys: "256"}},
		{"key code too low", model.InputRequest{Action: "key", Keys: "ctrl+07"}},
		{"key code out of range", model.InputRequest{Action: "key", Keys: "99999999999999999999"}},
		{"control char in key", model.InputRequest{Action: "key", Keys: "a\x01"}},
		{"scroll without delta", model.InputRequest{Action: "scroll", X: 3, Y: 3}},
		{"scroll too far", model.InputRequest{Action: "scroll", DY: maxScrollSteps + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := xdotoolArgs(tt.req, disp)
			if Code(err) != model.ErrBadRequest {
				t.Fatalf("want bad_request, got %v (%q)", Code(err), err)
			}
		})
	}
}

func TestXdotoolArgsWithoutDisplayOnlyRejectsNegative(t *testing.T) {
	if _, err := xdotoolArgs(model.InputRequest{Action: "click", X: 5000, Y: 5000}, nil); err != nil {
		t.Fatalf("unknown display must not bound coordinates: %v", err)
	}
	if _, err := xdotoolArgs(model.InputRequest{Action: "click", X: -5, Y: 0}, nil); Code(err) != model.ErrBadRequest {
		t.Fatalf("negative coordinates must fail, got %v", err)
	}
}
