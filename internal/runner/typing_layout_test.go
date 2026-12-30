package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// usKeymap is a keymap with all ASCII characters, as xmodmap prints it.
func usKeymap() string {
	var b strings.Builder
	for c := '!'; c <= '~'; c++ {
		fmt.Fprintf(&b, "keycode %3d = %s\n", 10+(c-'!')/2, asciiNeeds[c][0])
	}
	return b.String()
}

// showKeymap does the part of lookScript in a fake den, and gives the exec of its command.
func (f *fakeBackend) showKeymap(opts backend.ExecOptions) backend.ExecOptions {
	if len(opts.Cmd) < 5 || opts.Cmd[2] != lookScript {
		return opts
	}
	keymap := usKeymap
	if f.keymap != nil {
		keymap = f.keymap
	}
	_, _ = io.WriteString(opts.Stderr, keymap()+keymapEnd+"\n")
	opts.Cmd = opts.Cmd[4:]
	return opts
}

// useLayout takes characters out of the keymap of the den.
func (d *keyDen) useLayout(without string) {
	d.after(0)
	var state struct{ Keymap map[int][]int }
	_ = json.Unmarshal(d.state, &state)
	changed := map[int][]int{}
	for code, symbols := range state.Keymap {
		for i, symbol := range symbols {
			if symbol > ' ' && symbol <= '~' && strings.ContainsRune(without, rune(symbol)) {
				symbols[i] = 0xfe52 // a dead key
				changed[code] = symbols
			}
		}
	}
	d.setKeymap(changed)
}

const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// A character that the layout does not have goes on a spare key code before the first key, so an app that reads late gets it.
func TestTypingASCIIOutsideTheLayout(t *testing.T) {
	const pangram = "The quick brown fox jumps over the lazy dog 42"
	for _, mode := range []string{"immediate", "fixed", "human 1"} {
		o := typingModes[mode]
		for _, tt := range []struct {
			name, without, text string
			execs               int
		}{
			{"de", "^`", "a^b`c~d", 2},
			{"de, not used", "^`", "a~b\nc", 1},
			{"de, lines", "^`", "a^b\n`c", 2},
			{"de, also not ASCII", "^`", "ü^ü`ş", 2},
			{"pt", "^`~", "~a^b`c", 2},
			{"ru", letters, "Hello World", 2},
			{"ru, many", letters, pangram, 2},
			{"us", "", "a^b`c~d", 1},
		} {
			r, id, d := newKeyDen(t, model.RuntimeRunsc)
			d.useLayout(tt.without)
			d.Late = 30
			res, err := r.Input(context.Background(), id, typeReq(tt.text, o))
			if err != nil || d.typed() != tt.text || len(d.execs) != tt.execs || mode != "immediate" && res.Keys != len([]rune(tt.text)) {
				t.Errorf("%s %s: %v, %d keys, %d execs, got %q", mode, tt.name, err, res.Keys, len(d.execs), d.typed())
			}
		}
	}
}

func TestPressedASCIIKeysOutsideTheLayout(t *testing.T) {
	for mode, o := range map[string]*model.TypingOptions{"immediate": nil, "fixed": fixedMS(10)} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		d.useLayout(letters + "^")
		d.Late = 30
		req := model.InputRequest{Action: model.InputKey, Keys: "asciicircum ctrl+c ^ 1 Return", Typing: o}
		if _, err := r.Input(context.Background(), id, req); err != nil || !slices.Equal(d.Typed, []string{"^", "ctrl+c", "^", "1", "\n"}) {
			t.Errorf("%s: %v, got %q", mode, err, d.Typed)
		}
	}
}

// Shift gives the capital letter, also when the letter is on a spare key code.
func TestPressedShiftOutsideTheLayout(t *testing.T) {
	for mode, o := range map[string]*model.TypingOptions{"immediate": nil, "fixed": fixedMS(10)} {
		for _, without := range []string{"", letters} {
			r, id, d := newKeyDen(t, model.RuntimeRunc)
			d.useLayout(without)
			d.Late = 30
			req := model.InputRequest{Action: model.InputKey, Keys: "a shift+d ctrl+shift+t d D shift+D", Typing: o}
			if _, err := r.Input(context.Background(), id, req); err != nil || !slices.Equal(d.Typed, []string{"a", "D", "ctrl+T", "d", "D", "D"}) {
				t.Errorf("%s, without %q: %v, got %q", mode, without, err, d.Typed)
			}
			if without != "" && len(d.Keymap) != 3 {
				t.Errorf("%s: key codes %v, want 3: the cases of a letter share one", mode, d.Keymap)
			}
		}
	}
}

// layoutDen is a den without ^ whose execs run in exec.
func layoutDen(t *testing.T, exec func(backend.ExecOptions) backend.ExecResult) (*Runner, string, *fakeBackend) {
	r, f, id := desktopRunner(t)
	f.keymap = func() string { return strings.ReplaceAll(usKeymap(), "asciicircum", "dead_circumflex") }
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) { return exec(opts), nil }
	return r, id, f
}

// The cancel comes when the second exec starts, and the stop script ends before the command reads its stdin.
func TestCanceledTypingBeforeTheSecondExecReads(t *testing.T) {
	for mode, o := range map[string]*model.TypingOptions{"immediate": nil, "fixed": fixedMS(10)} {
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		second, got := false, ""
		r, id, _ := layoutDen(t, func(opts backend.ExecOptions) backend.ExecResult {
			if isStop(opts.Cmd) {
				close(stopped)
				return backend.ExecResult{}
			}
			if second = slices.Contains(opts.Cmd, typeKeysProgram); second {
				cancel()
				<-stopped
			}
			in, _ := io.ReadAll(opts.Stdin)
			got += string(in)
			return backend.ExecResult{}
		})
		_, err := r.Input(ctx, id, typeReq("a^", o))
		cancel()
		if !errors.Is(err, context.Canceled) || !second || got != "" {
			t.Errorf("%s: %v, second exec %v, stdin %q", mode, err, second, got)
		}
	}
}

// The command does not end alone. The node must not wait for its timeout.
func TestTypingWithAnEndlessKeymap(t *testing.T) {
	stopped := make(chan struct{})
	got := ""
	r, id, f := layoutDen(t, func(opts backend.ExecOptions) backend.ExecResult {
		if isStop(opts.Cmd) {
			close(stopped)
			return backend.ExecResult{}
		}
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("no stop")
		}
		in, _ := io.ReadAll(opts.Stdin)
		got += string(in)
		return backend.ExecResult{ExitCode: 143}
	})
	f.keymap = func() string { return strings.Repeat("keycode  38 = a A a A\n", maxInputErrors/20) }
	_, err := r.Input(context.Background(), id, typeReq("a", nil))
	if Code(err) != model.ErrInternal || !strings.Contains(err.Error(), "longer than 1 MiB. Nothing was typed.") || got != "" {
		t.Errorf("%v, stdin %q", err, got)
	}
}

func TestInputErrors(t *testing.T) {
	e := newInputErrors(true)
	for _, s := range []string{"keycode  38 = a\nknoll-", "key", "map\n", "an error\n"} {
		_, _ = io.WriteString(e, s)
	}
	if m := <-e.keymap; m != "keycode  38 = a\nknoll-keymap\n" || e.message() != "an error" || e.isFull() {
		t.Errorf("keymap %q, message %q, full %v", m, e.message(), e.isFull())
	}
	for _, look := range []bool{true, false} {
		e = newInputErrors(look)
		for range 40 {
			_, _ = e.Write(make([]byte, 64<<10))
		}
		if e.buf.Len() != maxInputErrors || e.isFull() != look {
			t.Errorf("look %v: %d bytes, full %v", look, e.buf.Len(), e.isFull())
		}
	}
}

// An earlier action or a person in the VNC view can have the character on a key code for some time. Then it is not safe.
func TestTypingASCIIThatIsInTheKeymapForSomeTime(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	d.useLayout("^`")
	d.Late = 30
	want := ""
	for range 3 { // the key codes of the first action become free during the second one
		if _, err := r.Input(context.Background(), id, typeReq(strings.Repeat("^a", 40), fixedMS(50))); err != nil {
			t.Fatal(err)
		}
		d.after(1500 * time.Millisecond)
		want += strings.Repeat("^a", 40)
	}
	if d.typed() != want {
		t.Errorf("got %q", d.typed())
	}

	r, id, d = newKeyDen(t, model.RuntimeRunc)
	d.useLayout("^`")
	d.Late = 30
	d.Events = [][]any{{1, "person", "^"}}
	d.after(10 * time.Millisecond)
	d.Events = nil
	if _, err := r.Input(context.Background(), id, typeReq("a^b", nil)); err != nil || d.typed() != "a^b" {
		t.Errorf("after a person: %v, got %q", err, d.typed())
	}
}

func TestTypedSecretOutsideTheLayout(t *testing.T) {
	logs := captureLog(t)
	r, id, d := newKeyDen(t, model.RuntimeRunsc)
	d.useLayout("^`")
	d.Late = 30
	const secret = "pa^ss`word"
	var out model.SecretUseResult
	if err := r.typeSecret(context.Background(), id, []byte(secret), &out); err != nil || out.Keys != 10 || d.typed() != secret || len(d.Keymap) != 0 {
		t.Fatalf("%v, %+v, got %q, key codes %v", err, out, d.typed(), d.Keymap)
	}
	for _, e := range d.execs {
		if args := fmt.Sprint(e.Env, strings.ReplaceAll(strings.Join(e.Cmd, " "), typeKeysProgram, "")); strings.Contains(args, "asciicircum") || strings.Contains(args, "^") {
			t.Errorf("a character of the secret is in the command: %s", args)
		}
	}
	no := false
	d.Python, d.state = &no, nil
	d.useLayout("^`")
	err := r.typeSecret(context.Background(), id, []byte(secret), &out)
	if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "no python3") || strings.ContainsAny(err.Error()+logs.String(), "^`") || len(d.Typed) != 0 {
		t.Errorf("no python3: %v, typed %q", err, d.typed())
	}
	// 20 different letters are more than the spare key codes.
	d.Python, d.state = nil, nil
	d.useLayout(letters)
	err = r.typeSecret(context.Background(), id, []byte(letters[:20]), &out)
	if err == nil || err.Error() != "the secret has characters that cannot be typed. Use the clipboard or a file." || len(d.Typed) != 0 {
		t.Errorf("too many letters: %v, typed %q", err, d.typed())
	}
}

func TestTypingOutsideTheLayoutRefusesBeforeTheFirstKey(t *testing.T) {
	no := false
	for _, tt := range []struct {
		name       string
		req        model.InputRequest
		set        func(*keyDen)
		code, text string
	}{
		{"no python3", typeReq("a^", nil), func(d *keyDen) { d.Python = &no }, model.ErrConflict, "no python3"},
		// 5001 keys are exactly 5 minutes, without the time of the keymap.
		{"over the limit", typeReq(strings.Repeat("a", 5000)+"^", fixedMS(60)), nil, model.ErrBadRequest, "the limit is 5m0s"},
	} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		d.useLayout("^`")
		if tt.set != nil {
			tt.set(d)
		}
		if _, err := r.Input(context.Background(), id, tt.req); Code(err) != tt.code || !strings.Contains(err.Error(), tt.text) || len(d.Typed) != 0 {
			t.Errorf("%s: %v, typed %q", tt.name, err, d.typed())
		}
	}
	// A den from another image can have no xmodmap. It types as before.
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	d.useLayout("^`")
	d.f.keymap = func() string { return "" }
	if _, err := r.Input(context.Background(), id, typeReq("a^", nil)); err != nil || len(d.execs) != 1 || len(d.Typed) != 2 {
		t.Errorf("no xmodmap: %v, %d execs, %d keys", err, len(d.execs), len(d.Typed))
	}
}

func TestMissingKeys(t *testing.T) {
	const keymap = `keycode   8 =
keycode   9 = Escape NoSymbol Escape
keycode  10 = Farsi_1 exclam Farsi_1 exclam grave 1 grave
keycode  15 = 6 ampersand 6 ampersand notsign
keycode  24 = q Q Cyrillic_shorti Cyrillic_SHORTI at Greek_OMEGA at
keycode  49 = dead_circumflex degree dead_circumflex degree U2032 U2033 U2032
keycode  93 = asciicircum asciicircum asciicircum asciicircum
keycode  94 = less less less less
keycode  97 = backslash underscore backslash underscore
keycode 103 = d D d D
keycode 248 = asciitilde NoSymbol asciitilde
`
	names := strings.Fields("exclam 1 8 9 q Q at asciicircum less backslash underscore d D asciitilde grave")
	if got := missingKeys(keymap, names); !slices.Equal(got, []string{"8", "9", "asciicircum", "d", "D", "asciitilde"}) {
		t.Errorf("missing %q", got)
	}
	if got := missingKeys(usKeymap(), names); got != nil {
		t.Errorf("us: missing %q", got)
	}
}

// The real script with a fake xmodmap: the command gets its stdin, and stderr has the keymap and its end.
func TestLookScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	dir := t.TempDir()
	run := func() (string, string) {
		c := exec.Command("/bin/sh", "-c", lookScript, "sh", "/bin/cat")
		c.Env = []string{"PATH=" + dir}
		c.Stdin = strings.NewReader("the keys")
		var out strings.Builder
		errs := newInputErrors(true)
		c.Stdout, c.Stderr = &out, errs
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
		if msg := errs.message(); msg != "" {
			t.Errorf("message %q", msg)
		}
		return out.String(), <-errs.keymap
	}
	if out, keymap := run(); out != "the keys" || keymap != keymapEnd+"\n" {
		t.Errorf("no xmodmap: %q, %q", out, keymap)
	}
	const line = "keycode  24 = q Q q Q"
	if err := os.WriteFile(filepath.Join(dir, "xmodmap"), []byte("#!/bin/sh\n[ \"$1\" = -pke ] && echo '"+line+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, keymap := run(); out != "the keys" || keymap != line+"\n"+keymapEnd+"\n" {
		t.Errorf("%q, %q", out, keymap)
	}
}
