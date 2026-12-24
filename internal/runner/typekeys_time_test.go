package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The time of the keymap counts in the limit and in the timeout, and the answer for one text is always the same.
func TestTypingTimeOfTheKeymap(t *testing.T) {
	timeout := func(took time.Duration) time.Duration { return 30*time.Second + took*3/2 }
	const wait = 5 * time.Second // for the key codes of an earlier action: in the timeout, not in the limit
	const ms = time.Millisecond
	for _, tt := range []struct {
		name string
		req  model.InputRequest
		took time.Duration
	}{
		{"one part", typeReq("aüa", nil), 100*ms + 3*25*ms},
		{"ten different", typeReq(manyCharacters(10), nil), 100*ms + 10*25*ms},
		{"eleven different", typeReq(manyCharacters(11), nil), 100*ms + 11*29*ms},
		// Two parts of 4 characters: the second use in a part costs only the key.
		{"repeated", typeReq(manyCharacters(12)+"aa", nil), 100*ms + 12*29*ms + 2*25*ms},
		{"all different", typeReq(manyCharacters(2900), nil), 100*ms + 2900*29*ms},
		{"fixed", typeReq("üaü", fixedMS(60)), 100*ms + 2*60*ms},
		{"fixed 1, eleven different", typeReq(manyCharacters(11), fixedMS(1)), 100*ms + 10*29*ms},
		{"names", model.InputRequest{Action: model.InputKey, Keys: "udiaeresis a"}, 100*ms + 2*25*ms},
	} {
		r, id, execs := typingDen(t, model.RuntimeRunsc)
		if _, err := r.Input(context.Background(), id, tt.req); err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if got := (*execs)[0].opts.Timeout; got != timeout(tt.took+wait) {
			t.Errorf("%s: timeout %s, want %s", tt.name, got, timeout(tt.took+wait))
		}
	}

	r, id, execs := typingDen(t, model.RuntimeRunsc)
	var different strings.Builder
	for i := range 10000 {
		different.WriteRune(rune(0x4e00 + i))
	}
	if _, err := r.Input(context.Background(), id, typeReq(different.String(), nil)); err != nil {
		t.Errorf("immediate takes each text of 10,000 characters: %v", err)
	}
	// 29 ms for each of 10,341 gaps is 299.9 s with the 0.1 s of the keymap.
	names := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, " U%04X", 0x4e00+i)
		}
		return b.String()
	}
	if _, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputKey, Keys: names(10342)}); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	*execs = nil
	_, err := r.Input(context.Background(), id, model.InputRequest{Action: model.InputKey, Keys: names(10343)})
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "the limit is 5m0s") || len(*execs) != 0 {
		t.Errorf("over the limit: %v, %d execs", err, len(*execs))
	}
	*execs = nil
	if err := r.typeSecret(context.Background(), id, []byte("ü1"), &model.SecretUseResult{}); err != nil {
		t.Fatal(err)
	}
	if got := (*execs)[0].opts.Timeout; got != timeout(5100*ms+60*ms+wait) {
		t.Errorf("secret: timeout %s", got)
	}
	*execs = nil
	if err := r.typeSecret(context.Background(), id, []byte("u1"), &model.SecretUseResult{}); err != nil || (*execs)[0].opts.Timeout != timeout(60*ms) {
		t.Errorf("ASCII secret: %v, timeout %s", err, (*execs)[0].opts.Timeout)
	}
}

// typeKeysHarness runs the real program with a display that only logs to file descriptor 3.
const typeKeysHarness = `
import json, os, sys
program = {"__name__": "typekeys"}
exec(compile(sys.argv[1], "typekeys.py", "exec"), program)

def log(text):
    os.write(3, (text + "\n").encode())

class Display:
    codes = {code: [0, 0] for code in range(8, 40)}
    rows = []
    def lock(self): pass
    def unlock(self): pass
    def use_xtest_keyboard(self): pass
    def release(self, codes): return []
    def symbols(self): return {code: list(symbols) for code, symbols in self.codes.items()}
    def put(self, code, symbols): self.codes[code] = list(symbols)
    def load_rows(self): return Display.rows
    def save_rows(self, rows): Display.rows = rows
    def symbol_of_name(self, name): return 0
    def character_of(self, symbol): return chr(symbol)
    def cases_of(self, symbol): return [symbol, symbol]

program["Display"] = Display
program["run"] = lambda command, stdin: program["subprocess"].run(command, pass_fds=(3, 4)).returncode
program["free_key_codes"] = lambda display, action, keep, ended: log("free")
program["name_process"] = lambda name: log(name)
os.set_inheritable(3, True)
status = program["type_job"](json.loads(sys.argv[2]))
log("end")
sys.exit(status)
`

// The key codes become free when the program ends, also when a signal ends it. The exec does not wait for that.
func TestTypeKeysCleanerOutlivesTheProgram(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs python3 and fork")
	}
	for _, tt := range []struct {
		name, script string
		wait         bool
		want         string
	}{
		{"end", "exit 0", false, "end,free"},
		{"error", "exit 7", false, "end,free"},
		{"secret", "exit 0", true, "free,end"},
		{"signal", "echo typing >&3; exec cat <&4", false, "typing,free"},
	} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		block, unblock, err := os.Pipe() // the xdotool of the signal case ends when the test closes this
		if err != nil {
			t.Fatal(err)
		}
		job, _ := json.Marshal(typeKeysJob{Wait: tt.wait, Parts: []typeKeysPart{{Text: map[string]string{"é": "éÉ"}, Keys: 1, Names: []string{}, Cmd: []string{"/bin/sh", "-c", tt.script}}}})
		c := exec.Command(python, "-c", typeKeysHarness, typeKeysProgram, string(job))
		c.ExtraFiles = []*os.File{w, block}
		var out bytes.Buffer
		c.Stdout, c.Stderr = &out, &out // Wait returns only when no process has these streams
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Close(), block.Close()
		var got []string
		named := false
		lines := bufio.NewScanner(r)
		for lines.Scan() {
			if lines.Text() == "knoll-keys" { // the cleaner has its name: a stop of the action leaves it
				named = true
				continue
			}
			got = append(got, lines.Text())
			if lines.Text() == "typing" {
				if err := c.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				_ = unblock.Close()
			}
		}
		_ = c.Wait()
		_, _ = r.Close(), unblock.Close()
		if s := strings.Join(got, ","); s != tt.want || !named {
			t.Errorf("%s: %s, want %s\n%s", tt.name, s, tt.want, out.String())
		}
	}
}
