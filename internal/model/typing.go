package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Typing modes (TypingOptions.Mode).
const (
	// TypingImmediate types as fast as the den takes keys: one xdotool
	// type with a 12 ms delay. Some apps drop keys without a delay, so 12 ms is
	// the floor. The default.
	TypingImmediate = "immediate"
	// TypingFixed waits DelayMS after each key.
	TypingFixed = "fixed"
	// TypingFuzzy waits a random MinMS..MaxMS after each key, plus a random
	// 0..PauseMS after a blank or a punctuation character of a text.
	TypingFuzzy = "fuzzy"
)

// Typing defaults and limits.
const (
	TypingImmediateDelayMS = 12
	DefaultTypingDelayMS   = 60
	DefaultTypingMinMS     = 40
	DefaultTypingMaxMS     = 160
	DefaultTypingPauseMS   = 250
	MaxTypingDelayMS       = 2000
	MaxTypingPauseMS       = 5000
	// MaxTypingDuration bounds the estimated time of one type or key action.
	MaxTypingDuration = 5 * time.Minute
)

// TypingOptions set the wait between the keys of a type or key action. Zero
// fields get the mode defaults. PauseMS is a pointer: 0 (no pauses) is not the default.
type TypingOptions struct {
	Mode    string `json:"mode,omitempty"`     // immediate (default), fixed or fuzzy
	DelayMS int    `json:"delay_ms,omitempty"` // fixed: wait after each key, default 60
	MinMS   int    `json:"min_ms,omitempty"`   // fuzzy: shortest wait, default 40
	MaxMS   int    `json:"max_ms,omitempty"`   // fuzzy: longest wait, default 160
	PauseMS *int   `json:"pause_ms,omitempty"` // fuzzy: longest extra pause after a blank or punctuation, default 250
}

// Resolve returns the options with the defaults of the mode filled in, or a
// bad request error. A nil t is immediate.
func (t *TypingOptions) Resolve() (TypingOptions, error) {
	if t == nil {
		return TypingOptions{Mode: TypingImmediate}, nil
	}
	o := *t
	o.Mode = strings.ToLower(strings.TrimSpace(o.Mode))
	if o.Mode == "" {
		o.Mode = TypingImmediate
	}
	only := func(mode string, set bool, field string) error {
		if set && o.Mode != mode {
			return fmt.Errorf("typing.%s is for mode %s, not %s", field, mode, o.Mode)
		}
		return nil
	}
	if err := errors.Join(only(TypingFixed, o.DelayMS != 0, "delay_ms"), only(TypingFuzzy, o.MinMS != 0, "min_ms"),
		only(TypingFuzzy, o.MaxMS != 0, "max_ms"), only(TypingFuzzy, o.PauseMS != nil, "pause_ms")); err != nil {
		return o, err
	}
	inRange := func(field string, v, lo, hi int) error {
		if v < lo || v > hi {
			return fmt.Errorf("typing.%s must be %d to %d (got %d)", field, lo, hi, v)
		}
		return nil
	}
	switch o.Mode {
	case TypingImmediate:
		return o, nil
	case TypingFixed:
		if o.DelayMS == 0 {
			o.DelayMS = DefaultTypingDelayMS
		}
		return o, inRange("delay_ms", o.DelayMS, 1, MaxTypingDelayMS)
	case TypingFuzzy:
		if o.MinMS == 0 {
			o.MinMS = DefaultTypingMinMS
		}
		if o.MaxMS == 0 {
			o.MaxMS = max(DefaultTypingMaxMS, o.MinMS)
		}
		pause := DefaultTypingPauseMS
		if o.PauseMS != nil {
			pause = *o.PauseMS
		}
		o.PauseMS = &pause
		if err := errors.Join(inRange("min_ms", o.MinMS, 1, MaxTypingDelayMS), inRange("max_ms", o.MaxMS, 1, MaxTypingDelayMS),
			inRange("pause_ms", pause, 0, MaxTypingPauseMS)); err != nil {
			return o, err
		}
		if o.MinMS > o.MaxMS {
			return o, fmt.Errorf("typing.min_ms (%d) must not be more than typing.max_ms (%d)", o.MinMS, o.MaxMS)
		}
		return o, nil
	}
	return o, fmt.Errorf("typing.mode must be immediate, fixed or fuzzy (got %q)", t.Mode)
}

// TypingPauseAfter reports whether fuzzy typing can pause after r: a blank
// or a punctuation character.
func TypingPauseAfter(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) }

// TypingEstimate is the mean time to type keys (resolved options). pauses
// is the number of keys after which fuzzy typing can pause.
func (t TypingOptions) TypingEstimate(keys, pauses int) time.Duration {
	if keys <= 1 {
		return 0
	}
	gaps := float64(keys - 1)
	var ms float64
	switch t.Mode {
	case TypingFixed:
		ms = gaps * float64(t.DelayMS)
	case TypingFuzzy:
		ms = gaps * float64(t.MinMS+t.MaxMS) / 2
		if t.PauseMS != nil {
			ms += float64(pauses) * float64(*t.PauseMS) / 2
		}
	default:
		ms = gaps * TypingImmediateDelayMS
	}
	return time.Duration(ms * float64(time.Millisecond))
}

// ResolveTyping checks the typing options of r and fills in their defaults.
// Only type and key actions take options. The estimated time must not be
// more than MaxTypingDuration. The error is for the caller (bad request).
func (r InputRequest) ResolveTyping() (TypingOptions, error) {
	o, err := r.Typing.Resolve()
	if err != nil {
		return o, err
	}
	var keys, pauses int
	switch r.Action {
	case InputType:
		keys = utf8.RuneCountInString(r.Text)
		for _, c := range r.Text {
			if TypingPauseAfter(c) {
				pauses++
			}
		}
	case InputKey:
		if r.Typing != nil && r.Typing.PauseMS != nil {
			return o, errors.New("typing.pause_ms is only for the type action: a key sequence has no pauses")
		}
		keys = len(strings.Fields(r.Keys))
	default:
		if r.Typing != nil {
			return o, fmt.Errorf("typing is only for the type and key actions, not %q", r.Action)
		}
		return o, nil
	}
	if d := o.TypingEstimate(keys, pauses); d > MaxTypingDuration {
		return o, fmt.Errorf("typing %d keys in mode %s takes about %s, the limit is %s: split the text or choose a faster mode",
			keys, o.Mode, d.Round(time.Second), MaxTypingDuration)
	}
	return o, nil
}
