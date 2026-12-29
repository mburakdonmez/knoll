//go:build linux

package docker

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRelaysReapChildren runs the relay programs on this host under the test as a subreaper: a child that a relay leaves
// behind becomes a child of the test, as it becomes a child of PID 1 in a den.
func TestRelaysReapChildren(t *testing.T) {
	const prSetChildSubreaper = 36
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0); e != 0 {
		t.Skipf("subreaper: %v", e)
	}
	defer func() { _, _, _ = syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 0, 0) }()
	tcp := lineEcho(t, "tcp", "127.0.0.1:0")
	unix := lineEcho(t, "unix", filepath.Join(t.TempDir(), "echo.sock"))
	port := strconv.Itoa(tcp.Addr().(*net.TCPAddr).Port)
	for _, tc := range []struct {
		name  string
		progs []string
		cmd   []string
	}{
		{"forward-perl", []string{"perl"}, []string{forwardScript, "sh", port, forwardPerl, forwardPython}},
		{"forward-bash", []string{"bash", "cat"}, []string{forwardScript, "sh", port, forwardPerl, forwardPython}},
		{"unix-perl", []string{"perl"}, []string{forwardUnixScript, "sh", unix.Addr().String(), forwardUnixPerl, forwardUnixPython}},
	} {
		for _, kill := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/kill=%v", tc.name, kill), func(t *testing.T) {
				cmd, stdin, stdout, status := startScript(t, tc.progs, "knoll-fwd ", tc.cmd)
				pid, _ := strings.CutPrefix(status, "ok ")
				if _, err := io.WriteString(stdin, "hello\n"); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, 6)
				if _, err := io.ReadFull(stdout, got); err != nil || string(got) != "hello\n" {
					t.Fatalf("echo %q: %v", got, err)
				}
				if kill { // the node closed first: Close runs forwardKill
					if out, err := exec.Command("/bin/sh", "-c", forwardKill, "sh", pid).CombinedOutput(); err != nil {
						t.Fatalf("forwardKill: %v %s", err, out)
					}
				}
				stdin.Close()
				_, _ = io.Copy(io.Discard, stdout)
				_ = cmd.Wait()
				checkNoChildren(t)
			})
		}
	}
	for _, prog := range []string{"perl", "python3"} {
		t.Run("listen-"+prog, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			lport := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
			l.Close()
			id := "reap_" + prog + "_" + strconv.Itoa(os.Getpid())
			cmd, stdin, stdout, status := startScript(t, []string{prog}, "knoll-lsn ",
				[]string{listenScript, "sh", "127.0.0.1", lport, "tcp", "/run/knoll-lsn/" + id, listenPerl, listenPython})
			f := strings.Fields(status)
			if len(f) != 3 || f[0] != "ok" {
				t.Fatalf("status %q", status)
			}
			lines := bufio.NewReader(stdout)
			// Two connections stay open through their handoff while the listener ends.
			for range 2 {
				c, err := net.Dial("tcp", "127.0.0.1:"+lport)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				line, err := lines.ReadString('\n')
				a := strings.Fields(line)
				if err != nil || len(a) != 4 {
					t.Fatalf("accept line %q: %v", line, err)
				}
				k, err := net.Dial("unix", f[2]+"/"+a[1])
				if err != nil {
					t.Fatal(err)
				}
				defer k.Close()
				if _, err := io.WriteString(c, "hello\n"); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, 6)
				if _, err := io.ReadFull(k, got); err != nil || string(got) != "hello\n" {
					t.Fatalf("handoff %q: %v", got, err)
				}
			}
			stdin.Close()
			_ = cmd.Wait()
			checkNoChildren(t)
		})
	}
}

// lineEcho serves connections that echo one line and close.
func lineEcho(t *testing.T, network, addr string) net.Listener {
	t.Helper()
	l, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if line, err := bufio.NewReader(c).ReadString('\n'); err == nil {
					_, _ = io.WriteString(c, line)
				}
			}()
		}
	}()
	return l
}

// startScript runs /bin/sh -c args with only progs on PATH, in its own process group like a docker exec, and returns
// its status line without prefix.
func startScript(t *testing.T, progs []string, prefix string, args []string) (*exec.Cmd, io.WriteCloser, io.Reader, string) {
	t.Helper()
	bin := t.TempDir()
	for _, p := range progs {
		full, err := exec.LookPath(p)
		if err != nil {
			t.Skipf("%s is not installed", p)
		}
		if err := os.Symlink(full, filepath.Join(bin, p)); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("/bin/sh", append([]string{"-c"}, args...)...)
	cmd.Env = []string{"PATH=" + bin}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	r := bufio.NewReader(stderr)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("status line: %v", err)
		}
		if s, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			go func() { _, _ = io.Copy(io.Discard, r) }()
			return cmd, stdin, stdout, s
		}
	}
}

// checkNoChildren fails when the test has a child left: a relay process that its relay did not wait for.
// It kills and reaps them for the next case.
func checkNoChildren(t *testing.T) {
	t.Helper()
	var left []int
	deadline := time.Now().Add(2 * time.Second)
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if errors.Is(err, syscall.ECHILD) {
			break
		}
		if pid > 0 {
			left = append(left, pid)
			continue
		}
		if time.Now().After(deadline) {
			for _, p := range children() {
				left = append(left, p)
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
			deadline = time.Now().Add(2 * time.Second)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(left) > 0 {
		t.Errorf("the relay left %d processes behind: %v", len(left), left)
	}
}

// children lists the child processes of the test.
func children() []int {
	var pids []int
	tasks, _ := filepath.Glob("/proc/self/task/*/children")
	for _, f := range tasks {
		b, _ := os.ReadFile(f)
		for _, s := range strings.Fields(string(b)) {
			if p, err := strconv.Atoi(s); err == nil {
				pids = append(pids, p)
			}
		}
	}
	return pids
}
