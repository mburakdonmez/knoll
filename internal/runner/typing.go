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
const (
	keyCostRunsc = 25 * time.Millisecond
	keyCostRunc  = 7 * time.Millisecond
)

// typeHold is the time of "type --delay 24" for one character: press, 12 ms, release.
const typeHold = 12 * time.Millisecond

// asciiKeysyms are the keysym names of the ASCII characters that are not letters or digits.
var asciiKeysyms = map[rune]string{
	' ': "space", '!': "exclam", '"': "quotedbl", '#': "numbersign", '$': "dollar", '%': "percent",
	'&': "ampersand", '\'': "apostrophe", '(': "parenleft", ')': "parenright", '*': "asterisk", '+': "plus",
	',': "comma", '-': "minus", '.': "period", '/': "slash", ':': "colon", ';': "semicolon", '<': "less",
	'=': "equal", '>': "greater", '?': "question", '@': "at", '[': "bracketleft", '\\': "backslash",
	']': "bracketright", '^': "asciicircum", '_': "underscore", '`': "grave", '{': "braceleft", '|': "bar",
	'}': "braceright", '~': "asciitilde", '\n': "Return", '\t': "Tab",
}

// typingScript is the "xdotool -" script of a fixed or human action, the key count and the sum of the waits.
// getmouselocation after each key prints one line: the output counts the keys sent.
func typingScript(req model.InputRequest, o model.TypingOptions, keyCost time.Duration, rng *rand.Rand) (string, int, time.Duration, error) {
	type key struct {
		line        string
		hold        time.Duration
		pause, rare bool
	}
	var keys []key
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
				return "", 0, 0, badRequest("text has the control character U+%04X at character %d; send it with the key action", c, i+1)
			}
			k := key{pause: model.TypingPauseAfter(c), rare: o.Mode == model.TypingHuman && model.TypingRare(c)}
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
				return "", 0, 0, err
			}
			parts := strings.Split(norm, "+")
			for i, p := range parts {
				if name, ok := asciiKeysyms[rune(p[0])]; ok && len(p) == 1 {
					parts[i] = name
				}
			}
			keys = append(keys, key{line: "key --clearmodifiers --delay 0 " + strings.Join(parts, "+")})
		}
	default:
		return "", 0, 0, badRequest("typing is only for the type and key actions")
	}

	var b strings.Builder
	var total time.Duration
	for i, k := range keys {
		// The time of the previous key comes off the wait after it, never off the extra wait of a rare symbol.
		var s time.Duration
		if i > 0 {
			prev := keys[i-1]
			wait := typingWait(o, prev.pause, rng)
			total += wait
			s = max(wait-prev.hold-keyCost, 0)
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
	return b.String(), len(keys), total, nil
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
