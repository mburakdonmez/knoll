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

// Measured mean time of one key and its getmouselocation on a slow computer (a WSL test machine, 2026-10-31). The limit
// and the timeout of an action count it when it is longer than the wait. The wait itself does not depend on it: see paceKeys.
const (
	keyCostRunsc = 25 * time.Millisecond
	keyCostRunc  = 7 * time.Millisecond
)

// maxInputTimeout bounds the exec timeout of an action, so that an xdotool that does not answer ends. The mean time of a
// fixed or human action is at most 5 minutes and a random wait is less than two times its mean, so each run takes less
// than 10 minutes.
const maxInputTimeout = 10 * time.Minute

// exitTimeout is the exit code of "timeout", which ends each exec in the den.
const exitTimeout = 124

// asciiKeysyms are the keysym names of the ASCII characters that are not letters or digits.
var asciiKeysyms = map[rune]string{
	' ': "space", '!': "exclam", '"': "quotedbl", '#': "numbersign", '$': "dollar", '%': "percent",
	'&': "ampersand", '\'': "apostrophe", '(': "parenleft", ')': "parenright", '*': "asterisk", '+': "plus",
	',': "comma", '-': "minus", '.': "period", '/': "slash", ':': "colon", ';': "semicolon", '<': "less",
	'=': "equal", '>': "greater", '?': "question", '@': "at", '[': "bracketleft", '\\': "backslash",
	']': "bracketright", '^': "asciicircum", '_': "underscore", '`': "grave", '{': "braceleft", '|': "bar",
	'}': "braceright", '~': "asciitilde", '\n': "Return", '\t': "Tab",
}

// typedKey is one key of an action: its xdotool line (immediate: the character or the key combination), and the waits
// that it gets.
type typedKey struct {
	line        string
	pause, rare bool
	// needs are its characters or key names that the keymap may not have. divideKeys sets its part and the least time
	// that it takes.
	needs []string
	// ascii are the names of its ASCII characters. Most keymaps have them.
	ascii []string
	part  int
	least time.Duration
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
				k.line, k.ascii = "key --clearmodifiers --delay 0 "+name, asciiNeeds[c]
			} else if c < 0x80 {
				k.line, k.ascii = "key --clearmodifiers --delay 0 "+string(c), asciiNeeds[c]
			} else {
				// typeKeysProgram puts it in the keymap.
				k.line, k.needs = "type --clearmodifiers --delay 0 -- "+string(c), []string{string(c)}
			}
			keys = append(keys, k)
		}
	case model.InputKey:
		for _, combo := range strings.Fields(req.Keys) {
			norm, err := normalizeCombo(combo)
			if err != nil {
				return nil, err
			}
			keys = append(keys, typedKey{line: "key --clearmodifiers --delay 0 " + norm, needs: comboNeeds(norm), ascii: comboASCII(norm)})
		}
	default:
		return nil, badRequest("typing is only for the type and key actions")
	}
	return keys, nil
}

// immediateKeys are the keys of an immediate type or key action.
func immediateKeys(req model.InputRequest) ([]typedKey, error) {
	var keys []typedKey
	if req.Action == model.InputKey {
		for combo := range strings.FieldsSeq(req.Keys) {
			norm, err := normalizeCombo(combo)
			if err != nil {
				return nil, err
			}
			keys = append(keys, typedKey{line: norm, needs: comboNeeds(norm), ascii: comboASCII(norm)})
		}
		return keys, nil
	}
	i := 0
	for _, c := range req.Text {
		i++
		if (c < 0x20 || c >= 0x7f && c < 0xa0) && !strings.ContainsRune(immediateControls, c) {
			return nil, badRequest("text has the control character U+%04X at character %d, which has no key", c, i)
		}
		k := typedKey{line: string(c)}
		if c >= 0x80 {
			k.needs = []string{k.line}
		} else {
			k.ascii = asciiNeeds[c]
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// immediateControls are the control characters that "xdotool type" can type: each one has a key. It drops the other
// ones and reports no error.
const immediateControls = "\b\t\n\r\x1b\x7f"

// checkTypingTime refuses keys whose mean real time is more than the limit. extra is the time that does not depend on
// the keys. It does not use the random waits of a run, so the same action always gets the same answer.
func checkTypingTime(keys []typedKey, o model.TypingOptions, keyCost, extra time.Duration) error {
	type gap struct {
		least time.Duration
		pause bool
	}
	means := map[gap]float64{}
	lo, hi := o.RareWait()
	ms := float64(extra) / float64(time.Millisecond)
	var keysOnly, slowest time.Duration // keysOnly is the time without any wait
	for i, k := range keys {
		if k.rare {
			ms += float64(lo+hi) / 2
		}
		if i == len(keys)-1 {
			break // no wait after the last key
		}
		key := max(keyCost, k.least)
		g := gap{k.least, k.pause}
		mean, ok := means[g]
		if !ok {
			mean = meanGapMS(o, k.pause, int(key/time.Millisecond))
			means[g] = mean
		}
		ms += mean
		keysOnly += key
		slowest = max(slowest, key)
	}
	err := o.CheckTypingTime(len(keys), time.Duration(ms*float64(time.Millisecond)))
	if err == nil {
		return nil
	}
	if keysOnly > model.MaxTypingDuration {
		err = fmt.Errorf("%w; a key takes up to %s in this den, also with a shorter wait", err, slowest)
	}
	return &Error{Code: model.ErrBadRequest, Message: err.Error(), tooLong: true}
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

// immediateTime is the time of the keys of an immediate action when each one takes keyTime. A new line in a text starts
// two programs (immediateTypeScript), so it counts as two keys.
func immediateTime(keys []typedKey, keyTime time.Duration) time.Duration {
	var total time.Duration
	for _, k := range keys {
		if k.line == "\n" || k.line == "\r" {
			total += keyTime
		}
		total += max(keyTime, k.least)
	}
	return total
}

// inputTimeout is the exec timeout of an action that takes d.
func inputTimeout(d time.Duration) time.Duration {
	return min(30*time.Second+d*3/2, maxInputTimeout)
}

// typingScripts are the scripts of a fixed or human action, one for each part, and their real time: for each key but the
// last, the larger of the time that it takes and its wait, with the extra wait before a rare symbol.
// getmouselocation after each key prints one line: the output counts the keys sent. A "sleep" line is not for xdotool. It
// is the time from the start of a key to the start of the next one, for paceKeys and typekeys.py.
func typingScripts(keys []typedKey, o model.TypingOptions, keyCost time.Duration, rng *rand.Rand) ([]string, time.Duration) {
	var scripts []string
	var b strings.Builder
	var total time.Duration
	for i, k := range keys {
		var s, key time.Duration
		if i > 0 {
			prev := keys[i-1]
			s, key = typingWait(o, prev.pause, rng), max(keyCost, prev.least)
			if k.part != prev.part {
				scripts = append(scripts, b.String())
				b.Reset()
			}
		}
		if k.rare {
			s += rareWait(o, rng)
		}
		total += max(s, key)
		if s > 0 {
			fmt.Fprintf(&b, "sleep %d.%03d\n", s/time.Second, (s%time.Second)/time.Millisecond)
		}
		b.WriteString(k.line)
		b.WriteString(keyEnd)
	}
	return append(scripts, b.String()), total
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

// stopInputScript ends the processes of an input exec: those with KNOLL_INPUT=$0 in their environment. It returns when
// they are gone, so that no key comes after it. It leaves the cleaner of typeKeysProgram ("knoll-keys").
const stopInputScript = `n=0; while [ $n -lt 60 ]; do left=
for p in $(grep -lxzF "KNOLL_INPUT=$0" /proc/[0-9]*/environ 2>/dev/null); do p=${p%/environ}
name=; read -r name 2>/dev/null <"$p/comm"; [ "$name" = knoll-keys ] && continue
left=1; if [ $n -lt 20 ]; then kill "${p#/proc/}"; else kill -9 "${p#/proc/}"; fi 2>/dev/null; done
[ "$left" ] || break; n=$((n+1)); sleep 0.05; done`

// releaseKeysScript releases all keys (the key codes 008 to 255). A stopped xdotool can leave a key down. Then the X
// server repeats this key and drops its next press.
const releaseKeysScript = `xdotool keyup --delay 0 $(seq -w 8 255)`

// lineCounter counts the lines written to it, and tells paceKeys about each one.
type lineCounter struct {
	n     atomic.Int64
	lines chan struct{}
}

func (c *lineCounter) Write(p []byte) (int, error) {
	n := bytes.Count(p, []byte{'\n'})
	c.n.Add(int64(n))
	for range n {
		select {
		case c.lines <- struct{}{}:
		default: // nobody waits for it
		}
	}
	return len(p), nil
}
