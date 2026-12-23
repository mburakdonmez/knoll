package runner

import (
	"bytes"
	crand "crypto/rand"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// typingRand gives the random waits of human typing. Tests replace it with a seeded source.
var typingRand = func() *rand.Rand {
	var seed [32]byte
	_, _ = crand.Read(seed[:])
	return rand.New(rand.NewChaCha8(seed))
}

// Measured mean cost of one key and its getmouselocation (a WSL test machine, 2026-10-31), subtracted from the next sleep.
// A key never takes less than this, so the limit and the timeout of an action count it too.
const (
	keyCostRunsc = 25 * time.Millisecond
	keyCostRunc  = 7 * time.Millisecond
)

// typeHold is the time of "type --delay 24" for one character: press, 12 ms, release.
const typeHold = 12 * time.Millisecond

// maxInputTimeout bounds the exec timeout of an action, so that an xdotool that does not answer ends. The mean time of a
// fixed or human action is at most 5 minutes and a random wait is less than two times its mean, so each run takes less
// than 10 minutes.
const maxInputTimeout = 10 * time.Minute

// asciiKeysyms are the keysym names of the ASCII characters that are not letters or digits.
var asciiKeysyms = map[rune]string{
	' ': "space", '!': "exclam", '"': "quotedbl", '#': "numbersign", '$': "dollar", '%': "percent",
	'&': "ampersand", '\'': "apostrophe", '(': "parenleft", ')': "parenright", '*': "asterisk", '+': "plus",
	',': "comma", '-': "minus", '.': "period", '/': "slash", ':': "colon", ';': "semicolon", '<': "less",
	'=': "equal", '>': "greater", '?': "question", '@': "at", '[': "bracketleft", '\\': "backslash",
	']': "bracketright", '^': "asciicircum", '_': "underscore", '`': "grave", '{': "braceleft", '|': "bar",
	'}': "braceright", '~': "asciitilde", '\n': "Return", '\t': "Tab",
}

// typedKey is one key of a fixed or human action: its xdotool line, the hold in that line, and the waits that it gets.
type typedKey struct {
	line        string
	hold        time.Duration
	pause, rare bool
}

// typingKeys are the keys of a fixed or human action.
func typingKeys(req model.InputRequest, o model.TypingOptions) ([]typedKey, error) {
	var keys []typedKey
	switch req.Action {
	case model.InputType:
		text := []rune(req.Text)
		for i, c := range text {
			switch {
			case c == '\r' && i+1 < len(text) && text[i+1] == '\n':
				continue
			case c == '\r':
				c = '\n'
			case c < 0x20 && c != '\n' && c != '\t', c >= 0x7f && c < 0xa0:
				return nil, badRequest("text has the control character U+%04X at character %d; send it with the key action", c, i+1)
			}
			k := typedKey{pause: model.TypingPauseAfter(c), rare: o.Mode == model.TypingHuman && model.TypingRare(c)}
			if name, ok := asciiKeysyms[c]; ok {
				k.line = "key --clearmodifiers --delay 0 " + name
			} else if c < 0x80 {
				k.line = "key --clearmodifiers --delay 0 " + string(c)
			} else {
				// Not in the keymap: xdotool maps a spare keycode, which needs the hold.
				k.line, k.hold = "type --clearmodifiers --delay 24 -- "+string(c), typeHold
			}
			keys = append(keys, k)
		}
	case model.InputKey:
		for _, combo := range strings.Fields(req.Keys) {
			norm, err := normalizeCombo(combo)
			if err != nil {
				return nil, err
			}
			parts := strings.Split(norm, "+")
			for i, p := range parts {
				if name, ok := asciiKeysyms[rune(p[0])]; ok && len(p) == 1 {
					parts[i] = name
				}
			}
			keys = append(keys, typedKey{line: "key --clearmodifiers --delay 0 " + strings.Join(parts, "+")})
		}
	default:
		return nil, badRequest("typing is only for the type and key actions")
	}
	return keys, nil
}

// checkTypingTime refuses keys whose mean real time is more than the limit. It does not use the random waits of a run,
// so the same action always gets the same answer.
func checkTypingTime(keys []typedKey, o model.TypingOptions, keyCost time.Duration) error {
	type gap struct {
		hold  time.Duration
		pause bool
	}
	means := map[gap]float64{}
	lo, hi := o.RareWait()
	var ms float64
	var keysOnly, slowest time.Duration // keysOnly is the time without any wait
	for i, k := range keys {
		if k.rare {
			ms += float64(lo+hi) / 2
		}
		if i == len(keys)-1 {
			break // no wait after the last key
		}
		g := gap{k.hold, k.pause}
		mean, ok := means[g]
		if !ok {
			mean = meanGapMS(o, k.pause, int((keyCost+k.hold)/time.Millisecond))
			means[g] = mean
		}
		ms += mean
		keysOnly += keyCost + k.hold
		slowest = max(slowest, keyCost+k.hold)
	}
	err := o.CheckTypingTime(len(keys), time.Duration(ms*float64(time.Millisecond)))
	if err == nil {
		return nil
	}
	if keysOnly > model.MaxTypingDuration {
		return badRequest("%s; a key takes up to %s in this den, also with a shorter wait", err, slowest)
	}
	return badRequest("%s", err)
}

// meanGapMS is the mean time in ms from one key to the next when the key itself takes keyMS: the mean of the larger of
// the wait and keyMS over all the waits that typingWait can give.
func meanGapMS(o model.TypingOptions, pause bool, keyMS int) float64 {
	if o.Mode != model.TypingHuman {
		return float64(max(o.DelayMS, keyMS))
	}
	maxPause := 0
	if pause && o.PauseMS != nil {
		maxPause = *o.PauseMS
	}
	short := 0 // the sum of what each wait below keyMS lacks
	for w := o.MinMS; w <= min(o.MaxMS, keyMS); w++ {
		for p := 0; p <= min(maxPause, keyMS-w); p++ {
			short += keyMS - w - p
		}
	}
	return float64(o.MinMS+o.MaxMS+maxPause)/2 + float64(short)/float64((o.MaxMS-o.MinMS+1)*(maxPause+1))
}

// immediateTime is the time that an immediate type or key action can take. A new line in a text starts two programs
// (immediateTypeScript), so it counts as two keys.
func immediateTime(req model.InputRequest, keyCost time.Duration) time.Duration {
	key := max(keyCost, model.TypingImmediateDelayMS*time.Millisecond)
	if req.Action == model.InputKey {
		return time.Duration(len(strings.Fields(req.Keys))) * key
	}
	var total time.Duration
	for _, c := range req.Text {
		switch {
		case c == '\n' || c == '\r':
			total += 2 * key
		case c >= 0x80:
			total += max(keyCost+typeHold, key)
		default:
			total += key
		}
	}
	return total
}

// inputTimeout is the exec timeout of an action that takes d.
func inputTimeout(d time.Duration) time.Duration {
	return min(30*time.Second+d*3/2, maxInputTimeout)
}

// typingScript is the "xdotool -" script of a fixed or human action and its real time: for each key but the last, the
// larger of its wait and the time that the key takes, plus the extra waits before rare symbols.
// getmouselocation after each key prints one line: the output counts the keys sent.
func typingScript(keys []typedKey, o model.TypingOptions, keyCost time.Duration, rng *rand.Rand) (string, time.Duration) {
	var b strings.Builder
	var total time.Duration
	for i, k := range keys {
		// The time of the previous key comes off the wait after it, never off the extra wait of a rare symbol.
		var s time.Duration
		if i > 0 {
			prev := keys[i-1]
			s = max(typingWait(o, prev.pause, rng)-prev.hold-keyCost, 0)
			total += prev.hold + keyCost + s
		}
		if k.rare {
			extra := rareWait(o, rng)
			total += extra
			s += extra
		}
		if s > 0 {
			fmt.Fprintf(&b, "sleep %d.%03d\n", s/time.Second, (s%time.Second)/time.Millisecond)
		}
		b.WriteString(k.line)
		b.WriteString("\ngetmouselocation\n")
	}
	return b.String(), total
}

// typingWait is the wait after one key.
func typingWait(o model.TypingOptions, pause bool, rng *rand.Rand) time.Duration {
	ms := o.DelayMS
	if o.Mode == model.TypingHuman {
		ms = o.MinMS + rng.IntN(o.MaxMS-o.MinMS+1)
		if pause && o.PauseMS != nil && *o.PauseMS > 0 {
			ms += rng.IntN(*o.PauseMS + 1)
		}
	}
	return time.Duration(ms) * time.Millisecond
}

// rareWait is the extra wait before a rare symbol.
func rareWait(o model.TypingOptions, rng *rand.Rand) time.Duration {
	lo, hi := o.RareWait()
	return time.Duration(lo+rng.IntN(hi-lo+1)) * time.Millisecond
}

// stopInputScript kills the processes of an input exec: those with KNOLL_INPUT=$0 in their environment.
const stopInputScript = `for p in /proc/[0-9]*; do grep -qxzF "KNOLL_INPUT=$0" "$p/environ" 2>/dev/null && kill "${p#/proc/}"; done; true`

// lineCounter counts the lines written to it.
type lineCounter struct{ n atomic.Int64 }

func (c *lineCounter) Write(p []byte) (int, error) {
	c.n.Add(int64(bytes.Count(p, []byte{'\n'})))
	return len(p), nil
}
