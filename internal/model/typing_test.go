package model

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveTypingDefaults(t *testing.T) {
	ip := func(v int) *int { return &v }
	tests := []struct {
		name string
		in   *TypingOptions
		want TypingOptions
	}{
		{"nil is immediate", nil, TypingOptions{Mode: TypingImmediate}},
		{"empty mode is immediate", &TypingOptions{}, TypingOptions{Mode: TypingImmediate}},
		{"fixed default", &TypingOptions{Mode: "fixed"}, TypingOptions{Mode: TypingFixed, DelayMS: 60}},
		{"fixed value, mode case", &TypingOptions{Mode: " Fixed ", DelayMS: 2000}, TypingOptions{Mode: TypingFixed, DelayMS: 2000}},
		{"fuzzy defaults", &TypingOptions{Mode: "fuzzy"}, TypingOptions{Mode: TypingFuzzy, MinMS: 40, MaxMS: 160, PauseMS: ip(250)}},
		{"fuzzy no pauses", &TypingOptions{Mode: "fuzzy", PauseMS: ip(0)}, TypingOptions{Mode: TypingFuzzy, MinMS: 40, MaxMS: 160, PauseMS: ip(0)}},
		{"fuzzy min above default max", &TypingOptions{Mode: "fuzzy", MinMS: 500}, TypingOptions{Mode: TypingFuzzy, MinMS: 500, MaxMS: 500, PauseMS: ip(250)}},
		{"fuzzy equal bounds", &TypingOptions{Mode: "fuzzy", MinMS: 70, MaxMS: 70, PauseMS: ip(5000)}, TypingOptions{Mode: TypingFuzzy, MinMS: 70, MaxMS: 70, PauseMS: ip(5000)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := InputRequest{Action: InputType, Text: "hi", Typing: tt.in}.ResolveTyping()
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v %v, want %+v", got, err, tt.want)
			}
		})
	}
}

func TestResolveTypingRejects(t *testing.T) {
	ip := func(v int) *int { return &v }
	tests := []struct {
		name string
		req  InputRequest
		msg  string
	}{
		{"unknown mode", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "slow"}}, "must be immediate, fixed or fuzzy"},
		{"delay for immediate", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{DelayMS: 50}}, "delay_ms is for mode fixed"},
		{"min for fixed", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", MinMS: 50}}, "min_ms is for mode fuzzy"},
		{"pause for fixed", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", PauseMS: ip(1)}}, "pause_ms is for mode fuzzy"},
		{"delay too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", DelayMS: 2001}}, "1 to 2000"},
		{"negative delay", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", DelayMS: -1}}, "1 to 2000"},
		{"max too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fuzzy", MaxMS: 2001}}, "max_ms must be 1 to 2000"},
		{"min above max", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fuzzy", MinMS: 100, MaxMS: 50}}, "must not be more than"},
		{"pause too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fuzzy", PauseMS: ip(5001)}}, "0 to 5000"},
		{"negative pause", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fuzzy", PauseMS: ip(-1)}}, "0 to 5000"},
		{"typing for click", InputRequest{Action: InputClick, Typing: &TypingOptions{Mode: "fixed"}}, "only for the type and key actions"},
		{"pause for keys", InputRequest{Action: InputKey, Keys: "a b", Typing: &TypingOptions{Mode: "fuzzy", PauseMS: ip(10)}}, "only for the type action"},
		{"fixed over 5 minutes", InputRequest{Action: InputType, Text: strings.Repeat("a", 3002), Typing: &TypingOptions{Mode: "fixed", DelayMS: 100}},
			"takes about 5m0s, the limit is 5m0s: split the text or choose a faster mode"},
		{"fuzzy pauses count", InputRequest{Action: InputType, Text: strings.Repeat("a ", 1000), Typing: &TypingOptions{Mode: "fuzzy", MinMS: 100, MaxMS: 100, PauseMS: ip(500)}},
			"split the text"},
		{"keys over 5 minutes", InputRequest{Action: InputKey, Keys: strings.Repeat("a ", 200), Typing: &TypingOptions{Mode: "fixed", DelayMS: 2000}}, "split the text"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.req.ResolveTyping()
			if err == nil || !strings.Contains(err.Error(), tt.msg) {
				t.Fatalf("got %v, want %q", err, tt.msg)
			}
		})
	}
}

func TestTypingEstimate(t *testing.T) {
	ip := func(v int) *int { return &v }
	if d := (TypingOptions{Mode: TypingFixed, DelayMS: 100}).TypingEstimate(3001, 0); d != 300*time.Second {
		t.Fatalf("fixed: %s", d)
	}
	if d := (TypingOptions{Mode: TypingFuzzy, MinMS: 40, MaxMS: 160, PauseMS: ip(250)}).TypingEstimate(11, 4); d != 1500*time.Millisecond {
		t.Fatalf("fuzzy: %s", d)
	}
	if d := (TypingOptions{Mode: TypingImmediate}).TypingEstimate(10000, 0); d > MaxTypingDuration {
		t.Fatalf("the longest immediate text must fit: %s", d)
	}
	if _, err := (InputRequest{Action: InputType, Text: strings.Repeat("a", 3001), Typing: &TypingOptions{Mode: "fixed", DelayMS: 100}}).ResolveTyping(); err != nil {
		t.Fatalf("exactly 5 minutes is allowed: %v", err)
	}
}
