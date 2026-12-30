package runner

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

//go:embed typekeys.py
var typeKeysAction string

//go:embed typekeys_x11.py
var typeKeysDisplay string

// typeKeysProgram puts the characters that the keymap does not have on spare key codes and runs xdotool
// (docs/ARCHITECTURE.md, Characters outside ASCII). It needs python3 in the den. The job comes on stdin. -I: Python does
// not load modules from the home folder.
var typeKeysProgram = typeKeysDisplay + typeKeysAction

const typeKeysScript = `command -v python3 >/dev/null 2>&1 || exit 41; exec python3 -I -c "$0"`

// The exit codes of typeKeysScript and typeKeysProgram. Every other code is the one of xdotool.
const (
	exitNoPython      = 41
	exitUnknownName   = 42
	exitNoKeymap      = 43
	exitFewKeyCodes   = 44
	exitKeymapChanged = 45 // the only one after the first key
)

const (
	// maxPartNeeds is the number of different characters that one part can have when it is the only one.
	maxPartNeeds = 10
	// partNeeds is that number when there are several parts. A small number keeps the time long until a key code is
	// used again.
	partNeeds = 4
	// newNeedTime is the least time of the first use of a character in one of several parts. The program waits 25 ms
	// for each key code that it uses again. Measured with 10,000 different characters: 28.1 to 28.6 ms for each one.
	newNeedTime = 29 * time.Millisecond
	// keymapTime is the time of the keymap work of one action. Measured: 25 ms in runc and 35 ms in gVisor.
	keymapTime = 100 * time.Millisecond
	// The characters of an action stay on their key codes this long after its last key, so that a slow app can still
	// read them. A secret returns after this time. The next action waits for it when it needs these key codes.
	keyCodesKeep = 5 * time.Second
)

// typeKeysJob is the stdin of typeKeysProgram.
type typeKeysJob struct {
	Parts []typeKeysPart `json:"parts"`
	Keep  int64          `json:"keep"` // keyCodesKeep in ms
	Wait  bool           `json:"wait"` // for a secret: return only when the key codes are free
}

type typeKeysPart struct {
	Text  map[string]string `json:"text"`  // the characters outside ASCII, each with its letterPair
	Names []string          `json:"names"` // the key names that the keymap may not have, also those of ASCII characters
	Keys  int               `json:"keys"`  // the number of keys
	Cmd   []string          `json:"cmd"`   // the xdotool command that types the part
	In    string            `json:"in"`    // its stdin
}

// standardKey matches the key names of the keymap with the layout "us", the aliases of xdotool and the key code numbers.
// These keys need no Python.
var standardKey = regexp.MustCompile(`^(?:[A-Za-z0-9]|[0-9]{2,}|F[1-9]|F1[0-2]|` +
	`(?i:alt|ctrl|control|meta|super|shift|enter|return)|` +
	`(?:Shift|Control|Alt|Super)_[LR]|Meta_L|ISO_Level3_Shift|Caps_Lock|Num_Lock|Scroll_Lock|` +
	`Return|Escape|BackSpace|Tab|ISO_Left_Tab|Linefeed|Delete|Insert|Home|End|Prior|Next|Page_Up|Page_Down|Up|Down|Left|Right|` +
	`Print|Sys_Req|Pause|Break|Menu|` +
	`KP_(?:[0-9]|Enter|Add|Subtract|Multiply|Divide|Decimal|Equal|Home|End|Prior|Next|Page_Up|Page_Down|Up|Down|Left|Right|Begin|Insert|Delete))$`)

// asciiNames are the names in asciiKeysyms.
var asciiNames = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range asciiKeysyms {
		names[name] = true
	}
	return names
}()

// comboNeeds are the names of a key combination that the keymap may not have.
func comboNeeds(combo string) []string {
	var needs []string
	for name := range strings.SplitSeq(combo, "+") {
		if !standardKey.MatchString(name) && !asciiNames[name] {
			needs = append(needs, name)
		}
	}
	return needs
}

// asciiNeeds has the name of each ASCII character that a keyboard layout may not have. All layouts have the blank, Tab
// and Return.
var asciiNeeds = func() (needs [0x80][]string) {
	for c := rune('!'); c <= '~'; c++ {
		name, ok := asciiKeysyms[c]
		if !ok {
			name = string(c)
		}
		needs[c] = []string{name}
	}
	return needs
}()

// comboASCII are the ASCII characters of a key combination, as in asciiNeeds.
func comboASCII(combo string) []string {
	var names []string
	for name := range strings.SplitSeq(combo, "+") {
		if len(name) == 1 || asciiNames[name] && name != "space" && name != "Return" && name != "Tab" {
			names = append(names, name)
		}
	}
	return names
}

// letterPair are the characters of the key code for r, without and with Shift: a letter and its other case, or r two
// times. A letter whose other case is in ASCII, such as the Turkish i without a dot, has no pair: ASCII stays on its own
// keys.
func letterPair(r rune) string {
	small := unicode.ToLower(r)
	capital := unicode.ToUpper(small)
	if min(small, capital) > unicode.MaxASCII && unicode.ToLower(capital) == small && (r == small || r == capital) {
		return string(small) + string(capital)
	}
	return string(r) + string(r)
}

// keyCodeOf names the key code that a need gets: the letterPair of a character, or the key name. The two cases of an
// ASCII letter share one key code.
func keyCodeOf(need string) string {
	if len(need) == 1 {
		return strings.ToLower(need)
	}
	if r := []rune(need); len(r) == 1 {
		return letterPair(r[0])
	}
	return need
}

// divideKeys sets the part and the least time of keys with needs. It reports whether a key has a need. one keeps all
// the keys in one part.
func divideKeys(keys []typedKey, one bool) bool {
	different := map[string]bool{}
	for _, k := range keys {
		for _, need := range k.needs {
			different[keyCodeOf(need)] = true
		}
	}
	if len(different) <= maxPartNeeds || one {
		return len(different) > 0
	}
	part := 0
	seen := map[string]bool{} // in this part
	for i := range keys {
		k := &keys[i]
		added := 0
		for _, need := range k.needs {
			if !seen[keyCodeOf(need)] {
				added++
			}
		}
		if added > 0 && len(seen) > 0 && len(seen)+added > partNeeds {
			part++
			clear(seen)
			added = len(k.needs)
		}
		for _, need := range k.needs {
			seen[keyCodeOf(need)] = true
		}
		k.part, k.least = part, time.Duration(added)*newNeedTime
	}
	return true
}

// typeKeysStdin is the job for keys that divideKeys divided. command gives the xdotool command and its stdin for the
// keys of one part.
func typeKeysStdin(action string, keys []typedKey, secret bool, command func(part []typedKey) ([]string, string)) (string, error) {
	job := typeKeysJob{Keep: keyCodesKeep.Milliseconds(), Wait: secret}
	for len(keys) > 0 {
		n := 1
		for n < len(keys) && keys[n].part == keys[0].part {
			n++
		}
		p := typeKeysPart{Text: map[string]string{}, Names: []string{}, Keys: n}
		seen := map[string]bool{}
		for _, k := range keys[:n] {
			for _, need := range k.needs {
				switch {
				case seen[need]:
				case action == model.InputType && need[0] >= utf8.RuneSelf:
					p.Text[need] = keyCodeOf(need)
				default:
					p.Names = append(p.Names, need)
				}
				seen[need] = true
			}
		}
		p.Cmd, p.In = command(keys[:n])
		job.Parts = append(job.Parts, p)
		keys = keys[n:]
	}
	b, err := json.Marshal(job)
	return string(b), err
}

// typeKeysError is the error for an exit code of typeKeysProgram, or nil for a code of xdotool. stderr ends with the
// detail. secret is an action whose text must not be in the error.
func typeKeysError(code int, stderr string, keys int, secret bool) error {
	detail := stderr[strings.LastIndexByte(stderr, '\n')+1:]
	const nothing = "Nothing was typed."
	switch code {
	case exitNoPython:
		return conflict("this den has no python3. Install python3 in the den, or use only standard keys and the ASCII characters of its keyboard layout. %s", nothing)
	case exitUnknownName:
		return badRequest("no key has the name %q. %s", detail, nothing)
	case exitNoKeymap:
		return errorf(model.ErrInternal, "the node cannot read the keymap of the den: %s. %s", detail, nothing)
	case exitFewKeyCodes:
		if secret {
			return badRequest("the keymap has too few spare key codes")
		}
		return conflict("the keymap of this den has too few spare key codes for the characters that its keyboard layout does not have. %s Put the text in the clipboard of the den, and paste it.", nothing)
	case exitKeymapChanged:
		if secret {
			return conflict("another program changed the keymap of the den during the typing. The app can have a part of the secret, or wrong characters.")
		}
		// Only a number: a program in the den can write anything here, also a secret.
		typed := "a part"
		if n, err := strconv.Atoi(detail); err == nil && n >= 0 && n <= keys {
			typed = strconv.Itoa(n)
		}
		return conflict("another program changed the keymap of the den during the typing. Knoll typed %s of %d keys, and characters outside ASCII can be missing or wrong.", typed, keys)
	}
	return nil
}

// inputLock is the keyboard of a den. users are the actions that have it or wait for it.
type inputLock struct {
	turn  chan struct{}
	users int
}

// lockInput waits until no other type or key action runs in the den: xdotool programs share the modifier keys, and the
// stop of an action releases all keys. Call the result to unlock.
func (r *Runner) lockInput(ctx context.Context, den string) (func(), error) {
	r.mu.Lock()
	l := r.inputs[den]
	if l == nil {
		l = &inputLock{turn: make(chan struct{}, 1)}
		r.inputs[den] = l
	}
	l.users++
	r.mu.Unlock()
	leave := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(r.inputs, den)
		}
	}
	select {
	case l.turn <- struct{}{}:
		return func() { <-l.turn; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, fmt.Errorf("input stopped before the first key: %w", ctx.Err())
	}
}

// typingRun is the exec of a type or key action.
type typingRun struct {
	cmd      []string
	stdin    string
	keys     int
	took     time.Duration // the real time, without the random spread, and with the wait for the key codes
	counts   bool          // stdout has one line for each key that xdotool sent
	keyCodes bool          // runs typeKeysProgram
	ascii    []string      // what the keymap must have before the first key. Then cmd runs lookScript.
}

// planTyping makes the exec of a type or key action. cmd is the command of the immediate mode. An action whose keys
// are all in the keymap runs xdotool alone. missing are the ASCII characters that an earlier exec of this action did not
// find in the keymap (typingRun.ascii), or nil.
func planTyping(req model.InputRequest, o model.TypingOptions, cmd []string, keyCost time.Duration, secret bool, missing []string) (typingRun, error) {
	immediate := o.Mode == model.TypingImmediate
	run := typingRun{cmd: cmd, counts: !immediate}
	var keys []typedKey
	var err error
	if immediate {
		keys, err = immediateKeys(req)
	} else {
		keys, err = typingKeys(req, o)
	}
	if err != nil {
		return run, err
	}
	if missing == nil {
		run.ascii = asciiOf(keys)
	}
	for i := range keys {
		for _, name := range keys[i].ascii {
			if slices.Contains(missing, name) {
				keys[i].needs = append(keys[i].needs, name)
			}
		}
	}
	run.keys, run.keyCodes = len(keys), divideKeys(keys, secret)
	var extra time.Duration
	if run.keyCodes {
		extra = keymapTime
		if secret {
			extra += keyCodesKeep
		}
	}

	command := func(part []typedKey) ([]string, string) {
		lines := make([]string, len(part))
		for i, k := range part {
			lines[i] = k.line
		}
		if req.Action == model.InputKey {
			return immediateKeyCmd(lines), ""
		}
		return immediateTypeCmd(strings.Join(lines, "")), ""
	}
	if immediate {
		const least = model.TypingImmediateDelayMS * time.Millisecond
		// The limit counts the least time of a key, as in every version. Without spare key codes, the caller checked it.
		if run.keyCodes {
			if err := o.CheckTypingTime(len(keys), immediateTime(keys[:len(keys)-1], least)+extra); err != nil {
				return run, badRequest("%s", err)
			}
		}
		run.took = immediateTime(keys, max(keyCost, least)) + extra
	} else {
		if err := checkTypingTime(keys, o, keyCost, extra); err != nil {
			return run, err
		}
		scripts, took := typingScripts(keys, o, keyCost, typingRand())
		run.cmd, run.took = []string{"xdotool", "-"}, took+extra
		if !run.keyCodes {
			run.stdin = scripts[0]
		}
		command = func(part []typedKey) ([]string, string) { return []string{"xdotool", "-"}, scripts[part[0].part] }
	}
	if run.keyCodes {
		run.took += keyCodesKeep // the limit does not count it, because only the program knows if it has to wait
		run.cmd = []string{"/bin/sh", "-c", typeKeysScript, typeKeysProgram}
		if run.stdin, err = typeKeysStdin(req.Action, keys, secret, command); err != nil {
			return run, err
		}
	}
	if len(run.ascii) > 0 {
		if immediate && !run.keyCodes {
			run.cmd, run.stdin = immediateStdin(req, keys)
		}
		run.cmd = append([]string{"/bin/sh", "-c", lookScript, "sh"}, run.cmd...)
	}
	return run, nil
}
