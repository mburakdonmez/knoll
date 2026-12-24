package runner

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

// maxTypeText bounds one "type" action; xdotool types about 80 characters a second.
const maxTypeText = 10000

const maxScrollSteps = 200

var buttons = map[string]string{"": "1", "left": "1", "middle": "2", "right": "3"}

// keyAliases maps common names to xdotool key names. Keys are lower case.
var keyAliases = map[string]string{
	"enter": "Return", "return": "Return", "esc": "Escape", "escape": "Escape",
	"backspace": "BackSpace", "del": "Delete", "delete": "Delete", "ins": "Insert", "insert": "Insert",
	"tab": "Tab", "space": "space", "spacebar": "space",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"home": "Home", "end": "End", "pgup": "Prior", "pageup": "Prior", "pgdn": "Next", "pagedown": "Next",
	"ctrl": "ctrl", "control": "ctrl", "alt": "alt", "option": "alt", "shift": "shift",
	"cmd": "super", "command": "super", "super": "super", "win": "super", "meta": "super",
	"capslock": "Caps_Lock", "printscreen": "Print", "menu": "Menu",
}

// xdotoolArgs maps an input request to xdotool arguments. display bounds the
// coordinates when it is known.
func xdotoolArgs(req model.InputRequest, display *model.Display) ([]string, error) {
	checkXY := func(x, y int) error {
		if x < 0 || y < 0 {
			return badRequest("coordinates must not be negative (got %d,%d)", x, y)
		}
		if display != nil && (x >= display.Width || y >= display.Height) {
			return badRequest("coordinates %d,%d are outside the %dx%d display", x, y, display.Width, display.Height)
		}
		return nil
	}
	move := func(x, y int) []string { return []string{"mousemove", strconv.Itoa(x), strconv.Itoa(y)} }

	button, ok := buttons[strings.ToLower(req.Button)]
	if !ok {
		return nil, badRequest("button must be left, middle or right (got %q)", req.Button)
	}

	switch req.Action {
	case model.InputClick, model.InputDoubleClick:
		if err := checkXY(req.X, req.Y); err != nil {
			return nil, err
		}
		args := append(move(req.X, req.Y), "click")
		if req.Action == model.InputDoubleClick {
			args = append(args, "--repeat", "2", "--delay", "80")
		}
		return append(args, button), nil

	case model.InputMove:
		if err := checkXY(req.X, req.Y); err != nil {
			return nil, err
		}
		return move(req.X, req.Y), nil

	case model.InputDrag:
		if err := checkXY(req.X, req.Y); err != nil {
			return nil, err
		}
		if err := checkXY(req.ToX, req.ToY); err != nil {
			return nil, err
		}
		args := append(move(req.X, req.Y), "mousedown", button, "sleep", "0.1")
		args = append(args, move(req.ToX, req.ToY)...)
		return append(args, "sleep", "0.1", "mouseup", button), nil

	case model.InputType:
		if req.Text == "" {
			return nil, badRequest("type needs text")
		}
		if !utf8.ValidString(req.Text) {
			return nil, badRequest("text must be UTF-8")
		}
		if n := utf8.RuneCountInString(req.Text); n > maxTypeText {
			return nil, badRequest("text is %d characters, the limit is %d", n, maxTypeText)
		}
		return []string{"type", "--clearmodifiers", "--delay", "12", "--", req.Text}, nil

	case model.InputKey:
		combos := strings.Fields(req.Keys)
		if len(combos) == 0 {
			return nil, badRequest("key needs keys, for example \"ctrl+c\" or \"Return\"")
		}
		args := []string{"key", "--clearmodifiers", "--"}
		for _, c := range combos {
			norm, err := normalizeCombo(c)
			if err != nil {
				return nil, err
			}
			args = append(args, norm)
		}
		return args, nil

	case model.InputScroll:
		if req.DX == 0 && req.DY == 0 {
			return nil, badRequest("scroll needs dx or dy")
		}
		if abs(req.DX) > maxScrollSteps || abs(req.DY) > maxScrollSteps {
			return nil, badRequest("scroll steps must be at most %d", maxScrollSteps)
		}
		var args []string
		if req.X != 0 || req.Y != 0 {
			if err := checkXY(req.X, req.Y); err != nil {
				return nil, err
			}
			args = move(req.X, req.Y)
		}
		// X11 wheel buttons: 4 up, 5 down, 6 left, 7 right.
		if req.DY != 0 {
			args = append(args, "click", "--repeat", strconv.Itoa(abs(req.DY)), "--delay", "20", pick(req.DY > 0, "5", "4"))
		}
		if req.DX != 0 {
			args = append(args, "click", "--repeat", strconv.Itoa(abs(req.DX)), "--delay", "20", pick(req.DX > 0, "7", "6"))
		}
		return args, nil
	}
	return nil, badRequest("unknown input action %q (use click, double_click, move, drag, type, key or scroll)", req.Action)
}

// immediateTypeScript types each line ("$@") with xdotool type and presses Return between lines.
const immediateTypeScript = `n=0; for line; do ` +
	`if [ $n -gt 0 ]; then xdotool key --clearmodifiers Return || exit; fi; n=1; ` +
	`if [ -n "$line" ]; then xdotool type --clearmodifiers --delay 12 -- "$line" || exit; fi; done`

// inputCmd is the command of an immediate input action. xdotool type sends a new line as
// Linefeed, which many apps ignore, so text with new lines goes line by line with Return.
func inputCmd(req model.InputRequest, display *model.Display) ([]string, error) {
	args, err := xdotoolArgs(req, display)
	if err != nil {
		return nil, err
	}
	if req.Action == model.InputType {
		return immediateTypeCmd(req.Text), nil
	}
	return append([]string{"xdotool"}, args...), nil
}

// immediateTypeCmd types a text, or a part of it.
func immediateTypeCmd(text string) []string {
	if strings.ContainsAny(text, "\r\n") {
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		return append([]string{"/bin/sh", "-c", immediateTypeScript, "sh"}, strings.Split(text, "\n")...)
	}
	return []string{"xdotool", "type", "--clearmodifiers", "--delay", "12", "--", text}
}

// immediateKeyCmd presses key combinations of normalizeCombo.
func immediateKeyCmd(combos []string) []string {
	return append([]string{"xdotool", "key", "--clearmodifiers", "--"}, combos...)
}

// maxComboKeys bounds the names in one key combination. With 10 names, xdotool 3.20160805 leaves a key down.
const maxComboKeys = 9

// normalizeCombo validates one "+"-joined key combination and maps aliases and symbols to key names.
func normalizeCombo(combo string) (string, error) {
	if strings.Count(combo, "+") >= maxComboKeys {
		return "", badRequest("a key combination can have at most %d keys", maxComboKeys)
	}
	parts := strings.Split(combo, "+")
	for i, p := range parts {
		if p == "" {
			if combo == "+" {
				return "plus", nil
			}
			return "", badRequest("invalid key combination %q", combo)
		}
		for _, r := range p {
			if r < 0x21 || r > 0x7e {
				return "", badRequest("invalid key name %q in %q", p, combo)
			}
		}
		if a, ok := keyAliases[strings.ToLower(p)]; ok && (len(p) > 1) {
			parts[i] = a
		} else if name, ok := asciiKeysyms[rune(p[0])]; ok && len(p) == 1 {
			parts[i] = name
		} else if len(p) > 1 && strings.Trim(p, "0123456789") == "" {
			if code, err := strconv.Atoi(p); err != nil || code < 8 || code > 255 {
				return "", badRequest("invalid key %q in %q: a key code is a number from 8 to 255", p, combo)
			}
		}
	}
	return strings.Join(parts, "+"), nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func pick(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
