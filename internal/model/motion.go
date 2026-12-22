package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Motion modes (MotionOptions.Mode): how the pointer goes from where it is to the target.
const (
	// MotionInstant jumps to the target in one step. The default.
	MotionInstant = "instant"
	// MotionLinear moves on a straight line at a constant speed.
	MotionLinear = "linear"
	// MotionLinearEase moves on a straight line. It speeds up, then slows down (cubic ease-in-out).
	MotionLinearEase = "linear-ease"
	// MotionHuman moves like a hand: a curved path, a bell-shaped speed,
	// a small tremor, sometimes a small overshoot and a correction. Each move
	// draws new random values for its time, curve, tremor and overshoot.
	MotionHuman = "human"
	// LegacyMotionHuman is the name of MotionHuman before FeatureHumanInput. It is valid only as input.
	LegacyMotionHuman = "realistic"
)

// Motion defaults and limits.
const (
	DefaultLinearDurationMS     = 300
	DefaultLinearEaseDurationMS = 400
	DefaultHumanDurationMS      = 600
	MinMotionDurationMS         = 20
	MaxMotionDurationMS         = 10000
	DefaultMotionStepsPerSec    = 120
	MinMotionStepsPerSec        = 10
	MaxMotionStepsPerSec        = 1000
	DefaultMotionCurvature      = 0.3
	DefaultMotionJitterPX       = 1.5
	MaxMotionJitterPX           = 10
	DefaultMotionSpeedVariance  = 0.3
	DefaultMotionPrecision      = 0.8
	// MotionMinFactor and MotionMaxFactor bound the time of a human move: duration_ms times this factor.
	MotionMinFactor = 0.6
	MotionMaxFactor = 1.4
	// MotionMaxDwell is the longest wait of a human move between the arrival and the press.
	MotionMaxDwell = 120 * time.Millisecond
)

// MotionOptions set how the pointer moves to the target of a move, click,
// double_click or drag. Zero fields get the mode defaults. The float fields
// are pointers: 0 is a valid value that is not the default.
type MotionOptions struct {
	Mode string `json:"mode,omitempty"` // instant (default), linear, linear-ease or human
	// DurationMS is the time of the move. Mode human: the mean time of a move
	// of about 400 px. Each move takes 0.6 to 1.4 times this.
	DurationMS  int `json:"duration_ms,omitempty"`
	StepsPerSec int `json:"steps_per_sec,omitempty"` // pointer positions a second, default 120
	// Mode human only. Each move varies each value at random around the given one.
	Curvature     *float64 `json:"curvature,omitempty"`      // bend of the path, 0 to 1, default 0.3
	JitterPX      *float64 `json:"jitter_px,omitempty"`      // hand tremor in pixels, 0 to 10, default 1.5
	SpeedVariance *float64 `json:"speed_variance,omitempty"` // 0 to 1, default 0.3: how much the time changes between moves
	Precision     *float64 `json:"precision,omitempty"`      // 0 to 1, default 0.8: 1 never overshoots
}

// Resolve returns the options with the defaults of the mode filled in, or a
// bad request error. A nil m is instant.
func (m *MotionOptions) Resolve() (MotionOptions, error) {
	if m == nil {
		return MotionOptions{Mode: MotionInstant}, nil
	}
	o := *m
	o.Mode = strings.ToLower(strings.TrimSpace(o.Mode))
	switch o.Mode {
	case "":
		o.Mode = MotionInstant
	case LegacyMotionHuman:
		o.Mode = MotionHuman
	}
	var def int
	switch o.Mode {
	case MotionInstant:
	case MotionLinear:
		def = DefaultLinearDurationMS
	case MotionLinearEase:
		def = DefaultLinearEaseDurationMS
	case MotionHuman:
		def = DefaultHumanDurationMS
	default:
		return o, fmt.Errorf("motion.mode must be instant, linear, linear-ease or human (got %q)", m.Mode)
	}
	moving := o.Mode != MotionInstant
	only := func(ok, set bool, field, modes string) error {
		if set && !ok {
			return fmt.Errorf("motion.%s is for mode %s, not %s", field, modes, o.Mode)
		}
		return nil
	}
	human := o.Mode == MotionHuman
	if err := errors.Join(
		only(moving, o.DurationMS != 0, "duration_ms", "linear, linear-ease or human"),
		only(moving, o.StepsPerSec != 0, "steps_per_sec", "linear, linear-ease or human"),
		only(human, o.Curvature != nil, "curvature", MotionHuman),
		only(human, o.JitterPX != nil, "jitter_px", MotionHuman),
		only(human, o.SpeedVariance != nil, "speed_variance", MotionHuman),
		only(human, o.Precision != nil, "precision", MotionHuman)); err != nil {
		return o, err
	}
	if !moving {
		return o, nil
	}
	if o.DurationMS == 0 {
		o.DurationMS = def
	}
	if o.StepsPerSec == 0 {
		o.StepsPerSec = DefaultMotionStepsPerSec
	}
	inRange := func(field string, v, lo, hi int) error {
		if v < lo || v > hi {
			return fmt.Errorf("motion.%s must be %d to %d (got %d)", field, lo, hi, v)
		}
		return nil
	}
	err := errors.Join(inRange("duration_ms", o.DurationMS, MinMotionDurationMS, MaxMotionDurationMS),
		inRange("steps_per_sec", o.StepsPerSec, MinMotionStepsPerSec, MaxMotionStepsPerSec))
	if !human {
		return o, err
	}
	// The resolved options get their own copies: the caller keeps its pointers.
	float := func(field string, p **float64, def, hi float64) error {
		if *p == nil {
			*p = new(def)
			return nil
		}
		v := **p
		if !(v >= 0 && v <= hi) { // also rejects NaN
			return fmt.Errorf("motion.%s must be 0 to %g (got %g)", field, hi, v)
		}
		*p = new(v)
		return nil
	}
	return o, errors.Join(err,
		float("curvature", &o.Curvature, DefaultMotionCurvature, 1),
		float("jitter_px", &o.JitterPX, DefaultMotionJitterPX, MaxMotionJitterPX),
		float("speed_variance", &o.SpeedVariance, DefaultMotionSpeedVariance, 1),
		float("precision", &o.Precision, DefaultMotionPrecision, 1))
}

// MotionLongest is the longest time of one move with resolved options:
// MotionMaxFactor times duration_ms for human, else duration_ms.
func (m MotionOptions) MotionLongest() time.Duration {
	d := time.Duration(m.DurationMS) * time.Millisecond
	if m.Mode == MotionHuman {
		d = time.Duration(float64(d)*MotionMaxFactor) + MotionMaxDwell
	}
	return d
}

// ResolveMotion checks the motion options of r and fills in their defaults.
// Only move, click, double_click and drag take options. The error is for the
// caller (bad request).
func (r InputRequest) ResolveMotion() (MotionOptions, error) {
	o, err := r.Motion.Resolve()
	if err != nil {
		return o, err
	}
	switch r.Action {
	case InputMove, InputClick, InputDoubleClick, InputDrag:
		return o, nil
	}
	if r.Motion != nil {
		return o, fmt.Errorf("motion is only for the move, click, double_click and drag actions, not %q", r.Action)
	}
	return o, nil
}

// MotionNote describes the result of a motion for people, for example
// "in 0.6 s (motion human, 74 steps)". req is the motion of the request:
// the note says when the node lowered the rate.
func (r InputResult) MotionNote(req *MotionOptions) string {
	s := fmt.Sprintf("in %.1f s (motion %s, %d steps", float64(r.DurationMS)/1000, r.Mode, r.Steps)
	if o, err := req.Resolve(); err == nil && r.StepsPerSec > 0 && r.StepsPerSec < o.StepsPerSec {
		s += fmt.Sprintf("; rate lowered from %d to %d steps a second, the most this den follows", o.StepsPerSec, r.StepsPerSec)
	}
	return s + ")"
}
