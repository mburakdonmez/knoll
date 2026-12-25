package update

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
)

// Command is a program that an update runs: brew, pkexec, sudo, dpkg.
type Command struct {
	Path string
	Args []string
	Env  []string // nil: the environment of this process
}

func (c Command) String() string {
	return strings.Join(append([]string{c.Path}, c.Args...), " ")
}

// Runner runs c with stdin closed and calls line for each line of its output
// (stdout and stderr; a "\r" also ends a line, for progress bars). An exit
// status other than 0 is an error. Tests replace ExecRunner.
type Runner func(ctx context.Context, c Command, line func(string)) error

// ExecRunner runs c as a child process.
func ExecRunner(ctx context.Context, c Command, line func(string)) error {
	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env = c.Env
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw // stdin stays nil: /dev/null
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		sc.Split(splitLines)
		for sc.Scan() {
			if line != nil {
				line(sc.Text())
			}
		}
		io.Copy(io.Discard, pr)
	}()
	err := cmd.Wait()
	pw.Close()
	<-done
	return err
}

// splitLines is bufio.ScanLines that also ends a line at "\r".
func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// tailLines keeps the last lines of an output for an error message.
type tailLines struct {
	mu    sync.Mutex
	max   int
	lines []string
}

func (t *tailLines) add(s string) {
	s = strings.TrimRight(s, " \t")
	if strings.TrimSpace(s) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, s)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
}

func (t *tailLines) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.Join(t.lines, "\n")
}

// errTailLines is how many output lines an error of a command keeps.
const errTailLines = 40

// OutputError is a failed command with the last lines of its output.
type OutputError struct {
	Err    error
	Output string
}

func (e *OutputError) Error() string { return e.Err.Error() + "\n" + e.Output }
func (e *OutputError) Unwrap() error { return e.Err }

// OwnLines marks the line breaks of the text as real ones for the CLI.
func (e *OutputError) OwnLines() {}

// runTail runs c and, when it fails, returns an error with the last lines of its output.
func runTail(ctx context.Context, run Runner, c Command, line func(string)) error {
	tail := &tailLines{max: errTailLines}
	err := run(ctx, c, func(s string) {
		tail.add(s)
		if line != nil {
			line(s)
		}
	})
	if err == nil {
		return nil
	}
	err = fmt.Errorf("%s: %w", c, err)
	if out := tail.String(); out != "" {
		return &OutputError{Err: err, Output: out}
	}
	return err
}

// output runs c and returns its output lines joined by "\n".
func output(ctx context.Context, run Runner, c Command) (string, error) {
	var b strings.Builder
	err := run(ctx, c, func(s string) {
		b.WriteString(s)
		b.WriteByte('\n')
	})
	return strings.TrimSpace(b.String()), err
}
