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
	"syscall"
	"time"

	"github.com/mburakdonmez/knoll/internal/tty"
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
	sudoEnd   = time.Second            // how long sudo can take to end after ctx, before Knoll says that it waits
	signalGap = 100 * time.Millisecond // how long after sudo the same Ctrl-C can end ctx
)

// runInTerminal runs argv with this terminal. When ctx ends first, it returns ErrQuestionEnded, or ErrEndedAfterSetup
// when argv was successful. It always waits until argv ends: this user cannot end a sudo that runs as root, and such a
// sudo can still ask for the password or do the root step. Then it puts back the state of the terminal, because a sudo
// that a signal ended can leave it without echo.
func runInTerminal(ctx context.Context, argv []string) error {
	terminal, _ := tty.Save(os.Stdin) // nil without a terminal
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	var err error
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
		case <-ended:
		case <-time.After(sudoEnd):
			fmt.Fprintln(os.Stderr, "\nsudo still runs. Knoll waits until it ends.")
			<-ended
		}
	}
	if ctx.Err() == nil {
		return err
	}
	terminal.Restore(true)
	fmt.Fprintln(os.Stderr)
	if cmd.ProcessState.Success() {
		return ErrEndedAfterSetup
	}
	return ErrQuestionEnded
}

type setupFailure struct {
	err *exec.ExitError
	out string
}

func (e *setupFailure) Error() string { return e.err.Error() + ": " + lastLine(e.out) }
func (e *setupFailure) Unwrap() error { return e.err }
