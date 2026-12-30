package runner

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// typedExec is one exec of the fake engine and its standard input.
type typedExec struct {
	opts   backend.ExecOptions
	script string
}

// typingDen is a running desktop den in an isolation mode. The execs of the den go to the returned list.
func typingDen(t *testing.T, isolation string) (*Runner, string, *[]typedExec) {
	t.Helper()
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop, Isolation: isolation})
	if err != nil {
		t.Fatal(err)
	}
	if b := waitState(t, r, b.ID, model.StateRunning); b.Isolation != isolation {
		t.Fatalf("isolation %q, want %q", b.Isolation, isolation)
	}
	execs := &[]typedExec{}
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		e := typedExec{opts: opts}
		if opts.Stdin != nil {
			b, _ := io.ReadAll(opts.Stdin)
			e.script = string(b)
		}
		*execs = append(*execs, e)
		return backend.ExecResult{}, nil
	}
	return r, b.ID, execs
}

// scriptTime is the time of a script when each key takes the measured time, without the last key. A "sleep" line counts
// from the start of the key before it.
func scriptTime(t *testing.T, script string, keyCost time.Duration) time.Duration {
	t.Helper()
	var total, last time.Duration
	for line := range strings.Lines(script) {
		line = strings.TrimSpace(line)
		switch s, sleep := strings.CutPrefix(line, "sleep "); {
		case sleep:
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				t.Fatal(err)
			}
			total += max(time.Duration(math.Round(f*1000))*time.Millisecond-last, 0)
		case strings.HasPrefix(line, "key "):
			last = keyCost
			total += last
		case strings.HasPrefix(line, "type "):
			last = keyCost
			total += last
		}
	}
	return total - last
}

func typeReq(text string, o *model.TypingOptions) model.InputRequest {
	return model.InputRequest{Action: model.InputType, Text: text, Typing: o}
}

// keysReq presses "a" n times. The names in more replace the last keys.
func keysReq(n int, o *model.TypingOptions, more ...string) model.InputRequest {
	keys := append(slices.Repeat([]string{"a"}, n-len(more)), more...)
	return model.InputRequest{Action: model.InputKey, Keys: strings.Join(keys, " "), Typing: o}
}

func fixedMS(ms int) *model.TypingOptions {
	return &model.TypingOptions{Mode: model.TypingFixed, DelayMS: ms}
}

func humanMS(minMS, maxMS, pauseMS int) *model.TypingOptions {
	return &model.TypingOptions{Mode: model.TypingHuman, MinMS: minMS, MaxMS: maxMS, PauseMS: &pauseMS}
}

var isolationCosts = map[string]time.Duration{model.RuntimeRunsc: 25 * time.Millisecond, model.RuntimeRunc: 7 * time.Millisecond}

// The exec timeout is 30 s plus 1.5 times the real time, also when a key takes longer than its wait.
func TestInputTimeoutCoversKeyTime(t *testing.T) {
	old := typingRand
	typingRand = seeded
	t.Cleanup(func() { typingRand = old })
	for isolation, cost := range isolationCosts {
		r, id, execs := typingDen(t, isolation)
		for _, tt := range []struct {
			name string
			req  model.InputRequest
		}{
			{"fixed 10", typeReq(strings.Repeat("a", 10000), fixedMS(10))},
			{"fixed 1", typeReq(strings.Repeat("a", 10000), fixedMS(1))},
			{"fixed 10 not ASCII", typeReq(strings.Repeat("ü", 8000), fixedMS(10))},
			{"fixed 10 mixed", typeReq(strings.Repeat("aü\n", 3000), fixedMS(10))},
			{"fixed 10 keys", keysReq(10000, fixedMS(10))},
			{"human 1 to 1", typeReq(strings.Repeat("a", 10000), humanMS(1, 1, 0))},
			{"human 1 to 40 with rare symbols", typeReq(strings.Repeat("ab&. ", 1400), humanMS(1, 40, 20))},
			{"default fixed", typeReq(strings.Repeat("a", 5001), &model.TypingOptions{Mode: "fixed"})},
			{"default human", typeReq(strings.Repeat("aü", 1400), &model.TypingOptions{Mode: "human"})},
		} {
			*execs = nil
			if _, err := r.Input(context.Background(), id, tt.req); err != nil {
				t.Errorf("%s %s: %v", isolation, tt.name, err)
				continue
			}
			e := (*execs)[0]
			script := e.script
			var job typeKeysJob
			if json.Unmarshal([]byte(script), &job) == nil {
				script = job.Parts[0].In
			}
			took := scriptTime(t, script, cost)
			if len(job.Parts) > 0 {
				took += keymapTime + keyCodesKeep
			}
			if want := 30*time.Second + took*3/2; e.opts.Timeout != want || want > 10*time.Minute {
				t.Errorf("%s %s: timeout %s for a real time of %s, want %s", isolation, tt.name, e.opts.Timeout, took, want)
			}
		}
	}
}

// Mode immediate takes each text of 10,000 characters. Its timeout covers the key time.
func TestInputImmediateTimeout(t *testing.T) {
	const n = 10000
	for _, tt := range []struct {
		isolation, name string
		req             model.InputRequest
		took            time.Duration // the lowest time that the timeout must cover with its factor of 1.5
	}{
		{model.RuntimeRunsc, "ASCII", typeReq(strings.Repeat("a", n), nil), n * 25 * time.Millisecond},
		{model.RuntimeRunsc, "not ASCII", typeReq(strings.Repeat("ü", n), nil), n * 25 * time.Millisecond},
		// A new line starts two programs, so it counts as two keys.
		{model.RuntimeRunsc, "lines", typeReq(strings.Repeat("a\n", n/2), nil), n / 2 * (25 + 2*25) * time.Millisecond},
		{model.RuntimeRunsc, "keys", keysReq(n, nil), n * 25 * time.Millisecond},
		{model.RuntimeRunc, "ASCII", typeReq(strings.Repeat("a", n), nil), n * 12 * time.Millisecond},
		{model.RuntimeRunc, "not ASCII", typeReq(strings.Repeat("ü", n), nil), n * 12 * time.Millisecond},
		{model.RuntimeRunc, "lines", typeReq(strings.Repeat("a\n", n/2), nil), n / 2 * (12 + 2*12) * time.Millisecond},
	} {
		r, id, execs := typingDen(t, tt.isolation)
		if _, err := r.Input(context.Background(), id, tt.req); err != nil {
			t.Errorf("%s %s: %v", tt.isolation, tt.name, err)
			continue
		}
		if got := (*execs)[0].opts.Timeout; got < 30*time.Second+tt.took*3/2 || got > 10*time.Minute {
			t.Errorf("%s %s: timeout %s for a real time of %s", tt.isolation, tt.name, got, tt.took)
		}
	}
	// 25001 keys are 5 minutes at 12 ms, and 6m53s at the measured 16.5 ms in gVisor.
	r, id, execs := typingDen(t, model.RuntimeRunsc)
	if _, err := r.Input(context.Background(), id, keysReq(25001, nil)); err != nil || (*execs)[0].opts.Timeout != 10*time.Minute {
		t.Errorf("the longest key sequence: %v", err)
	}
}

// The node refuses an action before the first key when its mean real time is more than 5 minutes. The random waits do not count.
func TestInputTypingLimit(t *testing.T) {
	letters := func(n int) string { return strings.Repeat("a", n) }
	both := []string{model.RuntimeRunsc, model.RuntimeRunc}
	gvisor := both[:1]
	for _, tt := range []struct {
		name       string
		isolations []string
		ok, over   model.InputRequest
	}{
		{"default fixed", both, typeReq(letters(5001), &model.TypingOptions{Mode: "fixed"}), typeReq(letters(5002), &model.TypingOptions{Mode: "fixed"})},
		{"default fixed not ASCII", both, typeReq(strings.Repeat("ü", 4999), &model.TypingOptions{Mode: "fixed"}), typeReq(strings.Repeat("ü", 5000), &model.TypingOptions{Mode: "fixed"})},
		{"default human", both, typeReq(letters(3001), &model.TypingOptions{Mode: "human"}), typeReq(letters(3002), &model.TypingOptions{Mode: "human"})},
		{"default human not ASCII", both, typeReq(strings.Repeat("ü", 3000), &model.TypingOptions{Mode: "human"}), typeReq(strings.Repeat("ü", 3001), &model.TypingOptions{Mode: "human"})},
		// 31 ms a wait and 0.1 s for the keymap: 9674 gaps are 299.994 s.
		{"fixed 31 not ASCII", gvisor, typeReq(strings.Repeat("ü", 9675), fixedMS(31)), typeReq(strings.Repeat("ü", 9676), fixedMS(31))},
		// 25 ms a key: 12000 gaps are exactly 5 minutes.
		{"fixed 10 keys", gvisor, keysReq(12001, fixedMS(10)), keysReq(12002, fixedMS(10))},
		// The mean of max(wait, 25 ms) for 1 to 49 ms is 25 + 300/49 = 31.122 ms, not 25 ms.
		{"human 1 to 49", gvisor, typeReq(letters(9640), humanMS(1, 49, 0)), typeReq(letters(9641), humanMS(1, 49, 0))},
		// A pause counts as a part of the wait: 1 to 50 ms, so the mean is 25.5 + 300/50 = 31.5 ms.
		{"human pauses", gvisor, typeReq(strings.Repeat("-", 9524), humanMS(1, 1, 49)), typeReq(strings.Repeat("-", 9525), humanMS(1, 1, 49))},
		// 100 ms a key and 50 ms before a rare symbol.
		{"letters", both, typeReq(letters(3001), humanMS(100, 100, 0)), typeReq(letters(3000)+"&", humanMS(100, 100, 0))},
		{"common symbol", both, typeReq(letters(3000)+"-", humanMS(100, 100, 0)), typeReq(letters(3001)+"-", humanMS(100, 100, 0))},
		{"rare symbols", both, typeReq(strings.Repeat("&", 2000)+"a", humanMS(100, 100, 0)), typeReq(strings.Repeat("&", 2001), humanMS(100, 100, 0))},
		// The default waits: 2999 gaps of 100 ms, and a mean of 50 ms (20 to 80) before each rare symbol. Two of them are exactly 5 minutes.
		{"default rare symbols", both, typeReq(letters(2998)+"^^", &model.TypingOptions{Mode: "human"}), typeReq(letters(2997)+"^^^", &model.TypingOptions{Mode: "human"})},
		{"keys have no extra wait", both, model.InputRequest{Action: model.InputKey, Keys: strings.Repeat("& ", 3001), Typing: &model.TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100}},
			model.InputRequest{Action: model.InputKey, Keys: strings.Repeat("& ", 3002), Typing: &model.TypingOptions{Mode: "human", MinMS: 100, MaxMS: 100}}},
	} {
		for _, isolation := range tt.isolations {
			r, id, execs := typingDen(t, isolation)
			for range 3 { // other random waits each time
				if _, err := r.Input(context.Background(), id, tt.ok); err != nil {
					t.Errorf("%s %s: at the limit: %v", isolation, tt.name, err)
				}
				*execs = nil
				_, err := r.Input(context.Background(), id, tt.over)
				if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "the limit is 5m0s: split the text or choose a faster mode") {
					t.Errorf("%s %s: over the limit: %v", isolation, tt.name, err)
				}
				if len(*execs) != 0 {
					t.Errorf("%s %s: a refused action ran in the den", isolation, tt.name)
				}
			}
		}
	}
}

// A shorter wait does not help when the keys alone take more than 5 minutes. The refusal says so only then.
func TestInputTypingLimitAdvice(t *testing.T) {
	r, id, _ := typingDen(t, model.RuntimeRunsc)
	const advice = ": split the text or choose a faster mode"
	// The waits alone are below the limit, so the early check takes each of these actions.
	human48 := &model.TypingOptions{Mode: "human", MinMS: 1, MaxMS: 48}
	for _, tt := range []struct {
		name string
		req  model.InputRequest
		end  string
	}{
		{"not ASCII", keysReq(12001, human48, "udiaeresis"), advice},
		{"keys just over the limit", keysReq(12002, human48), advice + "; a key takes up to 25ms in this den, also with a shorter wait"},
		{"keys exactly at the limit", keysReq(12001, human48), advice},
		{"some waits below the key time", typeReq(strings.Repeat("a", 9641), humanMS(1, 49, 0)), advice},
		{"long waits", typeReq(strings.Repeat("&", 250), &model.TypingOptions{Mode: "human", MinMS: 1, MaxMS: 2000}), advice},
		{"rare waits", typeReq(strings.Repeat("&", 2500), humanMS(100, 100, 0)), advice},
	} {
		if _, err := r.Input(context.Background(), id, tt.req); err == nil || !strings.HasSuffix(err.Error(), tt.end) {
			t.Errorf("%s: %v, want the end %q", tt.name, err, tt.end)
		}
	}
}

type maxSource struct{}

func (maxSource) Uint64() uint64 { return math.MaxUint64 }

// The random waits of one run can be almost two times their mean. The timeout has a cap of 10 minutes and still covers them.
func TestInputTimeoutCap(t *testing.T) {
	old := typingRand
	typingRand = func() *rand.Rand { return rand.New(maxSource{}) }
	t.Cleanup(func() { typingRand = old })
	r, id, execs := typingDen(t, model.RuntimeRunsc)
	if _, err := r.Input(context.Background(), id, typeReq(strings.Repeat(".", 85), humanMS(1, 2000, 5000))); err != nil {
		t.Fatal(err)
	}
	took := scriptTime(t, (*execs)[0].script, 25*time.Millisecond)
	if took != 84*7*time.Second {
		t.Fatalf("the longest waits take %s", took)
	}
	if got := (*execs)[0].opts.Timeout; got != 10*time.Minute {
		t.Fatalf("timeout %s for a real time of %s", got, took)
	}
}

// An xdotool that does not end gives the timeout error with the keys sent, and the node stops it.
func TestInputDeadXdotool(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop, Isolation: model.RuntimeRunsc})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	var timeout time.Duration
	stops := 0
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if opts.Stdin == nil {
			stops++
			return backend.ExecResult{}, nil
		}
		timeout = opts.Timeout
		_, _ = io.WriteString(opts.Stdout, "x:1 y:1\nx:1 y:1\nx:1 y:1\n")
		return backend.ExecResult{ExitCode: -1, TimedOut: true}, nil
	}
	_, err = r.Input(context.Background(), b.ID, typeReq(strings.Repeat("a", 10000), fixedMS(10)))
	want := "xdotool timed out after " + timeout.String() + "; keys sent: 3 of 10000"
	if Code(err) != model.ErrUnavailable || !strings.Contains(err.Error(), want) || stops != 1 {
		t.Fatalf("%d stops, %v, want %q", stops, err, want)
	}
	if timeout < 250*time.Second || timeout > 10*time.Minute {
		t.Fatalf("timeout %s", timeout)
	}
}
