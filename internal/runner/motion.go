package runner

import (
	crand "crypto/rand"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// motionRand gives the random values of realistic moves. Tests replace it with a seeded source.
var motionRand = func() *rand.Rand {
	var seed [32]byte
	_, _ = crand.Read(seed[:])
	return rand.New(rand.NewChaCha8(seed))
}

// Measured mean cost of one "mousemove" and "sleep" step of an "xdotool -"
// script (a WSL test machine, 2026-11-02). It is subtracted from the sleep of each step.
const (
	stepCostRunsc = 1800 * time.Microsecond
	stepCostRunc  = 400 * time.Microsecond
)

// maxStepsPerSec is the highest rate at which a den follows the steps: the
// sleep of a step must be at least as long as the step cost.
func maxStepsPerSec(stepCost time.Duration) int { return int(time.Second / (2 * stepCost)) }

// Fitts-law model of a realistic move: the time grows with log2(1 + D/W).
// Knoll does not know the size of the target, so W is 20 px. A move of
// motionRefDistance takes the mean duration_ms.
const (
	motionTargetWidth = 20.0
	motionRefDistance = 400.0
)

// Overshoot of a realistic move: at most (1 - precision) times this part of
// the distance, and never more than motionMaxOvershoot pixels.
const (
	motionOvershootPart = 0.06
	motionMaxOvershoot  = 20.0
)

// motionStep is one pointer position of a move and the time to reach it,
// from the start of the move.
type motionStep struct {
	X, Y int
	At   time.Duration
}

// motionLeg is one move from the current position to a target.
type motionLeg struct {
	steps []motionStep
	total time.Duration // time of the move: the At of the last step
	// Realistic: the bend of the path (pixels, signed), the overshoot past the target (pixels, 0 for none).
	bend, overshoot float64
}

type vec struct{ x, y float64 }

func (a vec) add(b vec) vec                        { return vec{a.x + b.x, a.y + b.y} }
func (a vec) sub(b vec) vec                        { return vec{a.x - b.x, a.y - b.y} }
func (a vec) mul(k float64) vec                    { return vec{a.x * k, a.y * k} }
func (a vec) len() float64                         { return math.Hypot(a.x, a.y) }
func vecOf(p model.Position) vec                   { return vec{float64(p.X), float64(p.Y)} }
func uniform(r *rand.Rand, lo, hi float64) float64 { return lo + (hi-lo)*r.Float64() }

// bezier is the point at u of the cubic Bézier curve p0 p1 p2 p3.
func bezier(p0, p1, p2, p3 vec, u float64) vec {
	v := 1 - u
	return p0.mul(v * v * v).add(p1.mul(3 * v * v * u)).add(p2.mul(3 * v * u * u)).add(p3.mul(u * u * u))
}

// minJerk is the minimum-jerk position profile: 0 at 0, 1 at 1, zero speed and acceleration at both ends.
func minJerk(t float64) float64 { return t * t * t * (10 - 15*t + 6*t*t) }

// easeInOut is the cubic ease-in-out profile.
func easeInOut(t float64) float64 {
	if t < 0.5 {
		return 4 * t * t * t
	}
	v := -2*t + 2
	return 1 - v*v*v/2
}

// motionPath is the leg from 'from' to 'to' with resolved options. bounds
// is the display size: no step leaves it. rate is in steps a second. The
// last step is always 'to'.
func motionPath(o model.MotionOptions, from, to, bounds model.Position, rate int, rng *rand.Rand) motionLeg {
	clamp := func(p vec) (int, int) {
		x := min(max(int(math.Round(p.x)), 0), bounds.X-1)
		y := min(max(int(math.Round(p.y)), 0), bounds.Y-1)
		return x, y
	}
	var leg motionLeg
	// sample adds the steps of a part of the leg that starts at 'start' and lasts d.
	sample := func(start, d time.Duration, at func(t float64) vec) {
		n := max(1, int(math.Round(d.Seconds()*float64(rate))))
		for i := 1; i <= n; i++ {
			t := float64(i) / float64(n)
			x, y := clamp(at(t))
			leg.steps = append(leg.steps, motionStep{X: x, Y: y, At: start + time.Duration(t*float64(d))})
		}
	}
	p0, p3 := vecOf(from), vecOf(to)
	dist := p3.sub(p0).len()
	if dist == 0 {
		leg.steps = []motionStep{{X: to.X, Y: to.Y}}
		return leg
	}
	d := time.Duration(o.DurationMS) * time.Millisecond
	switch o.Mode {
	case model.MotionLinear, model.MotionLinearEase:
		profile := func(t float64) float64 { return t }
		if o.Mode == model.MotionLinearEase {
			profile = easeInOut
		}
		sample(0, d, func(t float64) vec { return p0.add(p3.sub(p0).mul(profile(t))) })
	default:
		leg.bend, leg.overshoot = realisticPath(o, p0, p3, dist, d, rng, sample)
	}
	// Drop the steps that do not move the pointer, but keep the last one.
	kept := leg.steps[:0]
	for i, s := range leg.steps {
		if i == len(leg.steps)-1 || len(kept) == 0 || s.X != kept[len(kept)-1].X || s.Y != kept[len(kept)-1].Y {
			kept = append(kept, s)
		}
	}
	leg.steps = kept
	// The pointer must end exactly on the target: force and check it.
	last := &leg.steps[len(leg.steps)-1]
	last.X, last.Y = to.X, to.Y
	leg.total = last.At
	return leg
}

// realisticPath samples a realistic leg of distance dist and mean time d. It returns the bend and the overshoot in pixels.
// The model is in docs/agents-mcp.md (Mouse motion).
func realisticPath(o model.MotionOptions, p0, p3 vec, dist float64, d time.Duration, rng *rand.Rand,
	sample func(start, d time.Duration, at func(t float64) vec)) (bend, overshoot float64) {
	refID := math.Log2(1 + motionRefDistance/motionTargetWidth)
	fitts := 0.5 + 0.5*math.Log2(1+dist/motionTargetWidth)/refID
	normal := max(-2, min(2, rng.NormFloat64()))
	factor := fitts * (1 + *o.SpeedVariance*0.25*normal)
	factor = max(model.MotionMinFactor, min(model.MotionMaxFactor, factor))
	total := time.Duration(factor * float64(d))

	dir := p3.sub(p0).mul(1 / dist)
	nrm := vec{-dir.y, dir.x}
	side := 1.0
	if rng.IntN(2) == 0 {
		side = -1
	}
	bend = side * *o.Curvature * uniform(rng, 0.5, 1.5) * 0.25 * dist
	asym := uniform(rng, -0.4, 0.4)
	// A cubic Bézier with both control points off the line by h bends by 0.75 h at its middle.
	h := bend / 0.75
	c1 := p0.add(p3.sub(p0).mul(uniform(rng, 0.2, 0.4))).add(nrm.mul(h * (1 + asym)))
	c2 := p0.add(p3.sub(p0).mul(uniform(rng, 0.6, 0.8))).add(nrm.mul(h * (1 - asym)))

	end := p3
	precision := *o.Precision
	if precision < 1 && rng.Float64() < min(1, 2.5*(1-precision)) {
		size := (1 - precision) * uniform(rng, 0.4, 1) * min(motionMaxOvershoot, motionOvershootPart*dist)
		tangent := p3.sub(c2)
		if l := tangent.len(); l > 0 && size >= 0.5 {
			end = p3.add(tangent.mul(size / l))
			overshoot = size
		}
	}
	mainT := total
	if overshoot > 0 {
		mainT = time.Duration(float64(total) * (1 - uniform(rng, 0.12, 0.2)))
	}

	skew := uniform(rng, 0.72, 0.92)
	jitter := *o.JitterPX * uniform(rng, 0.5, 1.5)
	var freq, phase, weight [3]float64
	sum := 0.0
	for k := range 3 {
		freq[k], phase[k], weight[k] = uniform(rng, 1.5, 5), uniform(rng, 0, 2*math.Pi), uniform(rng, 0.2, 1)
		sum += weight[k]
	}
	secs := mainT.Seconds()
	sample(0, mainT, func(t float64) vec {
		u := minJerk(math.Pow(t, skew))
		p := bezier(p0, c1, c2, end, u)
		tremor := 0.0
		for k := range 3 {
			tremor += weight[k] / sum * math.Sin(2*math.Pi*freq[k]*t*secs+phase[k])
		}
		return p.add(nrm.mul(jitter * tremor * math.Sin(math.Pi*u)))
	})
	if overshoot > 0 {
		back := p3.sub(end)
		bn := vec{-back.y, back.x}.mul(uniform(rng, -0.3, 0.3))
		k1, k2 := end.add(back.mul(0.33)).add(bn), end.add(back.mul(0.67)).add(bn)
		sample(mainT, total-mainT, func(t float64) vec { return bezier(end, k1, k2, p3, minJerk(t)) })
	}
	return bend, overshoot
}

// motionDwell is the wait of a realistic move between the arrival and the press: 30 to 120 ms.
func motionDwell(o model.MotionOptions, rng *rand.Rand) time.Duration {
	if o.Mode != model.MotionRealistic {
		return 0
	}
	return time.Duration(30+rng.IntN(91)) * time.Millisecond
}

// motionPlan is the "xdotool -" script of a move, click, double_click or
// drag with a motion, after the start lines (getdisplaygeometry,
// getmouselocation). After each leg, getmouselocation prints the position.
type motionPlan struct {
	script  string
	legs    []motionLeg
	targets []model.Position
}

// planMotion builds the script from the start position and the display size.
func planMotion(req model.InputRequest, o model.MotionOptions, start, bounds model.Position, rate int,
	stepCost time.Duration, rng *rand.Rand) (motionPlan, error) {
	var p motionPlan
	button := buttons[strings.ToLower(req.Button)]
	targets := []model.Position{{X: req.X, Y: req.Y}}
	if req.Action == model.InputDrag {
		targets = append(targets, model.Position{X: req.ToX, Y: req.ToY})
	}
	for _, t := range targets {
		if t.X >= bounds.X || t.Y >= bounds.Y {
			return p, badRequest("coordinates %d,%d are outside the %dx%d display", t.X, t.Y, bounds.X, bounds.Y)
		}
	}
	var b strings.Builder
	sleep := func(d time.Duration) {
		if d > 0 {
			fmt.Fprintf(&b, "sleep %d.%06d\n", d/time.Second, (d%time.Second)/time.Microsecond)
		}
	}
	from := start
	for i, t := range targets {
		leg := motionPath(o, from, t, bounds, rate, rng)
		if last := leg.steps[len(leg.steps)-1]; last.X != t.X || last.Y != t.Y {
			return p, errorf(model.ErrInternal, "motion path ends at %d,%d, not at the target %d,%d", last.X, last.Y, t.X, t.Y)
		}
		prev := time.Duration(0)
		for _, s := range leg.steps {
			sleep(s.At - prev - stepCost)
			prev = s.At
			b.WriteString("mousemove " + strconv.Itoa(s.X) + " " + strconv.Itoa(s.Y) + "\n")
		}
		b.WriteString("getmouselocation\n")
		p.legs = append(p.legs, leg)
		from = t
		if i == 0 && req.Action == model.InputDrag {
			sleep(motionDwell(o, rng))
			b.WriteString("mousedown " + button + "\nsleep 0.1\n")
		}
	}
	switch req.Action {
	case model.InputClick:
		sleep(motionDwell(o, rng))
		b.WriteString("click " + button + "\n")
	case model.InputDoubleClick:
		sleep(motionDwell(o, rng))
		b.WriteString("click --repeat 2 --delay 80 " + button + "\n")
	case model.InputDrag:
		b.WriteString("sleep 0.1\nmouseup " + button + "\n")
	}
	p.script, p.targets = b.String(), targets
	return p, nil
}

// steps is the number of pointer positions of all legs.
func (p motionPlan) steps() int {
	n := 0
	for _, l := range p.legs {
		n += len(l.steps)
	}
	return n
}

// stepsBy is about the number of steps sent after elapsed time of the script.
func (p motionPlan) stepsBy(elapsed time.Duration) int {
	n := 0
	for _, l := range p.legs {
		for _, s := range l.steps {
			if s.At > elapsed {
				return n
			}
			n++
		}
		elapsed -= l.total
	}
	return n
}

// parseLocation reads a getmouselocation line: "x:12 y:34 screen:0 window:5".
func parseLocation(line string) (model.Position, bool) {
	var p model.Position
	var okX, okY bool
	for _, f := range strings.Fields(line) {
		k, v, _ := strings.Cut(f, ":")
		n, err := strconv.Atoi(v)
		switch {
		case err != nil:
		case k == "x":
			p.X, okX = n, true
		case k == "y":
			p.Y, okY = n, true
		}
	}
	return p, okX && okY
}

// parseGeometry reads a getdisplaygeometry line: "1280 800".
func parseGeometry(line string) (model.Position, bool) {
	f := strings.Fields(line)
	if len(f) != 2 {
		return model.Position{}, false
	}
	w, err1 := strconv.Atoi(f[0])
	h, err2 := strconv.Atoi(f[1])
	return model.Position{X: w, Y: h}, err1 == nil && err2 == nil && w > 0 && h > 0
}
