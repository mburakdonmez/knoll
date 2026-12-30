package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// keyDen runs the execs of a desktop den in testdata/fakeden.py: a keymap, xdotool and an app that reads its keys late.
// It has its own clock, so no test waits.
type keyDen struct {
	t      *testing.T
	python string
	f      *fakeBackend

	mu    sync.Mutex
	execs []backend.ExecOptions
	stdin []string
	state json.RawMessage

	keyDenSetup
	keyDenResult
}

type keyDenSetup struct {
	Late    int     `json:"late,omitempty"`    // ms from a key to the moment when the app reads it
	Stopped []int   `json:"stopped,omitempty"` // ms after the start, from and to: the app reads nothing
	Events  [][]any `json:"events,omitempty"`  // [ms after the start, what, argument]
	Python  *bool   `json:"python,omitempty"`
	Display *bool   `json:"display,omitempty"`
}

type keyDenResult struct {
	State  json.RawMessage  `json:"state"`
	Exit   int              `json:"exit"`
	Stdout string           `json:"stdout"`
	Stderr string           `json:"stderr"`
	Typed  []string         `json:"typed"`  // what the app got, one item for each key
	Keymap map[string][]int `json:"keymap"` // the spare key codes in use
	Clock  float64          `json:"clock"`
}

func newKeyDen(t *testing.T, isolation string) (*Runner, string, *keyDen) {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("the CI needs python3")
		}
		t.Skip("needs python3")
	}
	d := &keyDen{t: t, python: python, f: seedImages(newFake())}
	r := newTestRunner(t, tempHome(t), d.f, Config{})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindDesktop, Isolation: isolation})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	d.f.execHook = d.exec
	return r, b.ID, d
}

func (d *keyDen) exec(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	var in []byte
	if opts.Stdin != nil {
		in, _ = io.ReadAll(opts.Stdin)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.execs, d.stdin = append(d.execs, opts), append(d.stdin, string(in))
	d.step(opts.Cmd, string(in), 0)
	if opts.Stdout != nil {
		_, _ = io.WriteString(opts.Stdout, d.keyDenResult.Stdout)
	}
	if opts.Stderr != nil {
		_, _ = io.WriteString(opts.Stderr, d.Stderr)
	}
	return backend.ExecResult{ExitCode: d.Exit}, nil
}

// step runs a command in the den, then lets time go by.
func (d *keyDen) step(cmd []string, stdin string, then time.Duration) {
	req := map[string]any{"cmd": cmd, "stdin": stdin, "then": then.Milliseconds(), "program": typeKeysProgram}
	setup, _ := json.Marshal(d.keyDenSetup)
	_ = json.Unmarshal(setup, &req)
	if d.state != nil {
		req["state"] = d.state
	}
	b, err := json.Marshal(req)
	if err != nil {
		d.t.Fatal(err)
	}
	c := exec.Command(d.python, filepath.Join("testdata", "fakeden.py"))
	var stderr bytes.Buffer
	c.Stdin, c.Stderr = bytes.NewReader(b), &stderr
	out, err := c.Output()
	if err != nil {
		d.t.Errorf("fakeden: %v\n%s", err, stderr.String())
		return
	}
	d.keyDenResult = keyDenResult{}
	if err := json.Unmarshal(out, &d.keyDenResult); err != nil {
		d.t.Errorf("fakeden: %v", err)
	}
	d.state = d.State
}

// after lets time go by and gives the spare key codes in use.
func (d *keyDen) after(wait time.Duration) int {
	d.step([]string{}, "", wait)
	return len(d.Keymap)
}

// isStop reports whether an exec stops an action.
func isStop(cmd []string) bool { return len(cmd) > 2 && strings.HasPrefix(cmd[2], stopInputScript) }

// setKeymap gives key codes other symbols, as from the start.
func (d *keyDen) setKeymap(keymap map[int][]int) {
	d.after(0)
	var state map[string]any
	_ = json.Unmarshal(d.state, &state)
	for code, symbols := range keymap {
		state["keymap"].(map[string]any)[strconv.Itoa(code)] = symbols
		state["changes"] = append(state["changes"].([]any), []any{0, code, symbols})
	}
	d.state, _ = json.Marshal(state)
	d.f.keymap = func() string {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.step([]string{"xmodmap", "-pke"}, "", 0)
		return d.keyDenResult.Stdout
	}
}

// cancel cancels an action after ms of its den. The other actions run as before.
func (d *keyDen) cancel(r *Runner, id string, ms int, req model.InputRequest) error {
	d.t.Helper()
	killed, stopped := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	d.Events = [][]any{{ms, "kill", ""}}
	d.f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if isStop(opts.Cmd) {
			defer close(stopped)
			<-killed
			return d.exec(ctx, opts)
		}
		res, err := d.exec(ctx, opts)
		d.Events = nil
		cancel()
		close(killed)
		<-stopped
		return res, err
	}
	_, err := r.Input(ctx, id, req)
	d.f.execHook = d.exec
	if !errors.Is(err, context.Canceled) {
		d.t.Fatalf("cancel: %v", err)
	}
	return err
}

// down are the key codes whose key is down.
func (d *keyDen) down() []int {
	var state struct{ Down []int }
	_ = json.Unmarshal(d.state, &state)
	return state.Down
}

func (d *keyDen) typed() string { return strings.Join(d.Typed, "") }

const turkish = "çğıöşüÇĞİÖŞÜ"

// manyCharacters has n different characters, more than the keymap can hold.
func manyCharacters(n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteRune(rune(0x4e00 + i*7))
	}
	return b.String()
}

var typingModes = map[string]*model.TypingOptions{
	"immediate": nil, "fixed": {Mode: "fixed"}, "fixed 1": {Mode: "fixed", DelayMS: 1},
	"human": {Mode: "human"}, "human 1": {Mode: "human", MinMS: 1, MaxMS: 1, PauseMS: new(0)},
}
