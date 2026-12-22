package runner_test

import (
	"bufio"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// The input API of the node takes "human" and, from an older client, the old names. It always answers "human".
func TestInputAPIModeNames(t *testing.T) {
	x, y := 0, 0
	r := runner.NewFakeRunner(t, func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if opts.Stdin == nil {
			return backend.ExecResult{}, nil
		}
		for sc := bufio.NewScanner(opts.Stdin); sc.Scan(); { // an xdotool that does not sleep
			switch f := strings.Fields(sc.Text()); f[0] {
			case "getdisplaygeometry":
				fmt.Fprintln(opts.Stdout, "1280 800")
			case "getmouselocation":
				fmt.Fprintf(opts.Stdout, "x:%d y:%d screen:0 window:1\n", x, y)
			case "mousemove":
				_, _ = fmt.Sscan(f[1]+" "+f[2], &x, &y)
			}
		}
		return backend.ExecResult{}, nil
	})
	a := &actHarness{t: t, r: r, h: nodeapi.New(r)}
	var b model.Den
	if code := a.call("POST", "/api/v1/dens", model.CreateDenRequest{Kind: model.KindDesktop}, &b); code != 201 {
		t.Fatalf("create: %d", code)
	}
	runner.WaitState(t, r, b.ID, model.StateRunning)
	path := "/api/v1/dens/" + b.ID + "/input"
	for _, tt := range []struct {
		mode           string
		typing, motion int // status
	}{{"human", 200, 200}, {" Human ", 200, 200}, {"fuzzy", 200, 400}, {"Fuzzy", 200, 400}, {"realistic", 400, 200}, {"fast", 400, 400}} {
		for _, c := range []struct {
			req  map[string]any
			want int
		}{
			{map[string]any{"action": "type", "text": "&", "typing": map[string]any{"mode": tt.mode}}, tt.typing},
			{map[string]any{"action": "key", "keys": "a b", "typing": map[string]any{"mode": tt.mode}}, tt.typing},
			{map[string]any{"action": "move", "x": 9, "y": 9, "motion": map[string]any{"mode": tt.mode}}, tt.motion},
		} {
			var res model.InputResult
			if code := a.call("POST", path, c.req, &res); code != c.want || code == 200 && res.Mode != "human" {
				t.Errorf("%v: status %d mode %q, want %d", c.req, code, res.Mode, c.want)
			}
		}
	}
}
