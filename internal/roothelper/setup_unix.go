//go:build !windows

package roothelper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"time"

	"golang.org/x/term"
)

// HostSetupSystem finds the ways to root of this machine. It runs `sudo -n true` (no prompt).
func HostSetupSystem(ctx context.Context) SetupSystem {
	s := SetupSystem{Root: os.Geteuid() == 0, UID: os.Getuid()}
	if u, err := user.Current(); err == nil {
		s.Name = u.Username
	}
	s.Sudo, _ = exec.LookPath(sudoProgram())
	if s.Sudo != "" && !s.Root {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		cmd := exec.CommandContext(ctx, s.Sudo, "-n", "true")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
		s.SudoNoPassword = cmd.Run() == nil
		cancel()
	}
	switch runtime.GOOS {
	case "linux":
		s.Pkexec, _ = exec.LookPath("pkexec")
		s.Graphical = os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
	case "darwin":
		s.GUILogin = guiLogin(ctx, s.UID)
	}
	return s
}

// sudoProgram is KNOLL_SUDO (tests: a fake that never prompts), else sudo.
func sudoProgram() string {
	if p := os.Getenv("KNOLL_SUDO"); p != "" {
		return p
	}
	return "sudo"
}

// guiLogin reports whether launchd has the gui/<uid> domain: the admin dialog shows only there.
func guiLogin(ctx context.Context, uid int) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/launchctl", "print", "gui/"+strconv.Itoa(uid))
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	var ee *exec.ExitError
	if err := cmd.Run(); errors.As(err, &ee) && ee.ExitCode() == 112 { // "Could not find domain"
		return false
	}
	return true
}

// runElevated runs argv; a terminal setup shares this terminal, so that sudo can ask there.
func runElevated(ctx context.Context, way string, argv []string) error {
	if way == SetupTerminal {
		return runInTerminal(ctx, argv)
	}
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		ee.Stderr = out
		return &setupFailure{err: ee, out: string(out)}
	}
	return err
}

const (
	sudoEnd   = time.Second            // how long sudo can take to end after ctx
	signalGap = 100 * time.Millisecond // how long after sudo the same Ctrl-C can end ctx
)

// runInTerminal runs argv with this terminal. When ctx ends first, it puts back the state of the terminal, because a
// killed sudo leaves it without echo, and returns ErrQuestionEnded. It does not wait for a sudo that this user cannot kill.
func runInTerminal(ctx context.Context, argv []string) error {
	fd := int(os.Stdin.Fd())
	before, stateErr := term.GetState(fd)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	err := ErrQuestionEnded
	select {
	case err = <-ended:
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(signalGap):
			}
		}
	case <-ctx.Done():
		select {
		case err = <-ended:
		case <-time.After(sudoEnd):
		}
	}
	if err == nil || ctx.Err() == nil {
		return err
	}
	if stateErr == nil {
		_ = term.Restore(fd, before)
	}
	fmt.Fprintln(os.Stderr)
	return ErrQuestionEnded
}

type setupFailure struct {
	err *exec.ExitError
	out string
}

func (e *setupFailure) Error() string { return e.err.Error() + ": " + lastLine(e.out) }
func (e *setupFailure) Unwrap() error { return e.err }
