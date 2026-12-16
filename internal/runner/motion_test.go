package runner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

func resolved(t *testing.T, m model.MotionOptions) model.MotionOptions {
	t.Helper()
	o, err := m.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	return o
}

var screen = model.Position{X: 1280, Y: 800}

func TestMotionLinearScript(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionLinear, DurationMS: 100})
	req := model.InputRequest{Action: model.InputClick, X: 130, Y: 100, Button: "right"}
	p, err := planMotion(req, o, model.Position{X: 100, Y: 100}, screen, 50, time.Millisecond, seeded())
	if err != nil {
		t.Fatal(err)
	}
	want := "sleep 0.019000\nmousemove 106 100\nsleep 0.019000\nmousemove 112 100\nsleep 0.019000\nmousemove 118 100\n" +
		"sleep 0.019000\nmousemove 124 100\nsleep 0.019000\nmousemove 130 100\ngetmouselocation\nclick 3\n"
	if p.script != want || p.steps() != 5 || p.legs[0].total != 100*time.Millisecond {
		t.Fatalf("script\n%s\nwant\n%s(steps %d, total %s)", p.script, want, p.steps(), p.legs[0].total)
	}
	// No distance: one step, no sleep.
	p, _ = planMotion(model.InputRequest{Action: model.InputMove, X: 7, Y: 8}, o, model.Position{X: 7, Y: 8}, screen, 120, 0, seeded())
	if p.script != "mousemove 7 8\ngetmouselocation\n" {
		t.Fatalf("no distance: %q", p.script)
	}
}

func TestMotionLinearConstantSpeed(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionLinear, DurationMS: 500})
	leg := motionPath(o, model.Position{X: 10, Y: 700}, model.Position{X: 1210, Y: 100}, screen, 120, seeded())
	if len(leg.steps) != 60 {
		t.Fatalf("steps %d, want 60", len(leg.steps))
	}
	to := vec{1210, 100}
	prevDist, prevAt := math.Inf(1), time.Duration(0)
	for i, s := range leg.steps {
		d := to.sub(vec{float64(s.X), float64(s.Y)}).len()
		if d > prevDist || s.At <= prevAt {
			t.Fatalf("step %d: progress must be monotone: %+v (distance %.1f after %.1f)", i, s, d, prevDist)
		}
		if gap := prevDist - d; i > 0 && math.Abs(gap-22.36) > 1.5 {
			t.Fatalf("step %d: moved %.2f px, want a constant 22.36", i, gap)
		}
		prevDist, prevAt = d, s.At
	}
}

func TestMotionEaseProfile(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionLinearEase, DurationMS: 400})
	leg := motionPath(o, model.Position{X: 0, Y: 400}, model.Position{X: 1000, Y: 400}, screen, 100, seeded())
	if len(leg.steps) < 36 || len(leg.steps) > 40 || leg.total != 400*time.Millisecond {
		t.Fatalf("steps %d total %s", len(leg.steps), leg.total)
	}
	// speed is the speed in px/ms into the first step at or after ms.
	speed := func(ms int) float64 {
		for i := 1; i < len(leg.steps); i++ {
			if s := leg.steps[i]; s.At >= time.Duration(ms)*time.Millisecond {
				p := leg.steps[i-1]
				return float64(s.X-p.X) / float64((s.At-p.At)/time.Millisecond)
			}
		}
		return 0
	}
	start, quarter, mid, end := speed(30), speed(100), speed(200), speed(400)
	if start > 0.3 || end > 0.3 || mid < 3.5 || quarter >= mid || speed(300) >= mid {
		t.Fatalf("ease-in-out speeds (px/ms): start %.2f, 25%% %.2f, middle %.2f, end %.2f", start, quarter, mid, end)
	}
	for i := 1; i < len(leg.steps); i++ {
		if leg.steps[i].X < leg.steps[i-1].X || leg.steps[i].Y != 400 {
			t.Fatalf("step %d goes back or off the line: %+v", i, leg.steps[i])
		}
	}
}

// Every mode ends exactly on the target and stays on the display, also with the strongest noise near the edges.
func TestMotionEndsOnTargetInBounds(t *testing.T) {
	rng := rand.New(rand.NewChaCha8([32]byte{9}))
	modes := []model.MotionOptions{
		{Mode: model.MotionLinear}, {Mode: model.MotionLinearEase},
		{Mode: model.MotionRealistic},
		{Mode: model.MotionRealistic, Curvature: new(1.0), JitterPX: new(10.0), Precision: new(0.0), SpeedVariance: new(1.0)},
	}
	edge := func() int {
		if rng.IntN(3) == 0 {
			return 0
		}
		return rng.IntN(1280)
	}
	for _, m := range modes {
		o := resolved(t, m)
		for i := range 300 {
			from := model.Position{X: edge(), Y: min(edge(), 799)}
			to := model.Position{X: rng.IntN(1280), Y: rng.IntN(800)}
			if i%5 == 0 {
				to = model.Position{X: 1279 * rng.IntN(2), Y: 799 * rng.IntN(2)} // a corner
			}
			leg := motionPath(o, from, to, screen, 120, rng)
			last := leg.steps[len(leg.steps)-1]
			if last.X != to.X || last.Y != to.Y || last.At != leg.total {
				t.Fatalf("%s %v→%v: ends at %+v (total %s)", o.Mode, from, to, last, leg.total)
			}
			prev := time.Duration(-1)
			for _, s := range leg.steps {
				if s.X < 0 || s.Y < 0 || s.X >= screen.X || s.Y >= screen.Y || s.At < prev {
					t.Fatalf("%s %v→%v: step %+v off the display or back in time", o.Mode, from, to, s)
				}
				prev = s.At
			}
		}
	}
}

func TestMotionRealisticVaries(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionRealistic, Precision: new(0.5)})
	rng := seeded()
	from, to := model.Position{X: 100, Y: 600}, model.Position{X: 600, Y: 300}
	dist := math.Hypot(500, 300)
	totals, bends, overshoots, paths := map[time.Duration]bool{}, map[float64]bool{}, map[float64]bool{}, map[string]bool{}
	over := 0
	for range 20 {
		leg := motionPath(o, from, to, screen, 120, rng)
		if f := float64(leg.total) / float64(600*time.Millisecond); f < model.MotionMinFactor-0.01 || f > model.MotionMaxFactor+0.01 {
			t.Fatalf("time %s is %.2f times the duration", leg.total, f)
		}
		if bound := 0.5 * min(20, 0.06*dist); leg.overshoot > bound {
			t.Fatalf("overshoot %.1f px over the bound %.1f", leg.overshoot, bound)
		}
		if leg.overshoot > 0 {
			over++
			overshoots[leg.overshoot] = true
		}
		totals[leg.total], bends[leg.bend] = true, true
		paths[fmt.Sprint(leg.steps)] = true
	}
	if len(totals) != 20 || len(bends) != 20 || len(paths) != 20 || over < 5 || len(overshoots) != over {
		t.Fatalf("20 moves: %d times, %d bends, %d paths, %d overshoots (%d different)", len(totals), len(bends), len(paths), over, len(overshoots))
	}
}

func TestMotionOvershootFollowsPrecision(t *testing.T) {
	rng := seeded()
	from, to := model.Position{X: 100, Y: 400}, model.Position{X: 1100, Y: 400}
	count := func(precision float64) (n int, maxSize, maxPast float64) {
		o := resolved(t, model.MotionOptions{Mode: model.MotionRealistic, Precision: new(precision), JitterPX: new(0.0)})
		for range 200 {
			leg := motionPath(o, from, to, screen, 120, rng)
			if leg.overshoot > 0 {
				n++
			}
			maxSize = max(maxSize, leg.overshoot)
			for _, s := range leg.steps {
				maxPast = max(maxPast, float64(s.X-to.X))
			}
		}
		return n, maxSize, maxPast
	}
	if n, _, past := count(1); n != 0 || past > 0 {
		t.Fatalf("precision 1: %d overshoots, %.0f px past the target", n, past)
	}
	n8, size8, _ := count(0.8)
	n0, size0, past0 := count(0)
	if n0 != 200 || size0 > 20 || size0 < 15 || past0 < 15 || past0 > 21 {
		t.Fatalf("precision 0: %d overshoots, largest %.1f px, %.0f px past", n0, size0, past0)
	}
	if n8 < 60 || n8 > 140 || size8 > 4 {
		t.Fatalf("precision 0.8: %d of 200 overshoot (want about half), largest %.1f px (bound 4)", n8, size8)
	}
}

func TestMotionTimeFollowsDistance(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionRealistic, SpeedVariance: new(0.0), Precision: new(1.0)})
	from := model.Position{X: 10, Y: 400}
	prev := time.Duration(0)
	for _, d := range []int{40, 100, 400, 1200} {
		leg := motionPath(o, from, model.Position{X: 10 + d, Y: 400}, screen, 120, seeded())
		if leg.total <= prev || leg.total < 360*time.Millisecond || leg.total > 840*time.Millisecond {
			t.Fatalf("%d px: %s (previous %s)", d, leg.total, prev)
		}
		if d == 400 && (leg.total < 590*time.Millisecond || leg.total > 610*time.Millisecond) {
			t.Fatalf("400 px takes %s, want the duration 600ms", leg.total)
		}
		prev = leg.total
	}
}

func TestMotionScriptStructure(t *testing.T) {
	o := resolved(t, model.MotionOptions{Mode: model.MotionRealistic, Precision: new(0.0)})
	req := model.InputRequest{Action: model.InputDrag, X: 300, Y: 300, ToX: 700, ToY: 500}
	p, err := planMotion(req, o, model.Position{X: 1000, Y: 100}, screen, 120, stepCostRunsc, seeded())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for line := range strings.Lines(p.script) {
		f := strings.Fields(line)
		if k := f[0]; len(kinds) == 0 || kinds[len(kinds)-1] != k || k != "mousemove" && k != "sleep" {
			kinds = append(kinds, k)
		}
	}
	got := strings.Join(kinds, " ")
	want := "sleep mousemove sleep mousemove getmouselocation sleep mousedown sleep mousemove sleep mousemove getmouselocation sleep mouseup"
	if !strings.HasPrefix(got, "sleep mousemove") || !strings.Contains(p.script, "mousemove 300 300\ngetmouselocation\nsleep 0.") ||
		!strings.HasSuffix(p.script, "mousemove 700 500\ngetmouselocation\nsleep 0.1\nmouseup 1\n") || len(p.legs) != 2 {
		t.Fatalf("drag script structure %q, want like %q", got, want)
	}
	if _, err := planMotion(model.InputRequest{Action: model.InputMove, X: 1300, Y: 5}, o, model.Position{}, screen, 120, 0, seeded()); Code(err) != model.ErrBadRequest {
		t.Fatalf("target outside the display: %v", err)
	}
}

func TestMotionHelpers(t *testing.T) {
	if got := maxStepsPerSec(stepCostRunsc); got != 277 {
		t.Fatalf("runsc rate %d", got)
	}
	if got := maxStepsPerSec(stepCostRunc); got < model.MaxMotionStepsPerSec {
		t.Fatalf("runc rate %d must not limit", got)
	}
	if p, ok := parseLocation("x:12 y:34 screen:0 window:5"); !ok || p != (model.Position{X: 12, Y: 34}) {
		t.Fatal("location")
	}
	if _, ok := parseLocation("x:12"); ok {
		t.Fatal("half a location")
	}
	if p, ok := parseGeometry("1280 800"); !ok || p != screen {
		t.Fatal("geometry")
	}
	o := resolved(t, model.MotionOptions{Mode: model.MotionLinear, DurationMS: 100})
	p, _ := planMotion(model.InputRequest{Action: model.InputMove, X: 200, Y: 0}, o, model.Position{}, screen, 100, 0, seeded())
	if p.stepsBy(0) != 0 || p.stepsBy(55*time.Millisecond) != 5 || p.stepsBy(time.Second) != 10 {
		t.Fatalf("stepsBy %d %d %d", p.stepsBy(0), p.stepsBy(55*time.Millisecond), p.stepsBy(time.Second))
	}
	res := model.InputResult{Mode: "realistic", DurationMS: 640, Steps: 70, StepsPerSec: 277}
	if got := res.MotionNote(&model.MotionOptions{Mode: "realistic", StepsPerSec: 500}); got !=
		"in 0.6 s (motion realistic, 70 steps; rate lowered from 500 to 277 steps a second, the most this den follows)" {
		t.Fatal(got)
	}
}

// fakeXdotool runs an "xdotool -" script like xdotool: line by line as it comes. It sleeps for real.
type fakeXdotool struct {
	mu      sync.Mutex
	pos     model.Position
	actions []string
}

func (x *fakeXdotool) run(ctx context.Context, opts backend.ExecOptions) error {
	if opts.Stdin == nil {
		return nil
	}
	sc := bufio.NewScanner(opts.Stdin)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		x.mu.Lock()
		switch f[0] {
		case "getdisplaygeometry":
			fmt.Fprintln(opts.Stdout, "1280 800")
		case "getmouselocation":
			fmt.Fprintf(opts.Stdout, "x:%d y:%d screen:0 window:7\n", x.pos.X, x.pos.Y)
		case "mousemove":
			_, _ = fmt.Sscan(f[1]+" "+f[2], &x.pos.X, &x.pos.Y)
		case "sleep":
			var s float64
			_, _ = fmt.Sscan(f[1], &s)
			x.mu.Unlock()
			time.Sleep(time.Duration(s * float64(time.Second)))
			x.mu.Lock()
		default:
			x.actions = append(x.actions, fmt.Sprintf("%s at %d,%d", strings.Join(f, " "), x.pos.X, x.pos.Y))
		}
		x.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return sc.Err()
}

func TestMotionInputExec(t *testing.T) {
	r, f, id := desktopRunner(t)
	x := &fakeXdotool{pos: model.Position{X: 640, Y: 400}}
	var cmds [][]string
	f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		cmds = append(cmds, opts.Cmd)
		return backend.ExecResult{}, x.run(ctx, opts)
	}
	ctx := context.Background()
	res, err := r.Input(ctx, id, model.InputRequest{Action: model.InputMove, X: 10, Y: 20, Motion: &model.MotionOptions{Mode: "linear", DurationMS: 50}})
	if err != nil || res.Mode != "linear" || res.Steps != 6 || res.StepsPerSec != 120 || res.Final == nil || *res.Final != (model.Position{X: 10, Y: 20}) {
		t.Fatalf("move: %+v %v", res, err)
	}
	if len(cmds) != 1 || strings.Join(cmds[0], " ") != "xdotool -" {
		t.Fatalf("one exec: %q", cmds)
	}
	res, err = r.Input(ctx, id, model.InputRequest{Action: model.InputClick, X: 500, Y: 300, Motion: &model.MotionOptions{Mode: "realistic", DurationMS: 100}})
	if err != nil || res.Final == nil || *res.Final != (model.Position{X: 500, Y: 300}) || res.DurationMS < 50 {
		t.Fatalf("click: %+v %v", res, err)
	}
	_, err = r.Input(ctx, id, model.InputRequest{Action: model.InputDrag, X: 100, Y: 100, ToX: 200, ToY: 150, Button: "middle",
		Motion: &model.MotionOptions{Mode: "linear-ease", DurationMS: 40}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(x.actions, "; "); got != "click 1 at 500,300; mousedown 2 at 100,100; mouseup 2 at 200,150" {
		t.Fatalf("presses: %s", got)
	}
	// Instant motion and no motion take the old path: one xdotool command.
	if _, err := r.Input(ctx, id, model.InputRequest{Action: model.InputClick, X: 1, Y: 2, Motion: &model.MotionOptions{Mode: "instant"}}); err != nil ||
		strings.Join(cmds[len(cmds)-1], " ") != "xdotool mousemove 1 2 click 1" {
		t.Fatalf("instant: %q %v", cmds[len(cmds)-1], err)
	}
	if _, err := r.Input(ctx, id, model.InputRequest{Action: model.InputType, Text: "a", Motion: &model.MotionOptions{Mode: "linear"}}); Code(err) != model.ErrBadRequest {
		t.Fatalf("motion on type: %v", err)
	}
	if _, err := r.Input(ctx, id, model.InputRequest{Action: model.InputMove, X: 1, Y: 1, Motion: &model.MotionOptions{Mode: "linear", Precision: new(1.0)}}); Code(err) != model.ErrBadRequest {
		t.Fatalf("precision on linear: %v", err)
	}
}

// Someone else moved the pointer between the last step and the check: the call fails.
func TestMotionInputChecksFinal(t *testing.T) {
	r, f, id := desktopRunner(t)
	f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		sc := bufio.NewScanner(opts.Stdin)
		for sc.Scan() {
			switch sc.Text() {
			case "getdisplaygeometry":
				fmt.Fprintln(opts.Stdout, "1280 800")
			case "getmouselocation":
				fmt.Fprintln(opts.Stdout, "x:3 y:4 screen:0 window:7")
			}
		}
		return backend.ExecResult{}, nil
	}
	_, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputMove, X: 9, Y: 9, Motion: &model.MotionOptions{Mode: "linear", DurationMS: 20}})
	if Code(err) != model.ErrInternal || !strings.Contains(err.Error(), "not at the target 9,9") {
		t.Fatalf("want internal error, got %v", err)
	}
}

func TestMotionInputCancel(t *testing.T) {
	r, f, id := desktopRunner(t)
	var mu sync.Mutex
	var stop []string
	var marker string
	moving, killed := make(chan struct{}), make(chan struct{})
	f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if opts.Stdin == nil {
			mu.Lock()
			stop = opts.Cmd
			mu.Unlock()
			close(killed)
			_, _ = io.WriteString(opts.Stdout, "x:50 y:60 screen:0 window:7\n")
			return backend.ExecResult{}, nil
		}
		mu.Lock()
		marker = opts.Env["KNOLL_INPUT"]
		mu.Unlock()
		sc := bufio.NewScanner(opts.Stdin)
		for sc.Scan() {
			switch sc.Text() {
			case "getdisplaygeometry":
				fmt.Fprintln(opts.Stdout, "1280 800")
			case "getmouselocation":
				fmt.Fprintln(opts.Stdout, "x:0 y:0 screen:0 window:7")
				select {
				case <-moving:
				default:
					close(moving)
				}
			}
		}
		<-killed
		return backend.ExecResult{ExitCode: 143}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-moving; time.Sleep(300 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := r.Input(ctx, id, model.InputRequest{Action: model.InputMove, X: 1000, Y: 0, Motion: &model.MotionOptions{Mode: "linear", DurationMS: 1000, StepsPerSec: 10}})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "after about 3 of 10 steps, pointer at 50,60") {
		t.Fatalf("want canceled after about 3 of 10 steps, got %v", err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("cancel took %s", d)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stop) != 4 || !strings.HasPrefix(stop[2], stopInputScript) || stop[3] != marker || marker == "" {
		t.Fatalf("stop exec %q, marker %q", stop, marker)
	}
}
