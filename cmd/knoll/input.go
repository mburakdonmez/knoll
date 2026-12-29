package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// maxInputFile bounds type --file; the node accepts at most 10000 characters.
const maxInputFile = 1 << 20

type inputFlags struct {
	file, button, typing, motion                string
	double                                      bool
	steps, delayMS, minMS, maxMS, pauseMS, rate int
	duration                                    time.Duration
	curvature, jitter, speedVariance, precision float64
}

func denInputCmd() *cobra.Command {
	var f inputFlags
	cmd := &cobra.Command{
		Use:   "input <den> <action> [args]",
		Short: "Type, press keys, click, move, drag or scroll on the desktop of a den",
		Long: `Send one keyboard or mouse action to the desktop of a den. Coordinates are screenshot pixels.

Actions:
  type <text> | --file <path|->   type the text into the focused window
  keys "<keys>"                    press xdotool keys, for example "ctrl+a Delete Return"
  click <x> <y> [--button] [--double] [--motion ...]
  move <x> <y> [--motion ...]
  drag <x1> <y1> <x2> <y2> [--button] [--motion ...]
  scroll <x> <y> up|down|left|right [--steps]

--typing sets the wait between keys of type and keys:
  immediate  12 ms per key (default). For terminals, editors and long text.
  fixed      --delay-ms after each key (default 60). For apps that drop fast keys.
  human      a random --min-ms..--max-ms after each key (default 40..160), plus a
             random 0..--pause-ms after a blank or punctuation (default 250, type only).
             A rare symbol such as & or ^ also gets a random wait before it: half of
             --min-ms..--max-ms (type only). For sites that watch the typing rhythm.

--motion sets how the pointer goes from where it is to the target of move, click
and drag (for drag: to the start, then the drag itself). The click is always exactly on the target:
  instant      one jump (default). The fastest.
  linear       a straight line at a constant speed, in --duration (default 300ms).
  linear-ease  a straight line that speeds up, then slows down (default 400ms).
  human        a curved path with a bell-shaped speed, a small tremor and
               sometimes a small overshoot, like a hand. Each move varies.
               --duration is the mean time of a move of about 400 px (default
               600ms); each move takes 0.6 to 1.4 times it. For sites that watch the pointer.
  --curvature, --jitter, --speed-variance and --precision are for human only.
  --rate sets the pointer positions a second (default 120).
The estimated time of one action may be at most 5 minutes. The run can take longer.
A key that takes longer than its wait counts with its real time (immediate counts
12 ms per key). Split a text that is over the limit.
Characters outside ASCII need python3 in the den. With more than 10 different
ones in a text, an app that is busy for more than about 0.25 s can get a wrong
character without an error. The clipboard is safer for such a text.
Ctrl-C stops the typing or the move at once.`,
		Example: `  knoll den input dev type "hello world"
  knoll den input dev type --file notes.txt --typing human
  knoll den input dev type "secret" --typing fixed --delay-ms 120
  knoll den input dev keys "ctrl+a Delete"
  knoll den input dev click 640 400 --button right
  knoll den input dev click 640 400 --motion human
  knoll den input dev move 200 300 --motion linear-ease --duration 250ms
  knoll den input dev scroll 640 400 down --steps 5`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			req, err := inputRequest(args[1:], f, cmd.Flags().Changed, newInput(ctx, cmd))
			if err != nil {
				return err
			}
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			eff := apiclient.EffectOther
			if req.Action == model.InputType || req.Action == model.InputKey {
				eff = apiclient.EffectSend
			}
			n, b, err := target(ctx, c, args[0], eff)
			if err != nil {
				return err
			}
			res, err := c.Input(ctx, apiclient.NodeRef(n), b.ID, req)
			if err != nil {
				if ctx.Err() != nil {
					return errors.New("stopped: the node stops the input and logs the number of keys or steps it sent")
				}
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), res)
			}
			sayln(cmd.OutOrStdout(), inputDone(req, res))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.file, "file", "", "type: read the text from this file, - for standard input")
	fl.StringVar(&f.button, "button", "left", "click, drag: left, middle or right")
	fl.BoolVar(&f.double, "double", false, "click: double-click")
	fl.IntVar(&f.steps, "steps", 3, "scroll: wheel clicks")
	fl.StringVar(&f.typing, "typing", "", "type, keys: wait between keys: immediate (default), fixed or human")
	fl.IntVar(&f.delayMS, "delay-ms", 0, "fixed: wait after each key in ms, 1 to 2000 (default 60)")
	fl.IntVar(&f.minMS, "min-ms", 0, "human: shortest wait in ms, 1 to 2000 (default 40)")
	fl.IntVar(&f.maxMS, "max-ms", 0, "human: longest wait in ms, 1 to 2000 (default 160)")
	fl.IntVar(&f.pauseMS, "pause-ms", 0, "human: longest extra pause after a blank or punctuation in ms, 0 to 5000 (default 250)")
	fl.StringVar(&f.motion, "motion", "", "move, click, drag: how the pointer moves: instant (default), linear, linear-ease or human")
	fl.DurationVar(&f.duration, "duration", 0, "motion: time of the move, 20ms to 10s (default linear 300ms, linear-ease 400ms, human 600ms)")
	fl.IntVar(&f.rate, "rate", 0, "motion: pointer positions a second, 10 to 1000 (default 120)")
	fl.Float64Var(&f.curvature, "curvature", 0, "human: bend of the path, 0 to 1 (default 0.3)")
	fl.Float64Var(&f.jitter, "jitter", 0, "human: hand tremor in pixels, 0 to 10 (default 1.5)")
	fl.Float64Var(&f.speedVariance, "speed-variance", 0, "human: how much the time changes between moves, 0 to 1 (default 0.3)")
	fl.Float64Var(&f.precision, "precision", 0, "human: 1 never overshoots the target, lower overshoots more and more often, 0 to 1 (default 0.8)")
	return cmd
}

// inputRequest maps "<action> [args]" and the flags to a request. changed reports set flags.
func inputRequest(args []string, f inputFlags, changed func(string) bool, stdin io.Reader) (model.InputRequest, error) {
	action, args := args[0], args[1:]
	nums := func(names ...string) ([]int, error) {
		if len(args) != len(names) {
			return nil, fmt.Errorf("%s needs %s", action, strings.Join(names, " "))
		}
		out := make([]int, len(args))
		for i, a := range args {
			v, err := strconv.Atoi(a)
			if err != nil {
				return nil, fmt.Errorf("%s: %s must be a number (got %q)", action, names[i], a)
			}
			out[i] = v
		}
		return out, nil
	}
	only := func(allowed string, flags ...string) error {
		for _, fl := range flags {
			if changed(fl) && !strings.Contains(" "+allowed+" ", " "+action+" ") {
				return fmt.Errorf("--%s is not for %s", fl, action)
			}
		}
		return nil
	}
	motionFlags := []string{"motion", "duration", "rate", "curvature", "jitter", "speed-variance", "precision"}
	if err := errors.Join(only("type", "file"), only("click drag", "button"), only("click", "double"), only("scroll", "steps"),
		only("type keys", "typing", "delay-ms", "min-ms", "max-ms", "pause-ms"), only("click move drag", motionFlags...)); err != nil {
		return model.InputRequest{}, err
	}

	var req model.InputRequest
	switch action {
	case "type":
		req.Action = model.InputType
		switch {
		case changed("file") && len(args) > 0:
			return req, errors.New("type: give the text or --file, not both")
		case changed("file"):
			text, err := readInputFile(f.file, stdin)
			if err != nil {
				return req, err
			}
			req.Text = text
		case len(args) == 1:
			req.Text = args[0]
		default:
			return req, errors.New("type needs one text argument (quote it) or --file")
		}
		if req.Text == "" {
			return req, errors.New("type: the text is empty")
		}
	case "keys":
		if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
			return req, errors.New(`keys needs one argument, for example "ctrl+a Delete"`)
		}
		req.Action, req.Keys = model.InputKey, strings.TrimSpace(args[0])
	case "click", "move":
		v, err := nums("x", "y")
		if err != nil {
			return req, err
		}
		req.Action, req.X, req.Y = model.InputMove, v[0], v[1]
		if action == "click" {
			req.Action, req.Button = model.InputClick, f.button
			if f.double {
				req.Action, req.Button = model.InputDoubleClick, ""
				if changed("button") && f.button != "left" {
					return req, errors.New("--double clicks the left button only")
				}
			}
		}
	case "drag":
		v, err := nums("x1", "y1", "x2", "y2")
		if err != nil {
			return req, err
		}
		req = model.InputRequest{Action: model.InputDrag, X: v[0], Y: v[1], ToX: v[2], ToY: v[3], Button: f.button}
	case "scroll":
		if len(args) != 3 {
			return req, errors.New("scroll needs x y and up, down, left or right")
		}
		dir := args[2]
		args = args[:2]
		v, err := nums("x", "y")
		if err != nil {
			return req, err
		}
		if f.steps < 1 {
			return req, errors.New("--steps must be at least 1")
		}
		req = model.InputRequest{Action: model.InputScroll, X: v[0], Y: v[1]}
		switch dir {
		case "down":
			req.DY = f.steps
		case "up":
			req.DY = -f.steps
		case "right":
			req.DX = f.steps
		case "left":
			req.DX = -f.steps
		default:
			return req, fmt.Errorf("scroll direction %q: use up, down, left or right", dir)
		}
	default:
		return req, fmt.Errorf("unknown action %q: use type, keys, click, move, drag or scroll", action)
	}

	if changed("typing") || changed("delay-ms") || changed("min-ms") || changed("max-ms") || changed("pause-ms") {
		req.Typing = &model.TypingOptions{Mode: f.typing, DelayMS: f.delayMS, MinMS: f.minMS, MaxMS: f.maxMS}
		if changed("pause-ms") {
			req.Typing.PauseMS = &f.pauseMS
		}
	}
	if _, err := req.ResolveTyping(); err != nil {
		return req, err
	}
	if slices.ContainsFunc(motionFlags, changed) {
		set := func(name string, v float64) *float64 {
			if !changed(name) {
				return nil
			}
			return &v
		}
		req.Motion = &model.MotionOptions{Mode: f.motion, StepsPerSec: f.rate, Curvature: set("curvature", f.curvature),
			JitterPX: set("jitter", f.jitter), SpeedVariance: set("speed-variance", f.speedVariance), Precision: set("precision", f.precision)}
		if changed("duration") {
			if f.duration < time.Millisecond {
				return req, fmt.Errorf("--duration must be %dms to %ds (got %s)", model.MinMotionDurationMS, model.MaxMotionDurationMS/1000, f.duration)
			}
			req.Motion.DurationMS = int(f.duration.Round(time.Millisecond) / time.Millisecond)
		}
	}
	if _, err := req.ResolveMotion(); err != nil {
		return req, err
	}
	return req, nil
}

func readInputFile(path string, stdin io.Reader) (string, error) {
	r := stdin
	if path != "-" {
		fh, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer fh.Close()
		r = fh
	}
	b, err := io.ReadAll(io.LimitReader(r, maxInputFile+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxInputFile {
		return "", fmt.Errorf("--file is over %d bytes", maxInputFile)
	}
	return string(b), nil
}

// inputDone is the line printed after an action.
func inputDone(req model.InputRequest, res model.InputResult) string {
	var s string
	switch req.Action {
	case model.InputType:
		s = fmt.Sprintf("Typed %d characters", len([]rune(req.Text)))
	case model.InputKey:
		s = "Pressed " + req.Keys
	case model.InputClick:
		s = fmt.Sprintf("Clicked %s at (%d, %d)", req.Button, req.X, req.Y)
	case model.InputDoubleClick:
		s = fmt.Sprintf("Double-clicked at (%d, %d)", req.X, req.Y)
	case model.InputMove:
		s = fmt.Sprintf("Moved the mouse to (%d, %d)", req.X, req.Y)
	case model.InputDrag:
		s = fmt.Sprintf("Dragged from (%d, %d) to (%d, %d)", req.X, req.Y, req.ToX, req.ToY)
	case model.InputScroll:
		s = fmt.Sprintf("Scrolled at (%d, %d)", req.X, req.Y)
	}
	if res.Mode != "" && res.Final != nil {
		s += " " + res.MotionNote(req.Motion)
	} else if res.Mode != "" {
		s += fmt.Sprintf(" in %.1f s (typing %s)", float64(res.DurationMS)/1000, res.Mode)
	}
	return s + "."
}
