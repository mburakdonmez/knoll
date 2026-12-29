package docker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// localEngine is a termEngine that runs each exec on this machine, in its own session, with home as its folder. As Docker
// does, it reads the output of a program also when the client is gone, and it keeps the shell of a TTY that lost its client.
func localEngine(t *testing.T, home string) *termEngine {
	t.Helper()
	var mu sync.Mutex
	masters := map[string]*os.File{}
	var runs sync.WaitGroup
	t.Cleanup(func() { // no process stays for the next test
		done := make(chan struct{})
		go func() { runs.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("an exec still runs after the test")
		}
	})
	e := newTermEngine(t, "Ubuntu", func(x *termExec, c net.Conn, in io.Reader) int {
		runs.Add(1)
		defer runs.Done()
		cmd := exec.Command(x.Cmd[0], x.Cmd[1:]...)
		cmd.Dir, cmd.Env = home, append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, x.Env...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		var out sync.WaitGroup
		if x.Tty {
			master, slave, err := openTestPTY()
			if err != nil {
				t.Error(err)
				return 126
			}
			defer master.Close()
			_ = unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(x.ConsoleSize[0]), Col: uint16(x.ConsoleSize[1])})
			mu.Lock()
			masters[x.ID] = master
			mu.Unlock()
			cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
			cmd.SysProcAttr.Setctty = true
			err = cmd.Start()
			slave.Close()
			if err != nil {
				t.Error(err)
				return 126
			}
			go func() { _, _ = io.Copy(master, in) }()
			out.Go(func() { drainTo(master, func(b []byte) { _, _ = c.Write(b) }) })
		} else {
			stdin, _ := cmd.StdinPipe()
			stdout, _ := cmd.StdoutPipe()
			stderr, _ := cmd.StderrPipe()
			if err := cmd.Start(); err != nil {
				t.Error(err)
				return 126
			}
			go func() { _, _ = io.Copy(stdin, in); stdin.Close() }()
			var wmu sync.Mutex
			for stream, r := range map[byte]io.Reader{1: stdout, 2: stderr} {
				out.Go(func() {
					drainTo(r, func(b []byte) {
						wmu.Lock()
						defer wmu.Unlock()
						_, _ = io.WriteString(c, termFrame(stream, string(b)))
					})
				})
			}
		}
		out.Wait()
		_ = cmd.Wait()
		return cmd.ProcessState.ExitCode()
	})
	e.size = func(id, rows, cols string) {
		h, _ := strconv.Atoi(rows)
		w, _ := strconv.Atoi(cols)
		mu.Lock()
		defer mu.Unlock()
		_ = unix.IoctlSetWinsize(int(masters[id].Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(h), Col: uint16(w)})
	}
	return e
}

func drainTo(r io.Reader, f func([]byte)) {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			f(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func openTestPTY() (master, slave *os.File, err error) {
	if master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0); err != nil {
		return nil, nil, err
	}
	if err = unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err == nil {
		var n int
		if n, err = unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN); err == nil {
			slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|unix.O_NOCTTY, 0)
		}
	}
	if err != nil {
		master.Close()
	}
	return master, slave, err
}

func needScript(t *testing.T) {
	t.Helper()
	out, _ := exec.Command("script", "--version").Output()
	if !strings.Contains(string(out), "util-linux") {
		t.Skip("script of util-linux is not installed")
	}
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("bash is not installed")
	}
}

// testTerm collects the output of a terminal.
type testTerm struct {
	backend.PTY
	t      *testing.T
	home   string
	shell  int // process ids
	script int // 0 for an engine TTY

	mu   sync.Mutex
	out  bytes.Buffer
	done chan error // the error that ended the output
}

// openTerm opens a terminal. replace has pairs of an old and a new text for the scripts of its execs.
func openTerm(t *testing.T, gvisor bool, replace ...string) *testTerm {
	t.Helper()
	needScript(t)
	home := t.TempDir()
	for name, text := range map[string]string{".bash_profile": "PS1='$ ' IGNOREEOF=100\n", ".inputrc": "set enable-bracketed-paste off\n"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := localEngine(t, home)
	run, edit := e.run, strings.NewReplacer(replace...)
	e.run = func(x *termExec, c net.Conn, in io.Reader) int {
		x.Cmd = slices.Clone(x.Cmd)
		for i := range x.Cmd {
			x.Cmd[i] = edit.Replace(x.Cmd[i])
		}
		return run(x, c, in)
	}
	p, err := e.PTY(t.Context(), "c1", backend.PTYOptions{GVisor: gvisor, Cols: 101, Rows: 31, Env: map[string]string{"TERM": "xterm-256color"}})
	if err != nil {
		t.Fatal(err)
	}
	x := &testTerm{PTY: p, t: t, home: home, done: make(chan error, 1)}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := p.Read(buf)
			x.mu.Lock()
			x.out.Write(buf[:n])
			x.mu.Unlock()
			if err != nil {
				x.done <- err
				return
			}
		}
	}()
	t.Cleanup(func() { p.Close() })
	m := x.expect("echo pids $$ $PPID\r", `\npids (\d+) (\d+)`)
	x.shell, _ = strconv.Atoi(m[1])
	if gvisor {
		x.script, _ = strconv.Atoi(m[2])
	}
	return x
}

func (x *testTerm) send(s string) {
	x.t.Helper()
	if _, err := io.WriteString(x, s); err != nil {
		x.t.Fatal(err)
	}
}

// expect sends s and waits for new output that matches re.
func (x *testTerm) expect(s, re string) []string {
	x.t.Helper()
	from := len(x.output())
	x.send(s)
	return x.await(from, re)
}

// await waits for output after the first from bytes that matches re.
func (x *testTerm) await(from int, re string) []string {
	x.t.Helper()
	r := regexp.MustCompile(re)
	var m []string
	x.wait(func() bool {
		m = r.FindStringSubmatch(x.output()[from:])
		return m != nil
	}, func() string { return fmt.Sprintf("no %q in %.2000q", re, x.output()[from:]) })
	return m
}

func (x *testTerm) output() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.out.String()
}

func (x *testTerm) wait(ok func() bool, why func() string) {
	x.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			x.t.Fatal(why())
		}
	}
}

func (x *testTerm) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(x.home, name))
	return string(b)
}

func eachTerminal(t *testing.T, f func(t *testing.T, gvisor bool)) {
	t.Run("script", func(t *testing.T) { f(t, true) })
	t.Run("engine", func(t *testing.T) { f(t, false) })
}

func TestTerminalBehavior(t *testing.T) {
	eachTerminal(t, func(t *testing.T, gvisor bool) {
		x := openTerm(t, gvisor)
		x.expect("stty size; tty; echo $TERM\r", `31 101\r\n/dev/pts/\d+\r\nxterm-256color\r\n`)
		if out := x.output(); strings.Contains(out, "knoll-pty") || strings.Contains(out, "no job control") {
			t.Errorf("start: %q", out)
		}
		x.expect("stty -a\r", `[^-]icanon iexten echo echoe`)

		x.expect("bash -c 'trap \"stty size; exit\" WINCH; echo re''ady; while :; do sleep 0.05; done'\r", `\nready`)
		from := len(x.output())
		for i := range 20 {
			if err := x.Resize(t.Context(), 60+i, 20+i); err != nil {
				t.Fatal(err)
			}
		}
		x.await(from, `\d+ \d+\r\n[^$]*\$ `)
		x.wait(func() bool { return x.expect("stty size\r", `\n(\d+ \d+)\r`)[1] == "39 79" }, func() string { return "the last size did not win" })

		// Ctrl-C, Ctrl-Z with fg, a character in two parts, Ctrl-D.
		x.expect("cat\r", `cat\r\n`)
		x.expect("one\r", `one\r\none\r\n`)
		x.expect("\x03", `\r\n\$ `)
		// Each answer of cat proves that it reads: a key that comes before that can be too early for the kernel of gVisor.
		x.expect("cat\r", `cat\r\n`)
		x.expect("two\r", `two\r\ntwo\r\n`)
		x.expect("\x1a", `Stopped[^$]*\$ `)
		x.expect("fg\r", `\ncat\r\n`)
		x.send("caf\xc3")
		x.expect("\xa9\r", `\r\ncafé\r\n`)
		from = len(x.output())
		for try := 0; !strings.HasSuffix(x.output()[from:], "$ "); try++ { // IGNOREEOF: one too many does not end bash
			if try == 20 {
				t.Fatalf("Ctrl-D does not end cat: %q", x.output()[from:])
			}
			x.send("\x04")
			for i := 0; i < 50 && !strings.HasSuffix(x.output()[from:], "$ "); i++ {
				time.Sleep(10 * time.Millisecond)
			}
		}

		from = len(x.output())
		x.send("exit 3\r")
		select {
		case err := <-x.done:
			if err != io.EOF {
				t.Fatalf("the output ended with %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("the terminal stays open after the exit of its shell: shell runs %v, script runs %v, output %.2000q",
				running(x.shell), x.script != 0 && running(x.script), x.output()[from:])
		}
	})
}

// A paste of 1 MiB arrives complete, also in a program that writes more than it reads.
func TestTerminalLargePaste(t *testing.T) {
	var text strings.Builder
	for i := 0; text.Len() < 1<<20; i++ {
		fmt.Fprintf(&text, "%07d %s\n", i, strings.Repeat("é", 28))
	}
	want := text.String()
	x := openTerm(t, true)
	x.expect(fmt.Sprintf("bash -c 'echo u''p; exec head -c %d > big'; echo do''ne\r", len(want)), `\nup\r\n`)
	x.expect(strings.ReplaceAll(want, "\n", "\r"), `\ndone\r\n`)
	if got := x.file("big"); got != want {
		t.Fatalf("head got %d bytes, want %d", len(got), len(want))
	}
	x.expect(fmt.Sprintf("stty raw -echo; echo re''ady; head -c %d | tee raw | cat -A; stty sane; echo do''ne\r", len(want)), `\nready`)
	x.expect(want, `done\r\n`)
	if got := x.file("raw"); got != want {
		t.Fatalf("tee got %d bytes, want %d", len(got), len(want))
	}
}

// frontField is the part of ptyHangup that takes the group in front from field 8 of the stat of the shell.
const frontField = "g=$6"

func running(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	return !strings.HasPrefix(s[strings.LastIndexByte(s, ')')+1:], " Z")
}

// Close ends the shell, script and the programs of the terminal, as a closed terminal window does. A program that left
// the terminal stays. In the cases with "no group", field 8 of the stat of the shell is 0, as in some releases of gVisor.
func TestTerminalCloseEndsTheShell(t *testing.T) {
	if strings.Count(ptyHangup, frontField) != 1 {
		t.Fatalf("the script has no %q", frontField)
	}
	eachTerminal(t, func(t *testing.T, gvisor bool) {
		const front = "bash -c 'echo front $$; exec %s'\r"
		for _, tc := range []struct{ name, send, then string }{
			// /bin/sh is dash in Ubuntu: it gives no hangup to its jobs. The first program of a pipe leads its group.
			{name: "sh, program in front", send: fmt.Sprintf(front, "sleep 600")},
			{name: "sh, end of a pipe in front", send: "true | " + fmt.Sprintf(front, "sleep 600")},
			{name: "sh, no group, program in front", send: fmt.Sprintf(front, "sleep 600")},
			{name: "sh, no group, end of a pipe in front", send: "true | " + fmt.Sprintf(front, "sleep 600")},
			{name: "sh, no group, idle"},
			{name: "no group, program in front", send: fmt.Sprintf(front, "sleep 600")},
			{name: "idle"},
			{name: "program in front", send: fmt.Sprintf(front, "sleep 600")},
			{name: "a lot of output", send: fmt.Sprintf(front, "yes")},
			{name: "input that nobody reads", send: fmt.Sprintf(front, "sleep 600"), then: strings.Repeat("0123456789\r", 100)},
			{name: "shell without hangup", send: "trap '' HUP; echo front 0\r"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sh, noGroup := strings.HasPrefix(tc.name, "sh,"), strings.Contains(tc.name, "no group")
				var replace []string
				if noGroup {
					replace = []string{frontField, "g=0"}
				}
				x := openTerm(t, gvisor, replace...)
				m := x.expect("sleep 600 & a=$!; nohup sleep 600 >/dev/null 2>&1 & b=$!; sleep 600 & disown $!; echo jobs $a $b $!\r", `\njobs (\d+) (\d+) (\d+)`)
				x.send("setsid sh -c 'echo $$ > sid; exec sleep 600' </dev/null >/dev/null 2>&1 &\r")
				x.wait(func() bool { return strings.HasSuffix(x.file("sid"), "\n") }, func() string { return "setsid did not start" })
				number := func(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }
				back, disowned, stay, front := number(m[1]), number(m[3]), []int{number(m[2]), number(x.file("sid"))}, 0
				t.Cleanup(func() {
					for _, pid := range append(stay, back, disowned) {
						if running(pid) {
							_ = syscall.Kill(pid, syscall.SIGKILL)
						}
					}
				})
				if sh {
					x.expect("exec /bin/sh -i\r", `\n[$#] $`)
				}
				if tc.send != "" {
					front = number(x.expect(tc.send, `\nfront (\d+)`)[1])
					x.send(tc.then)
				}
				if err := x.Close(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-x.done:
				case <-time.After(20 * time.Second):
					t.Fatal("Read waits after Close")
				}
				end := map[string]int{"shell": x.shell, "script": x.script, "program in front": front}
				if tc.name != "shell without hangup" && (!sh || noGroup) { // bash gives the hangup to its jobs, dash does not
					end["background job"] = back
				}
				names := []string{"nohup", "setsid"}
				if sh && noGroup { // dash does not know what bash disowned before
					end["disowned job"] = disowned
				} else {
					stay, names = append(stay, disowned), append(names, "disown")
				}
				left := func() (l []string) {
					for name, pid := range end {
						if pid != 0 && running(pid) {
							l = append(l, name)
						}
					}
					return l
				}
				x.wait(func() bool { return left() == nil }, func() string { return fmt.Sprintf("still runs: %q", left()) })
				for i, name := range names {
					if !running(stay[i]) {
						t.Errorf("%s: the program ended with the terminal", name)
					}
				}
			})
		}
	})
}

// An old script can ignore SIGTERM: it gets SIGKILL. A shell without a terminal has no program in front, so nothing else
// in its group gets a signal.
func TestTerminalHangupKills(t *testing.T) {
	start := func(script string) (pid, child string) {
		t.Helper()
		cmd := exec.Command("/bin/bash", "-c", script)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Skip(err)
		}
		done := make(chan struct{})
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
		child, _ = bufio.NewReader(out).ReadString('\n')
		go func() { _ = cmd.Wait(); close(done) }()
		return strconv.Itoa(cmd.Process.Pid), strings.TrimSpace(child)
	}
	shell, other := start("sleep 600 >/dev/null & echo $!; wait")
	script, _ := start("trap '' TERM HUP; echo ready; while :; do sleep 0.1; done")
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	defer func() { _ = syscall.Kill(number(other), syscall.SIGKILL) }()
	startOf := func(pid string) string {
		out, _ := exec.Command("/bin/sh", "-c", ptyProc+"st $1", "sh", pid).Output()
		return strings.TrimSpace(string(out))
	}
	out, err := exec.Command("/bin/sh", "-c", ptyHangup, "sh", shell, startOf(shell), script, startOf(script)).CombinedOutput()
	if err != nil || running(number(shell)) || running(number(script)) {
		t.Errorf("shell runs %v, script runs %v: %v %s", running(number(shell)), running(number(script)), err, out)
	}
	if !running(number(other)) {
		t.Error("another process of the group got the hangup")
	}
	// A group in front that is not in the session of the shell gets nothing.
	shell, _ = start("echo ready; while :; do sleep 0.1; done")
	foreign, _ := start("echo ready; exec sleep 600")
	hangup := strings.Replace(ptyHangup, frontField, "g="+foreign, 1)
	if out, err := exec.Command("/bin/sh", "-c", hangup, "sh", shell, startOf(shell)).CombinedOutput(); err != nil || running(number(shell)) {
		t.Errorf("shell runs %v: %v %s", running(number(shell)), err, out)
	}
	if !running(number(foreign)) {
		t.Error("a group of another session got the hangup")
	}
	// A stat with more than one line names no group.
	const stats = "/proc/[0-9]*/stat"
	if strings.Count(ptyHangup, stats) != 1 {
		t.Fatalf("the script has no %q", stats)
	}
	shell, _ = start("echo ready; while :; do sleep 0.1; done")
	file := filepath.Join(t.TempDir(), "stat")
	text := fmt.Sprintf("9 () S 1 %s %s\n) S 1 9 9 0 -1 0\n", foreign, shell)
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	hangup = strings.NewReplacer(frontField, "g=0 p=", stats, "'"+file+"'").Replace(ptyHangup)
	if out, err := exec.Command("/bin/sh", "-c", hangup, "sh", shell, startOf(shell)).CombinedOutput(); err != nil || running(number(shell)) {
		t.Errorf("shell runs %v: %v %s", running(number(shell)), err, out)
	}
	if !running(number(foreign)) {
		t.Error("the group from a stat with two lines got the hangup")
	}
}

// A client that leaves while the terminal opens leaves no program in the den.
func TestTerminalCanceledOpen(t *testing.T) {
	needScript(t)
	eachTerminal(t, func(t *testing.T, gvisor bool) {
		for _, after := range []time.Duration{0, 10, 30, 60, 100, 200} {
			t.Run(fmt.Sprint(int(after)), func(t *testing.T) {
				t.Parallel()
				e := localEngine(t, t.TempDir())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				run := e.run
				e.run = func(x *termExec, c net.Conn, in io.Reader) int {
					time.AfterFunc(after*time.Millisecond, cancel)
					return run(x, c, in)
				}
				p, err := e.PTY(ctx, "c1", backend.PTYOptions{GVisor: gvisor})
				if err == nil {
					p.Close()
				}
				ended := func() bool { // the terminal, then its hangup
					l := e.started()
					return len(l) == 2 && l[0].done && l[1].done && slices.Contains(l[1].Cmd, ptyHangup)
				}
				for end := time.Now().Add(20 * time.Second); !ended(); time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("the shell stays: %d execs", len(e.started()))
					}
				}
			})
		}
	})
}

// A process id that the den uses again gets no signal, and the path of a terminal that ended gets no size.
func TestTerminalKnowsItsProcess(t *testing.T) {
	needScript(t)
	other := exec.Command("sleep", "600")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	master, slave, err := openTestPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	pid := strconv.Itoa(other.Process.Pid)
	sh := func(script string, args ...string) string {
		out, _ := exec.Command("/bin/sh", append([]string{"-c", script, "sh"}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	start := sh(ptyProc+`st $1`, pid)
	if start == "" || start == "0" {
		t.Fatalf("start time %q", start)
	}
	for _, wrong := range []string{"1", start + "0", ""} {
		if out := sh(ptyHangup, pid, wrong, pid, wrong); out != "" {
			t.Errorf("hangup: %s", out)
		}
		_ = sh(ptyResize, pid, wrong, slave.Name(), "40", "100")
	}
	// The shell ends after its stat was read, and another process gets its id.
	mark := filepath.Join(t.TempDir(), "ended")
	late := strings.Replace(ptyHangup, "{ read -r stat </proc/$1/stat; }", fmt.Sprintf("{ : >'%s'; same() { false; }; }", mark), 1)
	if out := sh(late, pid, start); out != "" {
		t.Errorf("late hangup: %s", out)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Error("the script does not read the stat of the shell")
	}
	if !running(other.Process.Pid) {
		t.Fatal("a process with another start time got a signal")
	}
	size := func() [2]uint16 {
		ws, err := unix.IoctlGetWinsize(int(slave.Fd()), unix.TIOCGWINSZ)
		if err != nil {
			t.Fatal(err)
		}
		return [2]uint16{ws.Row, ws.Col}
	}
	if size() != [2]uint16{} {
		t.Fatalf("size %v without the shell", size())
	}
	if out := sh(ptyResize, pid, start, slave.Name(), "40", "100"); out != "" || size() != [2]uint16{40, 100} {
		t.Fatalf("size %v: %s", size(), out)
	}
}
