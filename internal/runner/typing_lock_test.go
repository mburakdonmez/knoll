package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// inputUsers is the number of actions that have the keyboard of a den or wait for it.
func inputUsers(r *Runner, den string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if l := r.inputs[den]; l != nil {
		return l.users
	}
	return 0
}

// heldExecs records the execs of a den by name. hold makes the execs with a name wait for the result.
type heldExecs struct {
	mu   sync.Mutex
	log  []string
	held map[string]chan struct{}
}

func (h *heldExecs) hold(name string) (release func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := make(chan struct{})
	h.held[name] = c
	return func() { close(c) }
}

func (h *heldExecs) exec(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	name := opts.Cmd[len(opts.Cmd)-1]
	switch name {
	case typeKeysProgram:
		in, _ := io.ReadAll(opts.Stdin)
		var job typeKeysJob
		_ = json.Unmarshal(in, &job)
		for character := range job.Parts[0].Text {
			name = character
		}
	case "-":
		in, _ := io.ReadAll(opts.Stdin)
		if text, script := strings.CutPrefix(string(in), "key --clearmodifiers -- "); script {
			name = strings.TrimSpace(text)
		} else if name = string(in); strings.Contains(name, "getmouselocation") {
			name = "secret"
		}
	}
	if isStop(opts.Cmd) {
		name = "stop"
	}
	h.mu.Lock()
	h.log = append(h.log, name)
	c := h.held[name]
	delete(h.held, name)
	h.mu.Unlock()
	if c != nil {
		<-c
	}
	return backend.ExecResult{}, nil
}

func (h *heldExecs) ran() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.log)
}

// The type and key actions of a den run one after the other, also with only ASCII, and the next one starts after the stop
// of a canceled one: the stop releases all keys, also the Shift key of another action. A cancel ends the wait.
func TestTypingActionsRunOneAfterTheOther(t *testing.T) {
	r, f, id := desktopRunner(t)
	h := &heldExecs{held: map[string]chan struct{}{}}
	f.execHook = h.exec
	start := func(req model.InputRequest) (chan error, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := r.Input(ctx, id, req); done <- err }()
		return done, cancel
	}
	// settled waits until n actions run or wait, and fails when other execs ran than want.
	settled := func(n int, want ...string) {
		t.Helper()
		waitFor(t, "the execs "+strings.Join(want, " "), func() bool { return inputUsers(r, id) == n && len(h.ran()) >= len(want) })
		if got := h.ran(); !slices.Equal(got, want) {
			t.Fatalf("execs %q, want %q", got, want)
		}
	}
	releaseA, releaseStop := h.hold("A"), h.hold("stop")
	first, cancelFirst := start(typeReq("A", nil))
	settled(1, "A")
	waits, cancelWaits := start(typeReq("ş", nil))
	settled(2, "A")
	cancelWaits()
	if err := <-waits; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "before the first key") {
		t.Fatalf("a canceled wait: %v", err)
	}
	if _, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputClick, X: 1, Y: 1}); err != nil {
		t.Fatalf("a click does not wait: %v", err)
	}
	second, cancelSecond := start(model.InputRequest{Action: model.InputKey, Keys: "B"})
	defer cancelSecond()
	settled(2, "A", "1")
	cancelFirst()
	settled(2, "A", "1", "stop")
	releaseA()
	settled(2, "A", "1", "stop")
	releaseStop()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	settled(0, "A", "1", "stop", "B")

	// The den goes away during the wait.
	releaseC := h.hold("C")
	first, cancelFirst = start(typeReq("C", nil))
	defer cancelFirst()
	settled(1, "A", "1", "stop", "B", "C")
	second, cancelSecond = start(typeReq("D", nil))
	defer cancelSecond()
	settled(2, "A", "1", "stop", "B", "C")
	if err := r.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	releaseC()
	<-first
	if err := <-second; Code(err) != model.ErrNotFound {
		t.Fatalf("a wait for a deleted den: %v", err)
	}
	settled(0, "A", "1", "stop", "B", "C")
}

// The node asks the relay for a secret when it can type it. So a secret that somebody deletes during the wait is not
// typed. A long wait is an error, before the web UI ends the call.
func TestTypedSecretWaitsBeforeItsValue(t *testing.T) {
	r, res, _, id := useRunner(t, model.KindDesktop)
	h := &heldExecs{held: map[string]chan struct{}{}}
	r.conns[model.EngineDocker].be.(*fakeBackend).execHook = h.exec
	asked := func() int {
		res.mu.Lock()
		defer res.mu.Unlock()
		return len(res.useCalls)
	}
	req := model.SecretUseRequest{Secret: "db", Action: model.SecretUseType}
	release := h.hold("A")
	first := make(chan error, 1)
	go func() { _, err := r.Input(context.Background(), id, typeReq("A", nil)); first <- err }()
	waitFor(t, "the first action", func() bool { return len(h.ran()) == 1 })

	defer func(old time.Duration) { secretTypeWait = old }(secretTypeWait)
	secretTypeWait = time.Millisecond
	_, err := r.UseSecret(useCtx(), id, req)
	if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "did not end in") || !strings.Contains(err.Error(), "not typed") || asked() != 0 {
		t.Fatalf("a long wait: %v, the relay got %d requests", err, asked())
	}
	secretTypeWait = time.Minute
	canceled, cancel := context.WithCancel(useCtx())
	cancel()
	if out, err := r.UseSecret(canceled, id, req); !errors.Is(err, context.Canceled) || asked() != 0 || out.Version != 0 {
		t.Fatalf("a canceled wait: %+v %v, the relay got %d requests", out, err, asked())
	}
	// A file does not wait.
	if _, err := r.UseSecret(useCtx(), id, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}); err != nil || asked() != 1 {
		t.Fatalf("a file: %v", err)
	}

	second := make(chan error, 1)
	go func() { _, err := r.UseSecret(useCtx(), id, req); second <- err }()
	waitFor(t, "the secret waits", func() bool { return inputUsers(r, id) == 2 })
	if asked() != 1 {
		t.Fatal("the node asked for the value before it could type it")
	}
	res.mu.Lock()
	res.useErr = &Error{Code: model.ErrNotFound, Message: "secret db was deleted"}
	res.mu.Unlock()
	release()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; Code(err) != model.ErrNotFound || slices.Contains(h.ran(), "secret") {
		t.Fatalf("a deleted secret: %v, execs %q", err, h.ran())
	}
	res.useErr = nil
	if _, err := r.UseSecret(useCtx(), id, req); err != nil || !slices.Contains(h.ran(), "secret") || inputUsers(r, id) != 0 {
		t.Fatalf("after the wait: %v, execs %q", err, h.ran())
	}
}

// A program in the den can write a secret to its output and end with any code. The error and the log have no text of it.
func TestTypedSecretErrorHasNoTextOfTheDen(t *testing.T) {
	logs := captureLog(t)
	r, f, id := desktopRunner(t)
	for _, secret := range []string{"Pärölş€12ığ", "9876543210", "hunter-two"} {
		for _, exit := range []int{1, exitNoPython, exitUnknownName, exitNoKeymap, exitFewKeyCodes, exitKeymapChanged, 99, exitTimeout, 137} {
			f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
				if isStop(opts.Cmd) {
					return backend.ExecResult{}, nil
				}
				_, _ = io.WriteString(opts.Stderr, "Invalid\n"+secret)
				return backend.ExecResult{ExitCode: exit}, nil
			}
			err := r.typeSecret(context.Background(), id, []byte(secret), &model.SecretUseResult{})
			if err == nil || strings.Contains(err.Error()+logs.String(), secret) {
				t.Errorf("exit %d: %v", exit, err)
			}
		}
	}
	if err := typeKeysError(exitKeymapChanged, "4", 9, true); Code(err) != model.ErrConflict || strings.ContainsAny(err.Error(), "0123456789") {
		t.Errorf("a secret and a changed keymap: %v", err)
	}
	if s := logs.String(); !strings.Contains(s, "input stopped") || strings.Contains(s, "keys=") || strings.Contains(s, "keys_sent=") {
		t.Errorf("log: %s", s)
	}
	for detail, want := range map[string]string{"4": "typed 4 of 9 keys", "": "typed a part of 9 keys", "10": "typed a part of 9 keys", "-1": "typed a part of 9 keys", "ü": "typed a part of 9 keys"} {
		if err := typeKeysError(exitKeymapChanged, "a line\n"+detail, 9, false); !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", detail, err)
		}
	}
}

// An action that ends in the middle for any reason leaves no key down. The code of "timeout" is a timeout.
func TestFailedTypingReleasesItsKeys(t *testing.T) {
	for _, text := range []string{strings.Repeat("ab", 50), strings.Repeat("üş", 50)} {
		for _, tt := range []struct {
			name string
			res  backend.ExecResult
			err  error
			code string
		}{
			{"killed", backend.ExecResult{ExitCode: 143}, nil, model.ErrInternal},
			{"the clock of the den is ahead", backend.ExecResult{ExitCode: 124}, nil, model.ErrUnavailable},
			{"timeout", backend.ExecResult{ExitCode: -1, TimedOut: true}, nil, model.ErrUnavailable},
			{"lost stream", backend.ExecResult{}, errors.New("exec stream: EOF"), model.ErrInternal},
		} {
			r, id, d := newKeyDen(t, model.RuntimeRunc)
			d.Events = [][]any{{2, "kill", ""}}
			d.f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
				res, err := d.exec(ctx, opts)
				if isStop(opts.Cmd) {
					return res, err
				}
				if len(d.down()) != 1 {
					t.Errorf("%s: keys down in the middle: %v", tt.name, d.down())
				}
				return tt.res, tt.err
			}
			_, err := r.Input(context.Background(), id, typeReq(text, nil))
			if Code(err) != tt.code || (tt.code == model.ErrUnavailable) != strings.Contains(err.Error(), "timed out after") {
				t.Errorf("%s: %v", tt.name, err)
			}
			if len(d.down()) != 0 {
				t.Errorf("%s: keys down after it: %v", tt.name, d.down())
			}
		}
	}
}
