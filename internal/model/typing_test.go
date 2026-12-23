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
		{"human defaults", &TypingOptions{Mode: "human"}, TypingOptions{Mode: TypingHuman, MinMS: 40, MaxMS: 160, PauseMS: ip(250)}},
		{"human no pauses", &TypingOptions{Mode: "human", PauseMS: ip(0)}, TypingOptions{Mode: TypingHuman, MinMS: 40, MaxMS: 160, PauseMS: ip(0)}},
		{"human min above default max", &TypingOptions{Mode: "human", MinMS: 500}, TypingOptions{Mode: TypingHuman, MinMS: 500, MaxMS: 500, PauseMS: ip(250)}},
		{"human equal bounds", &TypingOptions{Mode: "human", MinMS: 70, MaxMS: 70, PauseMS: ip(5000)}, TypingOptions{Mode: TypingHuman, MinMS: 70, MaxMS: 70, PauseMS: ip(5000)}},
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
		{"unknown mode", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "slow"}}, "must be immediate, fixed or human"},
		{"delay for immediate", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{DelayMS: 50}}, "delay_ms is for mode fixed"},
		{"min for fixed", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", MinMS: 50}}, "min_ms is for mode human"},
		{"pause for fixed", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", PauseMS: ip(1)}}, "pause_ms is for mode human"},
		{"delay too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", DelayMS: 2001}}, "1 to 2000"},
		{"negative delay", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fixed", DelayMS: -1}}, "1 to 2000"},
		{"max too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "human", MaxMS: 2001}}, "max_ms must be 1 to 2000"},
		{"min above max", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "human", MinMS: 100, MaxMS: 50}}, "must not be more than"},
		{"pause too high", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "human", PauseMS: ip(5001)}}, "0 to 5000"},
		{"negative pause", InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "human", PauseMS: ip(-1)}}, "0 to 5000"},
		{"typing for click", InputRequest{Action: InputClick, Typing: &TypingOptions{Mode: "fixed"}}, "only for the type and key actions"},
		{"pause for keys", InputRequest{Action: InputKey, Keys: "a b", Typing: &TypingOptions{Mode: "human", PauseMS: ip(10)}}, "only for the type action"},
		{"fixed over 5 minutes", InputRequest{Action: InputType, Text: strings.Repeat("a", 3002), Typing: &TypingOptions{Mode: "fixed", DelayMS: 100}},
			"takes about 5m0s, the limit is 5m0s: split the text or choose a faster mode"},
		{"human pauses count", InputRequest{Action: InputType, Text: strings.Repeat("a ", 1000), Typing: &TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100, PauseMS: ip(500)}},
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

// No other mode is always faster than immediate, so its refusal only says to split the text.
func TestTypingLimitAdvice(t *testing.T) {
	for _, tt := range []struct {
		keys int
		o    *TypingOptions
		end  string
	}{
		{25002, nil, "the limit is 5m0s: split the text"},
		{5002, &TypingOptions{Mode: "fixed"}, "the limit is 5m0s: split the text or choose a faster mode"},
		{3002, &TypingOptions{Mode: "human"}, "the limit is 5m0s: split the text or choose a faster mode"},
	} {
		o, err := InputRequest{Action: InputKey, Keys: strings.Repeat("a ", tt.keys), Typing: tt.o}.ResolveTyping()
		if err == nil || !strings.HasSuffix(err.Error(), tt.end) {
			t.Errorf("%s: %v, want the end %q", o.Mode, err, tt.end)
		}
	}
}

func TestTypingEstimate(t *testing.T) {
	ip := func(v int) *int { return &v }
	if d := (TypingOptions{Mode: TypingFixed, DelayMS: 100}).TypingEstimate(3001, 0); d != 300*time.Second {
		t.Fatalf("fixed: %s", d)
	}
	if d := (TypingOptions{Mode: TypingHuman, MinMS: 40, MaxMS: 160, PauseMS: ip(250)}).TypingEstimate(11, 4); d != 1500*time.Millisecond {
		t.Fatalf("human: %s", d)
	}
	if d := (TypingOptions{Mode: TypingImmediate}).TypingEstimate(10000, 0); d > MaxTypingDuration {
		t.Fatalf("the longest immediate text must fit: %s", d)
	}
	if _, err := (InputRequest{Action: InputType, Text: strings.Repeat("a", 3001), Typing: &TypingOptions{Mode: "fixed", DelayMS: 100}}).ResolveTyping(); err != nil {
		t.Fatalf("exactly 5 minutes is allowed: %v", err)
	}
}

// The old mode name stays valid as input for typing only.
func TestResolveTypingOldName(t *testing.T) {
	for _, mode := range []string{"fuzzy", " Fuzzy "} {
		o, err := InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: mode, MinMS: 50}}.ResolveTyping()
		if err != nil || o.Mode != "human" || o.MinMS != 50 || o.MaxMS != 160 || *o.PauseMS != 250 {
			t.Fatalf("%q: %+v %v", mode, o, err)
		}
	}
	_, err := InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "realistic"}}.ResolveTyping()
	if err == nil || err.Error() != `typing.mode must be immediate, fixed or human (got "realistic")` {
		t.Fatalf("realistic was never a typing mode: %v", err)
	}
	_, err = InputRequest{Action: InputType, Text: "a", Typing: &TypingOptions{Mode: "fuzzy", DelayMS: 5}}.ResolveTyping()
	if err == nil || err.Error() != "typing.delay_ms is for mode fixed, not human" {
		t.Fatalf("errors must show the new name: %v", err)
	}
}

func TestTypingRare(t *testing.T) {
	const common = "\"'(),-./:;[]{}"
	const rare = "!#$%&*+<=>?@\\^_`|~"
	for r := rune(0); r < 0x250; r++ {
		if got, want := TypingRare(r), strings.ContainsRune(rare, r); got != want {
			t.Errorf("TypingRare(%q) = %v", r, got)
		}
	}
	for r := rune('!'); r <= '~'; r++ {
		symbol := !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
		if n := strings.Count(common+rare, string(r)); symbol != (n == 1) || !symbol && n != 0 {
			t.Errorf("%q is %d times in the two sets", r, n)
		}
	}
	for _, r := range "€£“”…—中😀" {
		if TypingRare(r) {
			t.Errorf("%q is not ASCII", r)
		}
	}
}

func TestTypingRareWaitBounds(t *testing.T) {
	for _, tt := range []struct{ min, max, lo, hi int }{{40, 160, 20, 80}, {1, 1, 1, 1}, {1, 2, 1, 1}, {3, 5, 2, 3}, {2000, 2000, 1000, 1000}} {
		if lo, hi := (TypingOptions{MinMS: tt.min, MaxMS: tt.max}).RareWait(); lo != tt.lo || hi != tt.hi {
			t.Errorf("%d..%d: got %d..%d, want %d..%d", tt.min, tt.max, lo, hi, tt.lo, tt.hi)
		}
	}
}

// The early check has the count of v0.3.1: 100 ms a key, without the 50 ms before a rare symbol. Only the node knows its
// version and its key time, so it counts the rest (TestInputTypingLimit in internal/runner).
func TestResolveTypingLeavesRareToTheNode(t *testing.T) {
	req := func(text string) InputRequest {
		return InputRequest{Action: InputType, Text: text, Typing: &TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100, PauseMS: new(0)}}
	}
	for _, text := range []string{strings.Repeat("a", 3001), strings.Repeat("a", 3000) + "-", strings.Repeat("a", 3000) + "&", strings.Repeat("&", 3001)} {
		if _, err := req(text).ResolveTyping(); err != nil {
			t.Errorf("%d keys ending in %q: %v", len(text), text[len(text)-1:], err)
		}
	}
	for _, text := range []string{strings.Repeat("a", 3001) + "&", strings.Repeat("&", 3002)} {
		if _, err := req(text).ResolveTyping(); err == nil || !strings.Contains(err.Error(), "split the text") {
			t.Errorf("%d keys ending in %q must be over the limit: %v", len(text), text[len(text)-1:], err)
		}
	}
	keys := InputRequest{Action: InputKey, Keys: strings.TrimSpace(strings.Repeat("& ", 3001)), Typing: &TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100}}
	if _, err := keys.ResolveTyping(); err != nil {
		t.Errorf("a key sequence has no extra wait: %v", err)
	}
}
