package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// timeoutGrace is how long after the in-container timeout the stream is cut.
const timeoutGrace = 5 * time.Second

// timeoutScript runs "$@" under coreutils timeout when the image has it, so the
// process really dies. Without it the stream is cut and the process may linger.
const timeoutScript = `if command -v timeout >/dev/null 2>&1; then exec timeout -k 2 "$0" "$@"; fi; exec "$@"`

func (b *Backend) Exec(ctx context.Context, id string, opts backend.ExecOptions) (backend.ExecResult, error) {
	if len(opts.Cmd) == 0 {
		return backend.ExecResult{}, errors.New("exec: empty command")
	}
	cmd := opts.Cmd
	if opts.Timeout > 0 {
		secs := int((opts.Timeout + time.Second - 1) / time.Second)
		cmd = append([]string{"/bin/sh", "-c", timeoutScript, strconv.Itoa(secs)}, opts.Cmd...)
	}
	cr, err := b.cli.ExecCreate(ctx, id, client.ExecCreateOptions{
		User:         opts.User,
		WorkingDir:   opts.Workdir,
		Env:          envList(opts.Env),
		Cmd:          cmd,
		AttachStdin:  opts.Stdin != nil,
		AttachStdout: true,
		AttachStderr: true,
	})
	if err != nil {
		return backend.ExecResult{}, mapErr(err)
	}
	att, err := b.cli.ExecAttach(ctx, cr.ID, client.ExecAttachOptions{})
	if err != nil {
		return backend.ExecResult{}, mapErr(err)
	}
	defer att.Close()

	start := time.Now()
	stdout, stderr := opts.Stdout, opts.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	stdinErr := make(chan error, 1)
	if opts.Stdin != nil {
		go func() {
			_, err := io.Copy(att.Conn, opts.Stdin)
			if cerr := att.CloseWrite(); err == nil {
				err = cerr
			}
			stdinErr <- err
		}()
	} else {
		stdinErr <- nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := stdcopy.StdCopy(stdout, stderr, att.Reader)
		done <- err
	}()

	var deadline <-chan time.Time
	if opts.Timeout > 0 {
		t := time.NewTimer(opts.Timeout + timeoutGrace)
		defer t.Stop()
		deadline = t.C
	}
	var res backend.ExecResult
	select {
	case err := <-done:
		if err != nil && ctx.Err() == nil {
			return res, fmt.Errorf("exec stream: %w", err)
		}
	case <-deadline:
		att.Close()
		<-done
		res.TimedOut = true
		res.ExitCode = -1
		return res, nil
	case <-ctx.Done():
		att.Close()
		<-done
		return res, ctx.Err()
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if opts.Stdin != nil {
		select {
		case err := <-stdinErr:
			if err != nil && !isClosedConnErr(err) {
				return res, fmt.Errorf("exec stdin: %w", err)
			}
		default:
		}
	}
	code, err := b.execExitCode(ctx, cr.ID)
	if err != nil {
		return res, err
	}
	res.ExitCode = code
	if opts.Timeout > 0 && (code == 124 || code == 137) && time.Since(start) >= opts.Timeout {
		res.TimedOut = true
	}
	return res, nil
}

// execExitCode waits briefly for the engine to record the exit of an exec
// whose output stream already ended.
func (b *Backend) execExitCode(ctx context.Context, execID string) (int, error) {
	for i := 0; ; i++ {
		ins, err := b.cli.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err != nil {
			return 0, mapErr(err)
		}
		if !ins.Running {
			return ins.ExitCode, nil
		}
		if i >= 50 {
			return 0, errors.New("exec: process still running after its output closed")
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func isClosedConnErr(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) || strings.Contains(err.Error(), "use of closed network connection") ||
		strings.Contains(err.Error(), "broken pipe")
}
