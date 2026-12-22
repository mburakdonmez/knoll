package runner

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// humanSleeps are the sleeps in ms before each key of text, without a key cost. sleeps[0] is before the first key.
func humanSleeps(t *testing.T, text string, minMS, maxMS, pauseMS int) []int {
	t.Helper()
	o := model.TypingOptions{Mode: model.TypingHuman, MinMS: minMS, MaxMS: maxMS, PauseMS: &pauseMS}
	script, keys, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: text}, o, 0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	sleeps, sum, wait := []int{}, 0, 0
	held := 0 // ms of the keys that hold: the script takes them off the next sleep
	for line := range strings.Lines(script) {
		line = strings.TrimSpace(line)
		if s, ok := strings.CutPrefix(line, "sleep "); ok {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatal(err)
			}
			wait += int(f*1000 + 0.5)
		} else if line != "getmouselocation" {
			sleeps, sum, wait = append(sleeps, wait), sum+wait+held, 0
			held = 0
			if strings.HasPrefix(line, "type ") {
				held = int(typeHold / time.Millisecond)
			}
		}
	}
	if len(sleeps) != keys || wait != 0 || total != time.Duration(sum)*time.Millisecond {
		t.Fatalf("%d sleeps for %d keys, %d ms after the last key, sum %d ms, total %s", len(sleeps), keys, wait, sum, total)
	}
	return sleeps
}

// Letters, digits, common symbols, blanks and characters outside ASCII keep the waits of v0.3.1: the values are from
// that version with the same random source.
func TestTypingCommonUnchanged(t *testing.T) {
	want := []int{0, 43, 117, 88, 101, 213, 243, 350, 115, 166, 239, 285, 207, 362, 100, 196, 239, 188, 326, 345, 128, 144, 288, 139}
	if got := humanSleeps(t, "aZ09\"-./:;'()[]{}, é€\n\tx", 40, 160, 250); !slices.Equal(got, want) {
		t.Fatalf("sleeps\n got %v\nwant %v", got, want)
	}
}

// With equal bounds the waits are exact: 100 ms after each key and 50 ms more before a rare symbol, also with no pauses.
func TestTypingRareWaitIsBeforeTheKey(t *testing.T) {
	for _, tt := range []struct {
		text string
		want []int
	}{
		{"a&b", []int{0, 150, 100}},
		{"&ab", []int{50, 100, 100}}, // no key before it: only the extra wait
		{"ab&", []int{0, 100, 150}},
		{"&", []int{50}},
		{"a", []int{0}},
		{"^+|", []int{50, 150, 150}},
		{"a\r\n~-€$", []int{0, 100, 150, 100, 100, 138}}, // € holds 12 ms
	} {
		if got := humanSleeps(t, tt.text, 100, 100, 0); !slices.Equal(got, tt.want) {
			t.Errorf("%q: got %v, want %v", tt.text, got, tt.want)
		}
	}
	if got := humanSleeps(t, "a!b", 1, 1, 0); !slices.Equal(got, []int{0, 2, 1}) {
		t.Errorf("the lowest bounds: %v", got)
	}
	if got := humanSleeps(t, "a!b", 2000, 2000, 0); !slices.Equal(got, []int{0, 3000, 2000}) {
		t.Errorf("the highest bounds: %v", got)
	}
}

func TestTypingRareWaitRange(t *testing.T) {
	const n = 2000
	mean := func(s []int) float64 {
		sum := 0
		for _, v := range s {
			sum += v
		}
		return float64(sum) / float64(len(s))
	}
	// "^" gets no pause after it, so each sleep is one normal wait and one extra wait.
	rare := humanSleeps(t, strings.Repeat("^", n), 40, 160, 250)
	if rare[0] < 20 || rare[0] > 80 {
		t.Errorf("before the first key: %d ms", rare[0])
	}
	if lo, hi := slices.Min(rare[1:]), slices.Max(rare[1:]); lo < 60 || hi > 240 || hi < 200 {
		t.Errorf("rare waits are %d to %d ms, want 60 to 240", lo, hi)
	}
	if m := mean(rare[1:]); m < 145 || m > 155 {
		t.Errorf("mean %.1f ms, want 100 + 50", m)
	}
	if m := mean(humanSleeps(t, strings.Repeat("a", n), 40, 160, 250)[1:]); m < 95 || m > 105 {
		t.Errorf("mean of letters %.1f ms, want 100", m)
	}
	// A rare symbol that is punctuation keeps the pause after it (mean 125 ms), as "-" has it.
	if m := mean(humanSleeps(t, strings.Repeat("?", n), 40, 160, 250)[1:]); m < 265 || m > 285 {
		t.Errorf("mean of ? %.1f ms, want 100 + 125 + 50", m)
	}
	if m := mean(humanSleeps(t, strings.Repeat("-", n), 40, 160, 250)[1:]); m < 215 || m > 235 {
		t.Errorf("mean of - %.1f ms, want 100 + 125", m)
	}
}

// The first sleep has no key before it, so no key cost comes off it. The later ones lose the cost and the hold.
func TestTypingRareWaitAndKeyCost(t *testing.T) {
	o := model.TypingOptions{Mode: model.TypingHuman, MinMS: 100, MaxMS: 100, PauseMS: new(0)}
	got, keys, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: "&ü&"}, o, 25*time.Millisecond, seeded())
	want := "sleep 0.050\nkey --clearmodifiers --delay 0 ampersand\ngetmouselocation\n" +
		"sleep 0.075\ntype --clearmodifiers --delay 24 -- ü\ngetmouselocation\n" +
		"sleep 0.113\nkey --clearmodifiers --delay 0 ampersand\ngetmouselocation\n"
	if err != nil || got != want || keys != 3 || total != 300*time.Millisecond {
		t.Fatalf("%d keys, %s, %v, script\n%s\nwant\n%s", keys, total, err, got, want)
	}
}

// A key that takes longer than the normal wait does not use up the extra wait.
func TestTypingRareWaitWithShortWaits(t *testing.T) {
	o := model.TypingOptions{Mode: model.TypingHuman, MinMS: 10, MaxMS: 10, PauseMS: new(0)}
	got, keys, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: "a&ü&b"}, o, 25*time.Millisecond, seeded())
	want := "key --clearmodifiers --delay 0 a\ngetmouselocation\n" +
		"sleep 0.005\nkey --clearmodifiers --delay 0 ampersand\ngetmouselocation\n" +
		"type --clearmodifiers --delay 24 -- ü\ngetmouselocation\n" +
		"sleep 0.005\nkey --clearmodifiers --delay 0 ampersand\ngetmouselocation\n" +
		"key --clearmodifiers --delay 0 b\ngetmouselocation\n"
	// The real time: a 25, & 5+25, ü 25+12, & 5+25 ms. b is the last key.
	if err != nil || got != want || keys != 5 || total != 122*time.Millisecond {
		t.Fatalf("%d keys, %s, %v, script\n%s\nwant\n%s", keys, total, err, got, want)
	}
}

// Only the type action in mode human has the extra wait.
func TestTypingRareWaitOnlyHumanType(t *testing.T) {
	human := model.TypingOptions{Mode: model.TypingHuman, MinMS: 100, MaxMS: 100, PauseMS: new(0)}
	_, _, total, err := scriptOf(model.InputRequest{Action: model.InputKey, Keys: "& ampersand ctrl+& a"}, human, 0, seeded())
	if err != nil || total != 300*time.Millisecond {
		t.Fatalf("key sequence: %s %v", total, err)
	}
	fixed := model.TypingOptions{Mode: model.TypingFixed, DelayMS: 100}
	script, _, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: "&&&"}, fixed, 0, seeded())
	if err != nil || total != 200*time.Millisecond || strings.HasPrefix(script, "sleep") {
		t.Fatalf("fixed: %s %v %q", total, err, script)
	}
}
