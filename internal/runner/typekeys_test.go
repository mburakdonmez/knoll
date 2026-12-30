package runner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestTypedTextReachesALateApp(t *testing.T) {
	for mode, o := range typingModes {
		r, id, d := newKeyDen(t, model.RuntimeRunsc)
		for _, tt := range []struct {
			text    string
			late    int
			stopped []int
		}{
			{turkish + turkish, 30, nil},
			{"ğabc def 123ş", 30, nil},
			{strings.Repeat("ü", 40), 30, nil},
			{"5€ = \"中文\" 😀 naïve\nß\r\nÿŸµ x", 30, nil},
			{turkish + turkish, 0, []int{0, 2000}},
			{manyCharacters(60), 0, nil},
			{manyCharacters(60) + turkish, 240, nil},
			{"a" + strings.Repeat(manyCharacters(12), 3) + "b", 240, nil},
		} {
			d.state, d.Late, d.Stopped = nil, tt.late, tt.stopped
			res, err := r.Input(context.Background(), id, typeReq(tt.text, o))
			want := strings.ReplaceAll(tt.text, "\r\n", "\n")
			if err != nil || d.typed() != want {
				t.Errorf("%s, %d ms late, stopped %v: %v\n got %q\nwant %q", mode, tt.late, tt.stopped, err, d.typed(), want)
			}
			if n := len([]rune(want)); mode != "immediate" && res.Keys != n {
				t.Errorf("%s: %d keys, want %d", mode, res.Keys, n)
			}
			if len(d.execs) != 1 {
				t.Errorf("%s: %d execs", mode, len(d.execs))
			}
			d.execs = nil
		}
	}
}

func TestPressedKeysReachALateApp(t *testing.T) {
	const keys = "udiaeresis Udiaeresis shift+udiaeresis ctrl+udiaeresis U015F 0x100015f ctrl+alt+U015E scedilla F13 XF86AudioPlay KP_Separator Return a & ctrl+/"
	want := []string{"ü", "Ü", "Ü", "ctrl+ü", "ş", "ş", "ctrl+alt+Ş", "ş", "F13", "XF86AudioPlay", "KP_Separator", "\n", "a", "&", "ctrl+/"}
	for mode, o := range typingModes {
		if o != nil && o.PauseMS != nil {
			o = &model.TypingOptions{Mode: o.Mode, MinMS: o.MinMS, MaxMS: o.MaxMS}
		}
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		d.Late = 30
		if _, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputKey, Keys: keys, Typing: o}); err != nil || !slices.Equal(d.Typed, want) {
			t.Errorf("%s: %v\n got %q\nwant %q", mode, err, d.Typed, want)
		}
	}
}

// Before a Knoll action, a person typed ü in the VNC view. The VNC server put it on a key code, and the first key of
// xdotool takes it away again.
func TestTypedTextAfterAPersonInTheVNCView(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	d.Events = [][]any{{1, "person", "ü"}}
	d.after(10 * time.Millisecond)
	d.Events = nil
	if _, err := r.Input(context.Background(), id, typeReq("aüb", nil)); err != nil || d.typed() != "aüb" {
		t.Fatalf("%v, got %q", err, d.typed())
	}
}

// The keymap of the den can have the character, for example with a Turkish layout. Then it needs no spare key code.
func TestTypedCharacterOfTheLayout(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	d.setKeymap(map[int][]int{250: {0x1ba, 0x1aa}}) // ş and Ş with their old numbers
	if _, err := r.Input(context.Background(), id, typeReq("şŞ", nil)); err != nil || d.typed() != "şŞ" || len(d.Keymap) != 0 {
		t.Fatalf("%v, got %q, key codes %v", err, d.typed(), d.Keymap)
	}
}

// A typed secret leaves no character in the keymap. Its characters are in no argument and in no error.
func TestTypedSecretLeavesACleanKeymap(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunsc)
	const secret = "Pärölş€12ığ"
	d.Stopped = []int{100, 4500}
	var out model.SecretUseResult
	if err := r.typeSecret(context.Background(), id, []byte(secret), &out); err != nil || out.Keys != 11 || d.typed() != secret {
		t.Fatalf("%v, %+v, got %q", err, out, d.typed())
	}
	var state struct{ Rows []any }
	_ = json.Unmarshal(d.state, &state)
	if len(d.Keymap) != 0 || len(state.Rows) != 0 {
		t.Fatalf("after the call: key codes %v, property %v", d.Keymap, state.Rows)
	}
	for _, arg := range d.execs[0].Cmd {
		if strings.ContainsAny(arg, "äöş€ığ") {
			t.Fatalf("a character of the secret is an argument")
		}
	}

	// A secret that does not fit in the keymap at the same time: the text of today, and no key.
	d.state, d.Stopped = nil, nil
	err := r.typeSecret(context.Background(), id, []byte(manyCharacters(20)), &out)
	if Code(err) != model.ErrConflict || err.Error() != "the secret has characters that cannot be typed. Use the clipboard or a file." || len(d.Typed) != 0 {
		t.Fatalf("too many characters: %v, typed %q", err, d.typed())
	}
	// The spare key codes can hold 16 characters, and a secret is never typed in parts.
	d.state = nil
	if err := r.typeSecret(context.Background(), id, []byte(manyCharacters(16)), &out); err != nil || d.typed() != manyCharacters(16) || len(d.Keymap) != 0 {
		t.Fatalf("16 characters: %v, got %q", err, d.typed())
	}
}

func TestTypingRefusesBeforeTheFirstKey(t *testing.T) {
	no := false
	full := func(d *keyDen) { // other programs use all but 9 spare key codes
		keymap := map[int][]int{}
		for _, code := range []int{93, 97, 103, 120, 132, 149, 154, 168, 178, 183} {
			keymap[code] = []int{0x1000400, 0}
		}
		d.setKeymap(keymap)
	}
	for _, tt := range []struct {
		name       string
		req        model.InputRequest
		set        func(*keyDen)
		code, text string
	}{
		{"no python3", typeReq("aü", nil), func(d *keyDen) { d.Python = &no }, model.ErrConflict, "this den has no python3. Install python3 in the den"},
		{"unknown name", model.InputRequest{Action: model.InputKey, Keys: "a udiaeresis nosuchkey"}, nil, model.ErrBadRequest, `no key has the name "nosuchkey"`},
		{"unknown name after many", model.InputRequest{Action: model.InputKey, Keys: "U4E00 U4E01 U4E02 U4E03 U4E04 U4E05 U4E06 U4E07 U4E08 U4E09 U4E0A U4E0B nosuchkey"}, nil, model.ErrBadRequest, `no key has the name "nosuchkey"`},
		{"unknown name, fixed", model.InputRequest{Action: model.InputKey, Keys: "nosuchkey", Typing: fixedMS(10)}, nil, model.ErrBadRequest, `no key has the name "nosuchkey"`},
		{"no key code", model.InputRequest{Action: model.InputKey, Keys: "a 1abc", Typing: fixedMS(10)}, nil, model.ErrBadRequest, `no key has the name "1abc"`},
		{"symbol above 29 bits", model.InputRequest{Action: model.InputKey, Keys: "a 0x20000000"}, nil, model.ErrBadRequest, `no key has the name "0x20000000"`},
		{"symbol of 32 bits, fixed", model.InputRequest{Action: model.InputKey, Keys: "a ctrl+0xffffffff", Typing: fixedMS(10)}, nil, model.ErrBadRequest, `no key has the name "0xffffffff"`},
		{"no display", typeReq("ü", nil), func(d *keyDen) { d.Display = &no }, model.ErrInternal, "keymap"},
		{"few key codes", typeReq("a"+manyCharacters(11), nil), full, model.ErrConflict, "too few spare key codes"},
		{"few key codes, one part", typeReq("a"+manyCharacters(8), fixedMS(10)), full, model.ErrConflict, "too few spare key codes"},
	} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		if tt.set != nil {
			tt.set(d)
		}
		before := d.after(0)
		_, err := r.Input(context.Background(), id, tt.req)
		if Code(err) != tt.code || !strings.Contains(err.Error(), tt.text) || !strings.Contains(err.Error(), "Nothing was typed") {
			t.Errorf("%s: %v", tt.name, err)
		}
		if len(d.Typed) != 0 || len(d.Keymap) != before || len(d.execs) != 1 {
			t.Errorf("%s: typed %q, key codes %v, %d execs", tt.name, d.typed(), d.Keymap, len(d.execs))
		}
	}
}

// xdotool cannot type these control characters. It types the characters around them and reports no error.
func TestTypingRefusesControlCharacters(t *testing.T) {
	r, id, execs := typingDen(t, model.RuntimeRunc)
	works := []rune{'\b', '\t', '\n', '\r', 0x1b, 0x7f}
	for c := rune(0); c < 0xa0; c++ {
		if c == 0x20 {
			c = 0x7f
		}
		*execs = nil
		_, err := r.Input(context.Background(), id, typeReq("ab"+string(c)+"c", nil))
		if slices.Contains(works, c) {
			if err != nil || len(*execs) != 1 {
				t.Errorf("U+%04X worked before: %v", c, err)
			}
			continue
		}
		if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "at character 3") || len(*execs) != 0 {
			t.Errorf("U+%04X: %v, %d execs", c, err, len(*execs))
		}
	}
}

// ASCII text and standard keys need no Python when the keymap has them.
func TestASCIIInputStaysOneXdotoolExec(t *testing.T) {
	r, id, execs := typingDen(t, model.RuntimeRunsc)
	for _, tt := range []struct {
		req    model.InputRequest
		cmd    []string
		script string
	}{
		{typeReq("-rf \x1b~", nil), []string{"xdotool", "type", "--clearmodifiers", "--delay", "12", "--file", "-"}, "-rf \x1b~"},
		{typeReq("a\nb", nil), []string{"/bin/sh", "-c", "read -r _ || exit; " + immediateTypeScript, "sh", "a", "b"}, "\n"},
		{typeReq("a~", fixedMS(60)), []string{"xdotool", "-"},
			"key --clearmodifiers --delay 0 a\ngetmouselocation\nsleep 0.060\nkey --clearmodifiers --delay 0 asciitilde\ngetmouselocation\n"},
		{model.InputRequest{Action: model.InputKey, Keys: "ctrl+a 38 F5 KP_Enter Page_Up Control_L+Shift_R+Home Caps_Lock ampersand & Super_L"},
			[]string{"xdotool", "-"}, "key --clearmodifiers -- ctrl+a 38 F5 KP_Enter Page_Up Control_L+Shift_R+Home Caps_Lock ampersand ampersand Super_L\n"},
		{model.InputRequest{Action: model.InputKey, Keys: "ctrl+Home Return"}, strings.Fields("xdotool key --clearmodifiers -- ctrl+Home Return"), ""},
		{model.InputRequest{Action: model.InputKey, Keys: "Enter Alt+F4", Typing: fixedMS(1)}, []string{"xdotool", "-"},
			"key --clearmodifiers --delay 0 Return\ngetmouselocation\nsleep 0.001\nkey --clearmodifiers --delay 0 alt+F4\ngetmouselocation\n"},
	} {
		*execs = nil
		if _, err := r.Input(context.Background(), id, tt.req); err != nil || len(*execs) != 1 {
			t.Errorf("%+v: %v, %d execs", tt.req, err, len(*execs))
			continue
		}
		if e := (*execs)[0]; !reflect.DeepEqual(e.opts.Cmd, tt.cmd) || e.script != tt.script {
			t.Errorf("%+v:\n got %q %q\nwant %q %q", tt.req, e.opts.Cmd, e.script, tt.cmd, tt.script)
		}
	}
}

// Python must not load a module from the home folder, which is the current folder of the exec.
func TestTypeKeysIgnoresFilesInTheCurrentFolder(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs python3 and fork")
	}
	dir := t.TempDir()
	for _, name := range []string{"json.py", "signal.py", "ctypes.py"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("raise SystemExit(99)\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command("/bin/sh", "-c", typeKeysScript, typeKeysProgram)
	c.Dir, c.Env = dir, []string{"PATH=" + os.Getenv("PATH"), "PYTHONPATH=" + dir}
	c.Stdin = strings.NewReader(`{"parts": [], "keep": 0, "wait": false}`)
	out, err := c.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitNoKeymap { // there is no display
		t.Fatalf("%v\n%s", err, out)
	}
}

// A letter with two cases uses one key code. The node decides the pairs, and the program uses them.
func TestTypedLetterPairs(t *testing.T) {
	for r, want := range map[rune]string{
		'ü': "üÜ", 'Ü': "üÜ", 'ⲁ': "ⲁⲀ", 'я': "яЯ", 'ÿ': "ÿŸ",
		'ı': "ıı", 'İ': "İİ", 'µ': "µµ", 'μ': "μΜ", 'ǅ': "ǅǅ", 'ſ': "ſſ", '€': "€€", '中': "中中",
	} {
		if got := letterPair(r); got != want {
			t.Errorf("%c: %q, want %q", r, got, want)
		}
	}
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	for _, text := range []string{"ⲀⲁⲂⲃⲄⲅⲆⲇⲈⲉⲊⲋⲌⲍⲎⲏⲐⲑ", "ĞğŞşĆćŁłŃńŚśŹźŻżĄąĘę"} {
		d.state = nil
		if _, err := r.Input(context.Background(), id, typeReq(text, nil)); err != nil || d.typed() != text {
			t.Errorf("%v, got %q", err, d.typed())
		}
	}
}
