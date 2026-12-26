package update

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockerHome makes the test binary run as a locker: a process that takes the updater lock of this home.
const lockerHome = "KNOLL_TEST_LOCKER"

// runLocker obeys the lines of stdin, and answers each with one line. It ends with stdin.
func runLocker(home string) {
	var release func()
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		switch in.Text() {
		case "lock":
			var err error
			release, err = LockUpdater(home, os.Getpid())
			switch {
			case err == nil:
				fmt.Println("locked")
			case errors.Is(err, ErrUpdaterRuns):
				fmt.Println("busy")
			default:
				fmt.Println(err)
			}
		case "release":
			if release != nil {
				release()
				release = nil
			}
			fmt.Println("released")
		case "child": // a child as brew or the new server: it has the same stdin and stdout, and it outlives this process
			c := lockerCmd(home, os.Stdin, os.Stdout)
			if err := c.Start(); err != nil {
				fmt.Println(err)
				continue
			}
			fmt.Println(c.Process.Pid)
		}
	}
}

// lockerCmd is a locker; without in, it ends at once.
func lockerCmd(home string, in, out *os.File) *exec.Cmd {
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), lockerHome+"="+home)
	c.Stderr = os.Stderr
	if in != nil {
		c.Stdin, c.Stdout = in, out
	}
	return c
}

type locker struct {
	t   *testing.T
	cmd *exec.Cmd
	in  *os.File
	out *bufio.Reader
}

func newLocker(t *testing.T, home string) *locker {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	l := &locker{t: t, cmd: lockerCmd(home, inR, outW), in: inW, out: bufio.NewReader(outR)}
	err = l.cmd.Start()
	inR.Close()
	outW.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		inW.Close()
		l.cmd.Wait()
		l.out.ReadString(0) // until a child of the locker ended too
		outR.Close()
	})
	return l
}

func (l *locker) send(line string) {
	l.t.Helper()
	if _, err := fmt.Fprintln(l.in, line); err != nil {
		l.t.Fatal(err)
	}
}

func (l *locker) answer() string {
	l.t.Helper()
	s, err := l.out.ReadString('\n')
	if err != nil {
		l.t.Fatal(err)
	}
	return strings.TrimSpace(s)
}

func (l *locker) ask(line string) string {
	l.t.Helper()
	l.send(line)
	return l.answer()
}

// deadPID is the id of a process that ended.
func deadPID(t *testing.T) int {
	t.Helper()
	c := lockerCmd(t.TempDir(), nil, nil)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// setLockFile writes updater.lock as an updater of Knoll 0.3.2 or older leaves it.
func setLockFile(t *testing.T, home, text string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(RunDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath(home), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(lockPath(home), at, at); err != nil {
		t.Fatal(err)
	}
}

// lockStarts are the states of updater.lock before many updaters start: none, the pid of a process that ended, and an
// empty file of an updater that ended between its two steps.
func lockStarts(t *testing.T) map[string]func(home string) {
	dead := strconv.Itoa(deadPID(t))
	return map[string]func(home string){
		"no lock":        func(string) {},
		"stale lock":     func(home string) { setLockFile(t, home, dead, 0) },
		"old empty lock": func(home string) { setLockFile(t, home, "", time.Hour) },
	}
}

// Many updaters that start at the same time: exactly one gets the lock.
func TestLockOneOfManyCallers(t *testing.T) {
	for name, start := range lockStarts(t) {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			for round := range 200 {
				start(home)
				var wg sync.WaitGroup
				var mu sync.Mutex
				var releases []func()
				begin := make(chan struct{})
				for range 4 {
					wg.Go(func() {
						<-begin
						release, err := LockUpdater(home, os.Getpid())
						mu.Lock()
						defer mu.Unlock()
						if err == nil {
							releases = append(releases, release)
						} else if !errors.Is(err, ErrUpdaterRuns) {
							t.Error(err)
						}
					})
				}
				close(begin)
				wg.Wait()
				if len(releases) != 1 {
					t.Fatalf("round %d: %d callers have the lock", round, len(releases))
				}
				releases[0]()
			}
		})
	}
}

func TestLockOneOfManyProcesses(t *testing.T) {
	for name, start := range lockStarts(t) {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			var ls []*locker
			for range 4 {
				ls = append(ls, newLocker(t, home))
			}
			for round := range 50 {
				start(home)
				for _, l := range ls {
					l.send("lock")
				}
				var got []string
				locked := 0
				for _, l := range ls {
					a := l.answer()
					got = append(got, a)
					if a == "locked" {
						locked++
					} else if a != "busy" {
						t.Fatalf("round %d: %q", round, got)
					}
				}
				if locked != 1 {
					t.Fatalf("round %d: %d processes have the lock: %q", round, locked, got)
				}
				for _, l := range ls {
					l.ask("release")
				}
			}
		})
	}
}

// The lock ends with its process, also when that process has a child that still runs.
func TestLockEndsWithItsProcess(t *testing.T) {
	home := t.TempDir()
	l := newLocker(t, home)
	if a := l.ask("lock"); a != "locked" {
		t.Fatal(a)
	}
	if _, err := LockUpdater(home, os.Getpid()); !errors.Is(err, ErrUpdaterRuns) || !strings.Contains(err.Error(), fmt.Sprintf("(process %d)", l.cmd.Process.Pid)) {
		t.Fatalf("the lock of another process: %v", err)
	}
	child, err := strconv.Atoi(l.ask("child"))
	if err != nil {
		t.Fatal(err)
	}
	l.cmd.Process.Kill()
	l.cmd.Wait()
	release, err := LockUpdater(home, os.Getpid())
	if err != nil {
		t.Fatalf("the lock of a process that ended: %v", err)
	}
	if a := l.ask("lock"); a != "busy" || !ProcessAlive(child) {
		t.Fatalf("the child %d: %q", child, a)
	}
	release()
	if a := l.ask("lock"); a != "locked" {
		t.Fatalf("after the release: %q", a)
	}
}

// The lock file of an updater of Knoll 0.3.2 or older, which does not know the lock of the operating system.
func TestLockWithAnOlderUpdater(t *testing.T) {
	older := newLocker(t, t.TempDir()).cmd.Process.Pid // a process that runs
	for _, c := range []struct {
		name, text string
		age        time.Duration
		busy       bool
	}{
		{"it runs", strconv.Itoa(older), time.Hour, true},
		{"it ended", strconv.Itoa(deadPID(t)), 0, false},
		{"it made the file and did not write its pid yet", "", 0, true},
		{"it ended before it wrote its pid", "", time.Hour, false},
		{"new bad text", "x", 0, true},
		{"old bad text", "x", time.Hour, false},
		{"a clock that went back", "", -time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			setLockFile(t, home, c.text, c.age)
			release, err := LockUpdater(home, os.Getpid())
			if c.busy {
				if b, _ := os.ReadFile(lockPath(home)); !errors.Is(err, ErrUpdaterRuns) || string(b) != c.text {
					t.Fatalf("lock: %v; the file of the older updater has %q", err, b)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// The managers and the updaters of older versions see the pid.
			if b, err := os.ReadFile(lockPath(home)); err != nil || string(b) != strconv.Itoa(os.Getpid()) || !UpdaterRunning(home) {
				t.Fatalf("updater.lock has %q, %v", b, err)
			}
			release()
			if _, err := os.Stat(lockPath(home)); !errors.Is(err, os.ErrNotExist) || UpdaterRunning(home) {
				t.Fatalf("updater.lock after the release: %v", err)
			}
		})
	}

	// An updater waits for an older one that is between its two steps.
	home := t.TempDir()
	setLockFile(t, home, "", newLockFile-100*time.Millisecond)
	release, err := lockUpdater(home, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	release()
}

// An older version that reads updater.lock at any time sees no file or the full pid: it removes an empty file as stale.
func TestLockFileIsNeverEmpty(t *testing.T) {
	home := t.TempDir()
	stop, read := make(chan struct{}), make(chan string, 1)
	go func() {
		defer close(read)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if b, err := os.ReadFile(lockPath(home)); err == nil && string(b) != strconv.Itoa(os.Getpid()) {
				read <- string(b)
				return
			}
			if runtime.GOOS == "windows" {
				time.Sleep(time.Millisecond) // the rename waits for a reader
			}
		}
	}()
	for range 500 {
		release, err := LockUpdater(home, os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	close(stop)
	if text, bad := <-read; bad {
		t.Fatalf("a reader saw %q", text)
	}
}

// A home folder whose lock file cannot be locked: the update does not run, and the error names the file.
func TestLockErrorNamesTheFile(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(osLockPath(home), 0o700); err != nil { // a folder in place of the file
		t.Fatal(err)
	}
	if _, err := LockUpdater(home, os.Getpid()); err == nil || errors.Is(err, ErrUpdaterRuns) || !strings.Contains(err.Error(), "cannot lock "+osLockPath(home)) {
		t.Fatalf("lock: %v", err)
	}
	if _, err := os.Stat(lockPath(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("updater.lock: %v", err)
	}
}
