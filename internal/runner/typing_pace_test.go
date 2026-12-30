package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The fake dens get a script at once, with its waits. realPace is for the tests of the time.
func init() {
	pace = func(_ context.Context, stdin io.Writer, script string, _ <-chan struct{}) {
		_, _ = io.WriteString(stdin, script)
	}
}

func realPace(t *testing.T) {
	old := pace
	pace = paceKeys
	t.Cleanup(func() { pace = old })
}

// quickXdotool is an "xdotool -" that needs no time for a key, except for the key number slow. It gives the start and the
// end of each key.
func quickXdotool(opts backend.ExecOptions, slow int, slowTime time.Duration) (starts, ends []time.Time) {
	for in := bufio.NewScanner(opts.Stdin); in.Scan(); {
		word, rest, _ := strings.Cut(in.Text(), " ")
		switch word {
		case "sleep":
			wait, _ := time.ParseDuration(rest + "s")
			time.Sleep(wait)
		case "key", "type":
			starts = append(starts, time.Now())
			if len(starts) == slow {
				time.Sleep(slowTime)
			}
			ends = append(ends, time.Now())
		case "getmouselocation":
			_, _ = io.WriteString(opts.Stdout, "x:1 y:1 screen:0 window:1\n")
		}
	}
	return starts, ends
}

// A key can take no time at all. The time between two keys is still the selected wait.
func TestTypingWaitsWhenAKeyIsFast(t *testing.T) {
	realPace(t)
	const n = 20
	for isolation := range isolationCosts {
		r, id, _ := typingDen(t, isolation)
		f := r.conns[model.EngineDocker].be.(*fakeBackend)
		var starts []time.Time
		f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
			starts, _ = quickXdotool(opts, 0, 0)
			return backend.ExecResult{}, nil
		}
		for name, tt := range map[string]struct {
			req  model.InputRequest
			wait time.Duration
		}{
			"fixed 10":       {typeReq(strings.Repeat("a", n), fixedMS(10)), 10 * time.Millisecond},
			"fixed 30":       {typeReq(strings.Repeat("a", n), fixedMS(30)), 30 * time.Millisecond},
			"human 10 to 10": {typeReq(strings.Repeat("a", n), humanMS(10, 10, 0)), 10 * time.Millisecond},
			"keys":           {keysReq(n, fixedMS(10)), 10 * time.Millisecond},
		} {
			res, err := r.Input(context.Background(), id, tt.req)
			if err != nil || len(starts) != n || res.Keys != n {
				t.Fatalf("%s %s: %v, %d keys", isolation, name, err, len(starts))
			}
			if took, want := starts[n-1].Sub(starts[0]), (n-1)*tt.wait; took < want {
				t.Errorf("%s %s: %d keys in %s, want %s or more", isolation, name, n, took, want)
			}
		}
	}
}

// The keys that wait behind a slow key do not come together after it.
func TestTypingWaitsAfterASlowKey(t *testing.T) {
	realPace(t)
	r, f, id := desktopRunner(t)
	var starts, ends []time.Time
	f.execHook = func(_ context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		starts, ends = quickXdotool(opts, 5, 100*time.Millisecond)
		return backend.ExecResult{}, nil
	}
	if _, err := r.Input(context.Background(), id, typeReq("abcdefghij", fixedMS(20))); err != nil || len(starts) != 10 {
		t.Fatalf("%v, %d keys", err, len(starts))
	}
	if gap := starts[6].Sub(ends[4]); gap < 20*time.Millisecond {
		t.Errorf("two keys came %s after the slow one", gap)
	}
}

// typekeys.py has the script of a part in its job, and it keeps the same waits.
func TestTypeKeysWaitsWhenAKeyIsFast(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3")
	}
	dir := t.TempDir()
	log, fake := filepath.Join(dir, "log"), filepath.Join(dir, "xdotool.py")
	if err := os.WriteFile(fake, []byte(`import sys, time
for line in sys.stdin:
    word, _, rest = line.strip().partition(" ")
    if word == "sleep":
        time.sleep(float(rest))
    elif word == "getmouselocation":
        print("x:1 y:1", flush=True)
    elif rest.endswith("Escape"):
        sys.exit(3)
    else:
        open(sys.argv[1], "a").write("%f\n" % time.monotonic())
`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(script string) (string, error) {
		in, _ := json.Marshal([]any{[]string{python, fake, log}, script})
		c := exec.Command(python, "-c", `import json, sys
program = {"__name__": "typekeys"}
exec(compile(sys.argv[1], "typekeys.py", "exec"), program)
sys.exit(program["run"](*json.loads(sys.argv[2])))`, typeKeysProgram, string(in))
		c.Stderr = os.Stderr
		out, err := c.Output()
		return string(out), err
	}
	const n = 20
	script, _, _, err := scriptOf(typeReq(strings.Repeat("ü", n), fixedMS(10)), *fixedMS(10), keyCostRunsc, seeded())
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(script)
	if err != nil || strings.Count(out, "\n") != n {
		t.Fatalf("%v, output %q", err, out)
	}
	b, _ := os.ReadFile(log)
	times := strings.Fields(string(b))
	first, _ := strconv.ParseFloat(times[0], 64)
	last, _ := strconv.ParseFloat(times[len(times)-1], 64)
	if len(times) != n || last-first < (n-1)*0.010 {
		t.Errorf("%d keys in %.3f s, want 0.190 s or more", len(times), last-first)
	}
	// An xdotool that ends gives its exit code.
	_, err = run("key a\ngetmouselocation\nkey Escape\ngetmouselocation\nkey a\ngetmouselocation\n")
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 3 {
		t.Errorf("a failed xdotool: %v", err)
	}
}
