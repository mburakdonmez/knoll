//go:build !windows

package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A detached process runs in another session and is not a child of this process: the end of the app,
// its process group or its terminal does not stop it, and it never stays a zombie of this process.
func TestStartDetachedNewSession(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	got, err := StartDetached(Launch{Path: "/bin/sh", Args: []string{"-c", "echo $$ > " + pidFile + "; sleep 5"}})
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	waitFor(t, "the pid", func() bool {
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 0
	})
	if got != pid {
		t.Fatalf("StartDetached gives process %d, the program is %d", got, pid)
	}
	sid, err := unix.Getsid(pid)
	if err != nil {
		t.Fatal(err)
	}
	own, _ := unix.Getsid(0)
	out, _ := exec.Command("/bin/ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	ppid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if sid == own || ppid == os.Getpid() || ppid == 0 {
		t.Fatalf("process %d: session %d (this one %d), parent %d (this one %d)", pid, sid, own, ppid, os.Getpid())
	}
	KillProcess(pid)
	if !WaitPID(pid, 5*time.Second) {
		t.Fatal("the process stays after the kill (a zombie of this process?)")
	}
	if _, err := StartDetached(Launch{Path: "/no/such/program"}); err == nil {
		t.Fatal("no error for a missing program")
	}
}
