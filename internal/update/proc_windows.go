package update

import (
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// detachFlags start a process without a console, in its own process group: the
// process does not end when this process or its console ends. StartDetached also
// asks to leave the job object of this process (CREATE_BREAKAWAY_FROM_JOB).
const detachFlags = windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP

// DetachAttr is for a child that must not end with this process: no console window, and its own process group.
func DetachAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: detachFlags, HideWindow: true}
}

// StartDetached starts l without a console window, in its own process group, and
// does not wait for it. l.Env nil keeps the environment of this process. pid is the process of l.
func StartDetached(l Launch) (pid int, err error) {
	start := func(flags uint32) (int, error) {
		cmd := exec.Command(l.Path, l.Args...)
		cmd.Env = l.Env
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
		if err := cmd.Start(); err != nil {
			return 0, err
		}
		pid := cmd.Process.Pid // Release clears it
		return pid, cmd.Process.Release()
	}
	// A job object without JOB_OBJECT_LIMIT_BREAKAWAY_OK refuses the breakaway: start inside it then.
	if pid, err := start(detachFlags | windows.CREATE_BREAKAWAY_FROM_JOB); err == nil {
		return pid, nil
	}
	return start(detachFlags)
}

// hideConsole starts cmd without a console window (the desktop app has none).
func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
}

// WaitPID waits until process pid has exited, at most timeout.
func WaitPID(pid int, timeout time.Duration) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return true // gone already
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, uint32(timeout/time.Millisecond))
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// ProcessAlive reports whether process pid runs.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

// StopProcess ends process pid: Windows has no SIGTERM for a process without a console.
func StopProcess(pid int) error { return KillProcess(pid) }

// KillProcess ends process pid at once.
func KillProcess(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}
