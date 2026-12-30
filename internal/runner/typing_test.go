package runner

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

func seeded() *rand.Rand { return rand.New(rand.NewChaCha8([32]byte{7})) }

// scriptOf gives the script of a request, its key count and its real time.
func scriptOf(req model.InputRequest, o model.TypingOptions, keyCost time.Duration, rng *rand.Rand) (string, int, time.Duration, error) {
	keys, err := typingKeys(req, o)
	if err != nil {
		return "", 0, 0, err
	}
	scripts, took := typingScripts(keys, o, keyCost, rng)
	return scripts[0], len(keys), took, nil
}

func TestTypingScriptFixed(t *testing.T) {
	o := model.TypingOptions{Mode: model.TypingFixed, DelayMS: 60}
	text := "-a \"q\"$\\\r\nü\t😀"
	got, keys, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: text}, o, 3*time.Millisecond, seeded())
	if err != nil {
		t.Fatal(err)
	}
	k := func(name string) string { return "key --clearmodifiers --delay 0 " + name + "\ngetmouselocation\n" }
	ty := func(c string) string { return "type --clearmodifiers --delay 0 -- " + c + "\ngetmouselocation\n" }
	full := "sleep 0.060\n" // the time of a key does not come off
	want := k("minus") + full + k("a") + full + k("space") + full + k("quotedbl") + full + k("q") + full + k("quotedbl") + full +
		k("dollar") + full + k("backslash") + full + k("Return") + full + ty("ü") + full + k("Tab") + full + ty("😀")
	if got != want {
		t.Fatalf("script\n%s\nwant\n%s", got, want)
	}
	if keys != 12 || total != 11*60*time.Millisecond {
		t.Fatalf("keys %d total %s", keys, total)
	}
}

func TestTypingScriptHuman(t *testing.T) {
	pause := 250
	o := model.TypingOptions{Mode: model.TypingHuman, MinMS: 40, MaxMS: 160, PauseMS: &pause}
	text := strings.Repeat("ab, cd. ", 50)
	got, keys, total, err := scriptOf(model.InputRequest{Action: model.InputType, Text: text}, o, 0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	again, _, _, _ := scriptOf(model.InputRequest{Action: model.InputType, Text: text}, o, 0, seeded())
	if got != again {
		t.Fatal("the same seed must give the same script")
	}
	var sleeps []time.Duration
	for line := range strings.Lines(got) {
		if s, ok := strings.CutPrefix(strings.TrimSpace(line), "sleep "); ok {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatal(err)
			}
			sleeps = append(sleeps, time.Duration(f*1000)*time.Millisecond)
		}
	}
	if keys != len(text) || len(sleeps) != keys-1 {
		t.Fatalf("keys %d sleeps %d", keys, len(sleeps))
	}
	var sum time.Duration
	var long int
	for i, s := range sleeps {
		sum += s
		after := rune(text[i])
		lo, hi := 40*time.Millisecond, 160*time.Millisecond
		if model.TypingPauseAfter(after) {
			hi += 250 * time.Millisecond
		}
		if s < lo || s > hi {
			t.Fatalf("sleep %d after %q is %s, want %s..%s", i, after, s, lo, hi)
		}
		if !model.TypingPauseAfter(after) && s > 160*time.Millisecond {
			t.Fatalf("pause after a letter: %s", s)
		}
		if s > 160*time.Millisecond {
			long++
		}
	}
	if sum != total || long == 0 {
		t.Fatalf("sum %s total %s, %d pauses", sum, total, long)
	}
	if mean := sum / time.Duration(len(sleeps)); mean < 80*time.Millisecond || mean > 160*time.Millisecond {
		t.Fatalf("mean wait %s is far from 100 ms plus pauses", mean)
	}
}

func TestTypingScriptKeysAndRejects(t *testing.T) {
	o := model.TypingOptions{Mode: model.TypingFixed, DelayMS: 100}
	got, keys, _, err := scriptOf(model.InputRequest{Action: model.InputKey, Keys: "Control+a , Delete enter"}, o, 0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for line := range strings.Lines(got) {
		lines = append(lines, strings.TrimSpace(line))
	}
	want := []string{"key --clearmodifiers --delay 0 ctrl+a", "getmouselocation", "sleep 0.100",
		"key --clearmodifiers --delay 0 comma", "getmouselocation", "sleep 0.100",
		"key --clearmodifiers --delay 0 Delete", "getmouselocation", "sleep 0.100",
		"key --clearmodifiers --delay 0 Return", "getmouselocation"}
	if keys != 4 || !reflect.DeepEqual(lines, want) {
		t.Fatalf("keys %d script %q", keys, lines)
	}
	for _, text := range []string{"a\x1bb", "a\x00", "a\x7f", "\u0085"} {
		if _, _, _, err := scriptOf(model.InputRequest{Action: model.InputType, Text: text}, o, 0, seeded()); Code(err) != model.ErrBadRequest {
			t.Errorf("%q: want bad_request, got %v", text, err)
		}
	}
	if _, _, _, err := scriptOf(model.InputRequest{Action: model.InputKey, Keys: "ctrl+"}, o, 0, seeded()); Code(err) != model.ErrBadRequest {
		t.Errorf("bad combo: %v", err)
	}
}

func desktopRunner(t *testing.T) (*Runner, *fakeBackend, string) {
	t.Helper()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{DefaultRuntime: "runc"})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	return r, f, b.ID
}

func TestInputTypingExec(t *testing.T) {
	r, f, id := desktopRunner(t)
	var mu sync.Mutex
	var execs []backend.ExecOptions
	var stdins []string
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		var in string
		if opts.Stdin != nil {
			b, _ := io.ReadAll(opts.Stdin)
			in = string(b)
			if opts.Stdout != nil {
				_, _ = io.WriteString(opts.Stdout, strings.Repeat("x:1 y:1 screen:0 window:1\n", strings.Count(in, "getmouselocation")))
			}
		}
		mu.Lock()
		execs, stdins = append(execs, opts), append(stdins, in)
		mu.Unlock()
		return backend.ExecResult{}, nil
	}
	res, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputType, Text: "-rf u"})
	if err != nil || res.Mode != model.TypingImmediate || res.Keys != 5 {
		t.Fatalf("immediate: %+v %v", res, err)
	}
	if want := []string{"xdotool", "type", "--clearmodifiers", "--delay", "12", "--file", "-"}; !reflect.DeepEqual(execs[0].Cmd, want) || stdins[0] != "-rf u" {
		t.Fatalf("immediate cmd %q", execs[0].Cmd)
	}
	res, err = r.Input(context.Background(), id, model.InputRequest{Action: model.InputType, Text: "hi", Typing: &model.TypingOptions{Mode: "fixed"}})
	if err != nil || res.Mode != model.TypingFixed || res.Keys != 2 {
		t.Fatalf("fixed: %+v %v", res, err)
	}
	if e := execs[1]; !reflect.DeepEqual(e.Cmd, []string{"xdotool", "-"}) || e.Env["DISPLAY"] != ":1" || e.Env["KNOLL_INPUT"] == "" ||
		stdins[1] != "key --clearmodifiers --delay 0 h\ngetmouselocation\nsleep 0.060\nkey --clearmodifiers --delay 0 i\ngetmouselocation\n" {
		t.Fatalf("fixed exec %+v stdin %q", e, stdins[1])
	}
	if _, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputType, Text: "x", Typing: &model.TypingOptions{Mode: "fast"}}); Code(err) != model.ErrBadRequest {
		t.Fatalf("bad mode: %v", err)
	}
	if res, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputClick, X: 1, Y: 1}); err != nil || res.Mode != "" || res.Keys != 0 {
		t.Fatalf("click: %+v %v", res, err)
	}
}

func TestInputCancelStopsTyping(t *testing.T) {
	r, f, id := desktopRunner(t)
	var mu sync.Mutex
	var stop []string
	var marker string
	started, killed := make(chan struct{}), make(chan struct{})
	f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if opts.Stdin == nil {
			mu.Lock()
			stop = opts.Cmd
			mu.Unlock()
			close(killed)
			return backend.ExecResult{}, nil
		}
		mu.Lock()
		marker = opts.Env["KNOLL_INPUT"]
		mu.Unlock()
		_, _ = io.WriteString(opts.Stdout, "x:1 y:1\nx:1 y:1\n")
		close(started)
		<-killed // a key sent between the cancel and the kill still counts
		_, _ = io.WriteString(opts.Stdout, "x:1 y:1\n")
		return backend.ExecResult{ExitCode: 143}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	_, err := r.Input(ctx, id, model.InputRequest{Action: model.InputType, Text: "hello world", Typing: &model.TypingOptions{Mode: "fixed", DelayMS: 500}})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "after 3 of 11 keys") {
		t.Fatalf("want canceled after 3 of 11 keys, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stop) != 4 || stop[2] != stopInputScript+"; "+releaseKeysScript || stop[3] != marker || marker == "" {
		t.Fatalf("stop exec %q, marker %q", stop, marker)
	}
}
