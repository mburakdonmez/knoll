package runner

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// lookScript runs the command "$@" and prints the keymap to stderr at the same time, with keymapEnd after it. The command
// gets its keys on stdin, so it types nothing before the node examined the keymap (feedKeys). The two start together
// because this takes less time. A den without xmodmap prints only keymapEnd.
const lookScript = `{ xmodmap -pke; echo ` + keymapEnd + `; } >&2 2>/dev/null & exec "$@"`

const keymapEnd = "knoll-keymap"

// maxInputErrors bounds what the node keeps of the stderr of an input exec. A keymap has some tens of KiB.
const maxInputErrors = 1 << 20

// keyEnd follows each key in a script of typingScripts.
const keyEnd = "\ngetmouselocation\n"

// lineCombos bounds the key combinations in one line for "xdotool -", which reads at most 4095 bytes a line.
const lineCombos = 20

// immediateStdin is the command of an immediate action with only ASCII characters that waits for its stdin.
func immediateStdin(req model.InputRequest, keys []typedKey) ([]string, string) {
	if req.Action == model.InputKey {
		var b strings.Builder
		for line := range slices.Chunk(keys, lineCombos) {
			b.WriteString("key --clearmodifiers --")
			for _, k := range line {
				b.WriteString(" " + k.line)
			}
			b.WriteByte('\n')
		}
		return []string{"xdotool", "-"}, b.String()
	}
	if cmd := immediateTypeCmd(req.Text); cmd[0] != "xdotool" { // immediateTypeScript
		cmd[2] = "read -r _ || exit; " + cmd[2]
		return cmd, "\n"
	}
	return []string{"xdotool", "type", "--clearmodifiers", "--delay", "12", "--file", "-"}, req.Text
}

// asciiOf are the different ASCII characters of keys.
func asciiOf(keys []typedKey) []string {
	var names []string
	seen := map[string]bool{}
	for _, k := range keys {
		for _, name := range k.ascii {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// missingKeys are the names that no key of a keymap has. keymap is the output of "xmodmap -pke". It has all the groups
// and levels that xdotool reads. An empty keymap says nothing, so nothing is missing.
//
// Some key codes have a character only for some time, and xdotool can lose it. They do not count: those of
// typeKeysProgram, which have an ASCII letter or the same character with and without Shift, and those that the VNC server
// gives to a person, from the highest one down.
func missingKeys(keymap string, names []string) []string {
	const lessKey = 94  // the last key code of the letter keys. 93 and most codes above it are spare.
	const lastKey = 132 // the last key code with a character in a layout, for example "jp"
	have := map[string]bool{}
	for line := range strings.Lines(keymap) {
		f := strings.Fields(line) // keycode 24 = q Q q Q at
		if len(f) < 4 || f[0] != "keycode" {
			continue
		}
		code, err := strconv.Atoi(f[1])
		spare := code >= lessKey-1 && code != lessKey
		if err != nil || code > lastKey || spare && len(f) > 4 && f[3] == f[4] {
			continue
		}
		for _, name := range f[3:] {
			if letter := len(name) == 1 && name > "9"; !spare || !letter {
				have[name] = true
			}
		}
	}
	if len(have) == 0 {
		return nil
	}
	var missing []string
	for _, name := range names {
		if !have[name] {
			missing = append(missing, name)
		}
	}
	return missing
}

// inputErrors is the stderr of an input exec: the first maxInputErrors bytes. keymap gets the output up to keymapEnd one
// time. full closes when keymapEnd is not in these bytes. Without a look at the keymap, both are nil.
type inputErrors struct {
	capped
	keymap chan string
	full   chan struct{}
	done   bool
}

func newInputErrors(look bool) *inputErrors {
	e := &inputErrors{capped: capped{max: maxInputErrors}, done: !look}
	if look {
		e.keymap, e.full = make(chan string, 1), make(chan struct{})
	}
	return e
}

func (e *inputErrors) Write(p []byte) (int, error) {
	from := max(0, e.buf.Len()-len(keymapEnd)) // keymapEnd can come in two pieces
	n, err := e.capped.Write(p)
	switch {
	case e.done:
	case bytes.Contains(e.buf.Bytes()[from:], []byte(keymapEnd+"\n")):
		e.done = true
		e.keymap <- e.buf.String()
	case e.truncated:
		e.done = true
		close(e.full)
	}
	return n, err
}

// isFull reports whether the keymap is longer than maxInputErrors.
func (e *inputErrors) isFull() bool {
	select {
	case <-e.full:
		return true
	default:
		return false
	}
}

// message is the output without the keymap.
func (e *inputErrors) message() string {
	var b strings.Builder
	for line := range strings.Lines(e.buf.String()) {
		if !strings.HasPrefix(line, "keycode ") && line != keymapEnd+"\n" {
			b.WriteString(line)
		}
	}
	return strings.TrimSpace(b.String())
}

// feedKeys writes the stdin of a run and closes it. When the keymap does not have all of run.ascii, it writes nothing, so
// the command types nothing, and it returns what is missing. After a cancel it writes nothing.
func feedKeys(ctx context.Context, stdin io.WriteCloser, run typingRun, keymap <-chan string, sent <-chan struct{}) []string {
	defer func() { _ = stdin.Close() }()
	if len(run.ascii) > 0 {
		select {
		case m := <-keymap:
			if missing := missingKeys(m, run.ascii); len(missing) > 0 {
				return missing
			}
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if run.counts && !run.keyCodes {
		pace(ctx, stdin, run.stdin, sent)
	} else {
		_, _ = io.WriteString(stdin, run.stdin)
	}
	return nil
}

// pace is paceKeys. Tests that do not examine the time replace it.
var pace = paceKeys

// paceKeys gives a script of typingScripts to "xdotool -", which types each line when it reads it. sent has one item for
// each key that xdotool typed. The wait counts from the start of a key, so the time of the key is a part of it, on each
// computer. The next key goes out when the wait is over and at most one key is still on its way: a key that takes longer
// than the wait does not wait for the way to the node and back, and after a delay in the den no keys come together.
func paceKeys(ctx context.Context, stdin io.Writer, script string, sent <-chan struct{}) {
	for i := 0; script != ""; i++ {
		var key string
		key, script, _ = strings.Cut(script, keyEnd)
		// The wait after the first key starts when xdotool typed it, because xdotool needs time to start.
		if i == 1 || i > 2 {
			select {
			case <-sent:
			case <-ctx.Done():
				return
			}
		}
		if s, ok := strings.CutPrefix(key, "sleep "); ok {
			s, key, _ = strings.Cut(s, "\n")
			wait, _ := time.ParseDuration(s + "s")
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return
			}
		}
		if _, err := io.WriteString(stdin, key+keyEnd); err != nil {
			return
		}
	}
}
