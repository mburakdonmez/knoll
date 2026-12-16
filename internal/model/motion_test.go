package model

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveMotionDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   *MotionOptions
		want MotionOptions
	}{
		{"nil is instant", nil, MotionOptions{Mode: MotionInstant}},
		{"empty mode is instant", &MotionOptions{}, MotionOptions{Mode: MotionInstant}},
		{"linear", &MotionOptions{Mode: " Linear "}, MotionOptions{Mode: MotionLinear, DurationMS: 300, StepsPerSec: 120}},
		{"linear-ease values", &MotionOptions{Mode: "linear-ease", DurationMS: 20, StepsPerSec: 1000},
			MotionOptions{Mode: MotionLinearEase, DurationMS: 20, StepsPerSec: 1000}},
		{"realistic defaults", &MotionOptions{Mode: "realistic"}, MotionOptions{Mode: MotionRealistic, DurationMS: 600, StepsPerSec: 120,
			Curvature: new(0.3), JitterPX: new(1.5), SpeedVariance: new(0.3), Precision: new(0.8)}},
		{"realistic zeros stay", &MotionOptions{Mode: "realistic", DurationMS: 10000, Curvature: new(0.0), JitterPX: new(10.0),
			SpeedVariance: new(0.0), Precision: new(1.0)}, MotionOptions{Mode: MotionRealistic, DurationMS: 10000, StepsPerSec: 120,
			Curvature: new(0.0), JitterPX: new(10.0), SpeedVariance: new(0.0), Precision: new(1.0)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := InputRequest{Action: InputClick, Motion: tt.in}.ResolveMotion()
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v %v, want %+v", got, err, tt.want)
			}
		})
	}
	in := &MotionOptions{Mode: "realistic", Precision: new(0.5)}
	got, _ := in.Resolve()
	if *got.Precision = 0.1; *in.Precision != 0.5 {
		t.Fatal("Resolve must copy the values of the pointers")
	}
}

func TestResolveMotionRejects(t *testing.T) {
	tests := []struct {
		name string
		req  InputRequest
		msg  string
	}{
		{"unknown mode", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "fast"}}, "must be instant, linear, linear-ease or realistic"},
		{"duration for instant", InputRequest{Action: InputMove, Motion: &MotionOptions{DurationMS: 50}}, "duration_ms is for mode linear, linear-ease or realistic, not instant"},
		{"rate for instant", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "instant", StepsPerSec: 50}}, "steps_per_sec is for mode"},
		{"curvature for linear", InputRequest{Action: InputClick, Motion: &MotionOptions{Mode: "linear", Curvature: new(0.1)}}, "curvature is for mode realistic, not linear"},
		{"jitter for ease", InputRequest{Action: InputClick, Motion: &MotionOptions{Mode: "linear-ease", JitterPX: new(0.0)}}, "jitter_px is for mode realistic"},
		{"variance for instant", InputRequest{Action: InputDrag, Motion: &MotionOptions{SpeedVariance: new(0.0)}}, "speed_variance is for mode realistic"},
		{"precision for linear", InputRequest{Action: InputDoubleClick, Motion: &MotionOptions{Mode: "linear", Precision: new(1.0)}}, "precision is for mode realistic"},
		{"duration too short", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "linear", DurationMS: 19}}, "duration_ms must be 20 to 10000"},
		{"duration too long", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", DurationMS: 10001}}, "duration_ms must be 20 to 10000"},
		{"negative duration", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", DurationMS: -5}}, "duration_ms must be 20 to 10000"},
		{"rate too high", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "linear", StepsPerSec: 1001}}, "steps_per_sec must be 10 to 1000"},
		{"rate too low", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "linear", StepsPerSec: 9}}, "steps_per_sec must be 10 to 1000"},
		{"curvature over 1", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", Curvature: new(1.5)}}, "curvature must be 0 to 1"},
		{"negative jitter", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", JitterPX: new(-1.0)}}, "jitter_px must be 0 to 10"},
		{"NaN precision", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", Precision: new(math.NaN())}}, "precision must be 0 to 1"},
		{"variance over 1", InputRequest{Action: InputMove, Motion: &MotionOptions{Mode: "realistic", SpeedVariance: new(2.0)}}, "speed_variance must be 0 to 1"},
		{"motion for type", InputRequest{Action: InputType, Text: "a", Motion: &MotionOptions{Mode: "linear"}}, "motion is only for the move, click, double_click and drag actions"},
		{"motion for scroll", InputRequest{Action: InputScroll, DY: 1, Motion: &MotionOptions{}}, "motion is only for"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.req.ResolveMotion()
			if err == nil || !strings.Contains(err.Error(), tt.msg) {
				t.Fatalf("got %v, want %q", err, tt.msg)
			}
		})
	}
}

func TestMotionLongest(t *testing.T) {
	o, _ := (&MotionOptions{Mode: "realistic", DurationMS: 1000}).Resolve()
	if got := o.MotionLongest(); got != 1400*time.Millisecond+MotionMaxDwell {
		t.Fatal(got)
	}
	o, _ = (&MotionOptions{Mode: "linear"}).Resolve()
	if got := o.MotionLongest(); got != 300*time.Millisecond {
		t.Fatal(got)
	}
}
