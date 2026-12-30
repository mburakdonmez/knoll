package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// motionStartLines asks the den for the display size and the pointer position. The path starts there.
const motionStartLines = "getdisplaygeometry\ngetmouselocation\n"

// motionStartTimeout bounds the wait for the answer to motionStartLines.
const motionStartTimeout = 15 * time.Second

// timedLine is one output line and the time it came.
type timedLine struct {
	text string
	at   time.Time
}

// lineFeed collects the output lines of an exec as they come.
type lineFeed struct {
	mu     sync.Mutex
	part   []byte
	lines  []timedLine
	notify chan struct{}
}

func newLineFeed() *lineFeed { return &lineFeed{notify: make(chan struct{}, 1)} }

func (f *lineFeed) Write(p []byte) (int, error) {
	now := time.Now()
	f.mu.Lock()
	f.part = append(f.part, p...)
	for {
		i := bytes.IndexByte(f.part, '\n')
		if i < 0 {
			break
		}
		f.lines = append(f.lines, timedLine{strings.TrimSpace(string(f.part[:i])), now})
		f.part = f.part[i+1:]
	}
	f.mu.Unlock()
	select {
	case f.notify <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (f *lineFeed) snapshot() []timedLine {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]timedLine(nil), f.lines...)
}

// motionInput runs a move, click, double_click or drag with a motion other
// than instant in one "xdotool -" exec. It writes motionStartLines first,
// reads the answer, then writes the path from there. Cancel ctx to stop at once.
func (r *Runner) motionInput(ctx context.Context, id string, req model.InputRequest, o model.MotionOptions) (model.InputResult, error) {
	out := model.InputResult{Mode: o.Mode}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return out, err
	}
	r.touch(rec.ID)
	stepCost := stepCostRunc
	if rec.Isolation == model.RuntimeRunsc {
		stepCost = stepCostRunsc
	}
	out.StepsPerSec = min(o.StepsPerSec, maxStepsPerSec(stepCost))
	legs := 1
	if req.Action == model.InputDrag {
		legs = 2
	}
	timeout := 30*time.Second + time.Duration(legs)*o.MotionLongest()*3/2
	marker := randomHex(8)
	stdin, script := io.Pipe()
	feed := newLineFeed()
	errb := capped{max: maxInputErrors}
	opts := backend.ExecOptions{
		Cmd: []string{"xdotool", "-"}, User: r.displayUser(rec), Timeout: timeout,
		Env:   map[string]string{"DISPLAY": ":1", "KNOLL_INPUT": marker},
		Stdin: stdin, Stdout: feed, Stderr: &errb,
	}
	// The exec outlives a cancel until the stop exec kills it.
	execCtx, cancelExec := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelExec()
	type execEnd struct {
		res backend.ExecResult
		err error
	}
	done := make(chan execEnd, 1)
	go func() {
		res, err := be.Exec(execCtx, rec.ContainerID, opts)
		_ = stdin.CloseWithError(io.ErrClosedPipe) // unblocks a pending write
		done <- execEnd{res, err}
	}()
	write := func(s string, last bool) {
		go func() {
			if _, err := io.WriteString(script, s); err == nil && last {
				_ = script.Close()
			}
		}()
	}
	write(motionStartLines, false)

	var plan motionPlan
	var end execEnd
	finished, planned := false, false
	var startAt time.Time
	// stop kills the xdotool, reads where the pointer stopped and returns cause with the progress.
	stop := func(cause error) error {
		_ = script.Close()
		sent := 0
		if !startAt.IsZero() {
			sent = plan.stepsBy(time.Since(startAt))
		}
		stopCtx, cancel := context.WithTimeout(execCtx, 10*time.Second)
		var where bytes.Buffer
		_, kerr := be.Exec(stopCtx, rec.ContainerID, backend.ExecOptions{
			Cmd:  []string{"/bin/sh", "-c", stopInputScript + "; xdotool getmouselocation 2>/dev/null; true", marker},
			User: opts.User, Env: map[string]string{"DISPLAY": ":1"}, Stdout: &where,
		})
		cancel()
		if !finished {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				cancelExec()
				<-done
			}
		}
		at := "unknown"
		if p, ok := parseLocation(where.String()); ok {
			at = fmt.Sprintf("%d,%d", p.X, p.Y)
		}
		r.log.Info("input stopped", "den", rec.Name, "action", req.Action, "motion", o.Mode, "steps", plan.steps(),
			"steps_sent", sent, "pointer", at, "after", time.Since(startAt).Round(time.Millisecond), "stop_err", kerr)
		if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
			return fmt.Errorf("input stopped after about %d of %d steps, pointer at %s: %w", sent, plan.steps(), at, cause)
		}
		return fmt.Errorf("%w; steps sent: about %d of %d, pointer at %s", cause, sent, plan.steps(), at)
	}
	waitStart := time.NewTimer(motionStartTimeout)
	defer waitStart.Stop()
	for !finished && !planned {
		if lines := feed.snapshot(); len(lines) >= 2 {
			bounds, ok1 := parseGeometry(lines[0].text)
			start, ok2 := parseLocation(lines[1].text)
			if !ok1 || !ok2 {
				return out, stop(errorf(model.ErrInternal, "xdotool start lines: %q %q", lines[0].text, lines[1].text))
			}
			if plan, err = planMotion(req, o, start, bounds, out.StepsPerSec, stepCost, motionRand()); err != nil {
				_ = script.Close()
				return out, err
			}
			out.Steps, startAt, planned = plan.steps(), lines[1].at, true
			write(plan.script, true)
			break
		}
		select {
		case <-feed.notify:
		case end = <-done:
			finished = true
		case <-waitStart.C:
			return out, stop(errorf(model.ErrUnavailable, "the den did not report the pointer position within %s", motionStartTimeout))
		case <-ctx.Done():
			return out, stop(ctx.Err())
		}
	}
	if !finished {
		select {
		case end = <-done:
			finished = true
		case <-ctx.Done():
			return out, stop(ctx.Err())
		}
	}
	if end.err != nil {
		return out, end.err
	}
	if end.res.TimedOut {
		return out, stop(errorf(model.ErrUnavailable, "xdotool timed out after %s", timeout))
	}
	if end.res.ExitCode != 0 {
		return out, errorf(model.ErrInternal, "xdotool exit %d: %s", end.res.ExitCode, strings.TrimSpace(errb.String()))
	}
	if !planned {
		return out, errorf(model.ErrInternal, "xdotool ended before it reported the pointer position: %s", strings.TrimSpace(errb.String()))
	}
	lines := feed.snapshot()
	if len(lines) != 2+len(plan.targets) {
		return out, errorf(model.ErrInternal, "xdotool printed %d lines, want %d: %s", len(lines), 2+len(plan.targets), strings.TrimSpace(errb.String()))
	}
	for i, t := range plan.targets {
		p, ok := parseLocation(lines[2+i].text)
		if !ok || p != t {
			return out, errorf(model.ErrInternal, "the pointer is at %q after the move, not at the target %d,%d", lines[2+i].text, t.X, t.Y)
		}
		out.Final = &p
	}
	out.DurationMS = lines[len(lines)-1].at.Sub(startAt).Milliseconds()
	return out, nil
}
