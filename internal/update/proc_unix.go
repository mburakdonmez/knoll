//go:build !windows

package update

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// StartDetached starts l in its own session through a short /bin/sh, so l is no child of this process
// and never stays a zombie (alive for ProcessAlive) after an exec restart. l.Env nil keeps this environment.
// pid is the process of l, not of the shell; 0 when the shell does not tell it.
func StartDetached(l Launch) (pid int, err error) {
	if _, err := exec.LookPath(l.Path); err != nil {
		return 0, err // the background start cannot report it
	}
	args := append([]string{"-c", `"$0" "$@" </dev/null >/dev/null 2>&1 & echo $!`, l.Path}, l.Args...)
	cmd := exec.Command("/bin/sh", args...)
	cmd.Env = l.Env
	cmd.SysProcAttr = DetachAttr()
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	pid, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	return pid, nil
}

// DetachAttr is for a child that must not end with this process: its own session.
func DetachAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// hideConsole: only Windows opens a console for a child.
func hideConsole(*exec.Cmd) {}

// WaitPID waits until process pid has exited, at most timeout.
func WaitPID(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !ProcessAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ProcessAlive reports whether process pid runs (a zombie also counts).
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// StopProcess asks process pid to stop (SIGTERM).
func StopProcess(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// KillProcess stops process pid at once (SIGKILL).
func KillProcess(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
