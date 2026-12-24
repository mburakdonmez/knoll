package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The key codes stay for 5 s after the last use, then they are free.
func TestTypingFreesTheKeyCodes(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	input := func(text string) {
		t.Helper()
		if _, err := r.Input(context.Background(), id, typeReq(text, nil)); err != nil {
			t.Fatal(err)
		}
	}
	input(turkish)
	if n := d.after(4900 * time.Millisecond); n != 7 {
		t.Fatalf("%d key codes before 5 s, want 7: a letter shares its key code with its other case", n)
	}
	if n := d.after(200 * time.Millisecond); n != 0 {
		t.Fatalf("%d key codes after 5 s", n)
	}
	input("ü€")
	d.after(3 * time.Second)
	input("ü")
	if n := d.after(3 * time.Second); n != 1 {
		t.Fatalf("%d key codes: the first action must free only what the second one did not use", n)
	}
	if n := d.after(3 * time.Second); n != 0 {
		t.Fatalf("%d key codes at the end", n)
	}
}

func TestCanceledTypingFreesTheKeyCodes(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	if err := d.cancel(r, id, 350, typeReq("üşü€üşü", fixedMS(100))); !strings.Contains(err.Error(), "of 7 keys") {
		t.Fatal(err)
	}
	if n := len(d.Typed); n == 0 || n == 7 {
		t.Fatalf("%d keys before the cancel", n)
	}
	if n := d.after(4500 * time.Millisecond); n != 3 {
		t.Fatalf("%d key codes 4.5 s after the cancel: the app must have time to read them", n)
	}
	if n := d.after(time.Second); n != 0 {
		t.Fatalf("%d key codes 5.5 s after the cancel", n)
	}
}

// The app reads its keys 4 s late. An action after another one must not change the characters of the first one, also when
// it needs all the spare key codes.
func TestTypingKeepsTheKeyCodesOfAnEarlierAction(t *testing.T) {
	const first = "一丁七万丈三上下不与"
	for name, second := range map[string]string{
		"one part": "专且世丙业丛东丝两严", "many parts": manyCharacters(60) + "丁", "the same": first, "a secret": "专且世丙业丛东丝两严",
	} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		d.Late = 4000
		d.after(0)
		for _, text := range []string{first, second} {
			start := d.Clock
			var err error
			if name == "a secret" && text == second {
				err = r.typeSecret(context.Background(), id, []byte(text), &model.SecretUseResult{})
			} else {
				_, err = r.Input(context.Background(), id, typeReq(text, nil))
			}
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if waited := d.Clock - start; name == "the same" && waited > 1000 {
				t.Errorf("the same characters again: %.0f ms", waited)
			}
		}
		d.after(10 * time.Second)
		if got := strings.Join(d.Typed[:10], ""); got != first {
			t.Errorf("%s: the first text arrived as %q", name, got)
		}
		if got := strings.Join(d.Typed[10:], ""); got != second && name != "many parts" {
			t.Errorf("%s: the second text arrived as %q", name, got)
		}
	}

	// A canceled action cannot record the last use of its key codes. The time counts from its end.
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	text := strings.Repeat(first, 30)
	_ = d.cancel(r, id, 2000, typeReq(text, nil))
	if n := len(d.Typed); n < 100 || n > 200 {
		t.Fatalf("%d of 300 keys at the cancel", n)
	}
	d.Late = 4000
	if _, err := r.Input(context.Background(), id, typeReq("专且世丙业丛东丝两严", nil)); err != nil {
		t.Fatal(err)
	}
	d.after(10 * time.Second)
	if n := len(d.Typed) - 10; strings.Join(d.Typed[:n], "") != string([]rune(text)[:n]) {
		t.Errorf("the canceled text arrived as %q", d.Typed[:n])
	}
}

// A stopped xdotool leaves a key down. The X server drops the next press of this key.
func TestAStoppedActionLeavesNoKeyDown(t *testing.T) {
	for _, text := range []string{strings.Repeat("ab", 50), strings.Repeat("üş", 50)} {
		for mode, o := range typingModes {
			r, id, d := newKeyDen(t, model.RuntimeRunc)
			// The first key after the start of xdotool goes down at 0 or 1 ms.
			_ = d.cancel(r, id, 2, typeReq(text, o))
			if len(d.Typed) == 0 || len(d.down()) != 0 {
				t.Errorf("%s: %d keys, %v are down", mode, len(d.Typed), d.down())
			}
		}
	}

	// Another program can leave a key down. Then no key code gets a character while its key is down.
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	if _, err := r.Input(context.Background(), id, typeReq("üş", nil)); err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	_ = json.Unmarshal(d.state, &state)
	for code := range d.Keymap {
		n, _ := strconv.Atoi(code)
		state["down"] = append(state["down"].([]any), n)
	}
	d.state, _ = json.Marshal(state)
	if len(d.down()) != 2 {
		t.Fatalf("keys down: %v", d.down())
	}
	for _, wait := range []time.Duration{0, 6 * time.Second} {
		typed := len(d.Typed)
		d.after(wait)
		if _, err := r.Input(context.Background(), id, typeReq("ü中€", nil)); err != nil || strings.Join(d.Typed[typed:], "") != "ü中€" {
			t.Errorf("%s after the stop: %v, got %q", wait, err, d.Typed[typed:])
		}
	}
}

// A long action runs when the time of the key codes of the action before it ends. The cleaner of the first action must not
// clear a key code that the second one uses.
func TestTypingKeepsItsKeyCodesFromAnEarlierCleaner(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	d.Late = 200
	d.after(0)
	for _, text := range []string{"üş", strings.Repeat("ü€ş", 40)} {
		typed := len(d.Typed)
		if _, err := r.Input(context.Background(), id, typeReq(text, fixedMS(100))); err != nil || strings.Join(d.Typed[typed:], "") != text {
			t.Fatalf("%v, got %q", err, d.Typed[typed:])
		}
		d.after(2 * time.Second)
	}
}

// The second action needs a character of the first one only in a later part. The cleaner of the first action clears it
// before that. This is not a change by another program.
func TestTypingAfterTheKeyCodesOfAnEarlierAction(t *testing.T) {
	r, id, d := newKeyDen(t, model.RuntimeRunc)
	for _, text := range []string{"üş", manyCharacters(60) + "üş"} {
		typed := len(d.Typed)
		if _, err := r.Input(context.Background(), id, typeReq(text, nil)); err != nil || strings.Join(d.Typed[typed:], "") != text {
			t.Fatalf("%v, got %q", err, d.Typed[typed:])
		}
	}
}

// Another program can change the keymap at any time of the typing. A loss without an error is not correct.
func TestTypingReportsAChangedKeymap(t *testing.T) {
	layout := map[int][]int{250: {0x1ba, 0x1aa}, 251: {0xfc, 0xdc}, 252: {0x100011f, 0x100011e}} // şŞ üÜ ğĞ
	for _, tt := range []struct {
		name, text string
		o          *model.TypingOptions
		keymap     map[int][]int
		late       int
	}{
		{"spare key codes", "aüşüşüşü", fixedMS(100), nil, 0},
		{"characters of the layout", "aüşğüşğüşğ", fixedMS(100), layout, 0},
		{"between two parts", manyCharacters(60), nil, nil, 200},
		{"between two parts, characters of the layout", "üş" + manyCharacters(60) + "ğ", nil, layout, 200},
	} {
		lost, errs := 0, 0
		for at := 5; at < 3000; at += 190 {
			r, id, d := newKeyDen(t, model.RuntimeRunc)
			d.setKeymap(tt.keymap)
			d.Late, d.Events = tt.late, [][]any{{at, "layout", ""}}
			start := d.Clock
			_, err := r.Input(context.Background(), id, typeReq(tt.text, tt.o))
			if start+float64(at) > d.Clock {
				break // the action ended before
			}
			complete := d.typed() == tt.text
			if !complete {
				lost++
			}
			if err != nil {
				errs++
				if Code(err) != model.ErrConflict || strings.Contains(err.Error(), "Nothing was typed") || !strings.Contains(err.Error(), "changed the keymap") {
					t.Errorf("%s, change after %d ms: %v", tt.name, at, err)
				}
			} else if !complete {
				t.Errorf("%s, change after %d ms: no error, got %q", tt.name, at, d.typed())
			}
		}
		if lost == 0 || errs == 0 {
			t.Errorf("%s: %d losses, %d errors: the changes did not hit the typing", tt.name, lost, errs)
		}
	}
}

// A person in the VNC view changes the keymap too, but not the characters of the action.
func TestTypingWithAPersonInTheVNCView(t *testing.T) {
	for _, text := range []string{"aüşüşüşü", manyCharacters(60)} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		for at := 1; at < 2000; at += 37 {
			d.Events = append(d.Events, []any{at, "person", "ü"}, []any{at + 3, "person", "ñ"})
		}
		if _, err := r.Input(context.Background(), id, typeReq(text, nil)); err != nil || d.typed() != text {
			t.Errorf("%v, got %q", err, d.typed())
		}
	}
}

// When another program takes the spare key codes during the typing, the error tells how many keys were typed.
func TestTypingTellsThatAPartWasTyped(t *testing.T) {
	for mode, o := range map[string]*model.TypingOptions{"immediate": nil, "fixed": fixedMS(10)} {
		r, id, d := newKeyDen(t, model.RuntimeRunc)
		d.Events = [][]any{{20, "take", 12}} // during the first part
		text := manyCharacters(60)
		_, err := r.Input(context.Background(), id, typeReq(text, o))
		n := len(d.Typed)
		if Code(err) != model.ErrConflict || strings.Contains(err.Error(), "Nothing was typed") || !strings.Contains(err.Error(), fmt.Sprintf("typed %d of 60 keys", n)) {
			t.Errorf("%s: %v, the app got %d", mode, err, n)
		}
		if n == 0 || n == 60 || d.typed() != string([]rune(text)[:n]) {
			t.Errorf("%s: got %q", mode, d.typed())
		}
	}
}
