package update

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	serverPID = 4242 // the `knoll serve` of the terminal (cliRun)
	oldPID    = 5151 // the old version that the updater starts in the background
)

// terminal is an update of a `knoll serve` in a terminal. The test decides what the server does.
type terminal struct {
	*cliSetup
	t      *testing.T
	r      RunRequest
	sys    UpdaterSys
	alive  bool                     // the server runs
	answer func() (model.Me, error) // the Knoll that answers now
	did    []string                 // the stops, the kills and the starts of the updater
	print  func(string)             // gets the steps
}

var nobody = errors.New("connection refused")

func newTerminal(t *testing.T) *terminal {
	s := newCLISetup(t)
	x := &terminal{cliSetup: s, t: t, r: cliRun(t, s, StartServer), alive: true}
	x.r.HealthTimeout = 200 * time.Millisecond
	x.answer = func() (model.Me, error) { return model.Me{}, nobody }
	x.sys = fakeSys(ExecRunner, nil)
	x.sys.Health = func(context.Context) (model.Me, error) { return x.answer() }
	x.sys.Alive = func(pid int) bool { return pid == serverPID && x.alive }
	x.sys.WaitPID = func(pid int, _ time.Duration) bool { return pid == serverPID && !x.alive }
	x.sys.Stop = func(pid int) error { x.did = append(x.did, "stop"); x.alive = false; return nil }
	x.sys.Start = func(Launch) (int, error) { x.did = append(x.did, "start"); return oldPID, nil }
	return x
}

// stops is Ctrl-C in the terminal: the server leaves its mark, then it ends.
func (x *terminal) stops() {
	x.t.Helper()
	if f, err := UserStops(x.home, serverPID); f == nil || err != nil {
		x.t.Fatalf("no run for the stop: %v", err)
	}
	x.alive = false
}

// run runs the updater and checks the result, what the updater did, and the version on the disk.
func (x *terminal) run(state, result, installed string, did ...string) *RunFile {
	x.t.Helper()
	u := &Updater{Home: x.home, Req: x.r, Sys: x.sys, Print: x.print}
	u.Run(context.Background())
	f, err := ReadRun(x.home, x.r.ID)
	if err != nil {
		x.t.Fatal(err)
	}
	if f.Run.State != state || f.Run.Result != result {
		x.t.Errorf("%s: %q\nwant %s: %q", f.Run.State, f.Run.Result, state, result)
	}
	if !slices.Equal(x.did, did) {
		x.t.Errorf("the updater did %q, want %q", x.did, did)
	}
	if v, _ := versionOf(x.target); v != installed {
		x.t.Errorf("installed %s, want %s", v, installed)
	}
	return f
}

// installs calls f when the updater checks the version of the installed file: the install ended, the restart did not start.
func (x *terminal) installs(f func()) {
	run := x.sys.Run
	x.sys.Run = func(ctx context.Context, c Command, line func(string)) error {
		if c.Path == x.target {
			f()
		}
		return run(ctx, c, line)
	}
}

func answers(version string, pid int) func() (model.Me, error) {
	return func() (model.Me, error) { return model.Me{Version: version, PID: pid}, nil }
}

const (
	noAnswer  = "Update failed, back on v0.2.90: v0.2.91 did not answer within 0s (connection refused)"
	installed = "Installed v0.2.91: it starts the next time you run knoll serve"
)

// The user stops the server during its update: the updater installs the new version and starts nothing. The result is
// true too when the user starts a server again before the updater looks.
func TestUserStopsTheServerDuringTheUpdate(t *testing.T) {
	for _, c := range []struct {
		name   string
		again  func() (model.Me, error) // what the user starts again; nil: nothing
		result string
	}{
		{"nothing runs", nil, installed},
		{"the old version runs again", answers("v0.2.90", 7), "Installed v0.2.91: restart Knoll to use it"},
		{"the new version runs again", answers("v0.2.91", 7), "Updated to v0.2.91"},
	} {
		for _, asked := range []bool{false, true} {
			t.Run(c.name+map[bool]string{false: ", before the restart", true: ", during the restart"}[asked], func(t *testing.T) {
				x := newTerminal(t)
				stop := func() {
					x.stops()
					if c.again != nil {
						x.answer = c.again
					}
				}
				if asked {
					x.answer = func() (model.Me, error) { stop(); return model.Me{}, nobody }
				} else {
					x.installs(stop)
				}
				f := x.run(model.UpdateRunSucceeded, c.result, "v0.2.91")
				if (f.RestartAt != nil) != asked {
					t.Errorf("restart asked: %v", f.RestartAt)
				}
				if _, ok := stepStates(*f)[StepStart]; ok != (c.result == "Updated to v0.2.91") {
					t.Errorf("steps %v", stepStates(*f))
				}
			})
		}
	}
}

// The user stops the server while the updater goes back: the old version is in place again, and nothing starts.
func TestUserStopsTheServerDuringTheWayBack(t *testing.T) {
	x := newTerminal(t)
	x.print = func(line string) {
		if line == "==> Restore v0.2.90" {
			x.stops()
		}
	}
	x.run(model.UpdateRunRolledBack, noAnswer+". No Knoll answers: start it again", "v0.2.90")
}

// A mark that comes after the stop by the updater is not the one of the user: the server did not see in the run file that
// the updater stops it. The old version starts.
func TestStopByTheUpdaterIsNotOneByTheUser(t *testing.T) {
	x := newTerminal(t)
	x.sys.Stop = func(int) error { x.did = append(x.did, "stop"); x.stops(); return nil }
	x.sys.Start = func(Launch) (int, error) {
		x.did = append(x.did, "start")
		x.answer = answers("v0.2.90", oldPID)
		return oldPID, nil
	}
	x.run(model.UpdateRunRolledBack, noAnswer+". v0.2.90 now runs in the background (process 5151)", "v0.2.90", "stop", "start")
}

// The old version answers when the updater goes back: it stays, and no second one starts.
func TestOldVersionThatAnswersStays(t *testing.T) {
	const noRestart = "Update failed, back on v0.2.90: v0.2.91 did not answer within 0s (it reports v0.2.90). Knoll still runs v0.2.90"
	for _, c := range []struct {
		name  string
		pid   int  // the process id in the answer: 0 for Knoll 0.3.2 and older
		ended bool // the server that the updater asked ended
		did   []string
	}{
		{"the server never restarted", serverPID, false, nil},
		{"the server never restarted, Knoll 0.3.2", 0, false, nil},
		{"the user started it again after a crash", 7, true, nil},
		{"the user started it next to a new version that hangs", 7, false, []string{"stop"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newTerminal(t)
			x.answer, x.alive = answers("v0.2.90", c.pid), !c.ended
			f := x.run(model.UpdateRunRolledBack, noRestart, "v0.2.90", c.did...)
			if _, ok := stepStates(*f)[StepStartOld]; ok {
				t.Error("a step that starts the old version")
			}
		})
	}
}

// A new version that ended without the user (a crash) leaves no mark: the old version starts.
func TestCrashOfTheNewVersionGoesBack(t *testing.T) {
	x := newTerminal(t)
	x.answer = func() (model.Me, error) {
		x.alive = false
		if slices.Contains(x.did, "start") {
			return model.Me{Version: "v0.2.90", PID: oldPID}, nil
		}
		return model.Me{}, nobody
	}
	x.run(model.UpdateRunRolledBack, noAnswer+". v0.2.90 now runs in the background (process 5151)", "v0.2.90", "start")
}

// UserStops leaves a mark only for the run that updates this server, and only for a server in a terminal.
func TestUserStops(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*RunFile)
		want   bool
	}{
		{"the run of this server", func(*RunFile) {}, true},
		{"another server", func(f *RunFile) { f.Request.PID = 1 }, false},
		{"a service", func(f *RunFile) { f.Request.Service = []string{"systemctl", "restart", "knoll"} }, false},
		{"the desktop app", func(f *RunFile) { f.Request.Start = StartApp }, false},
		{"the run ended", func(f *RunFile) { f.Run.State = model.UpdateRunSucceeded }, false},
	} {
		home := t.TempDir()
		f := NewRunFile(RunRequest{ID: "job_1", From: "0.2.90", To: "0.2.91", Kind: KindCLI, PID: serverPID, Start: StartServer}, time.Now())
		c.change(f)
		other := NewRunFile(RunRequest{ID: "job_2", From: "0.2.90", To: "0.2.91", Kind: KindCLI, PID: 7, Start: StartNone}, time.Now().Add(time.Second))
		if err := errors.Join(WriteRun(home, f), WriteRun(home, other)); err != nil { // a `knoll update` came later
			t.Fatal(err)
		}
		got, err := UserStops(home, serverPID)
		if err != nil || (got != nil) != c.want || exists(stopMark(home, "job_1")) != c.want {
			t.Errorf("%s: run %v, mark %v, %v", c.name, got != nil, exists(stopMark(home, "job_1")), err)
		}
	}
}

// An install that fails before the restart: the server that was never asked to restart is left alone, with and without
// a service. When it ended, nothing starts.
func TestFailedInstallLeavesTheServer(t *testing.T) {
	for _, service := range [][]string{nil, {"systemctl", "--user", "restart", "knoll.service"}} {
		for _, c := range []struct {
			name   string
			ended  bool
			answer func() (model.Me, error)
			result string
		}{
			{"it runs", false, answers("v0.2.90", serverPID), ". Knoll still runs v0.2.90"},
			{"it ended", true, func() (model.Me, error) { return model.Me{}, nobody }, ". No Knoll answers: start it again"},
			{"the user started it again", true, answers("v0.2.90", 7), ". Knoll still runs v0.2.90"},
		} {
			t.Run(c.name+map[bool]string{false: " in a terminal", true: " as a service"}[service != nil], func(t *testing.T) {
				x := newTerminal(t)
				x.r.Service, x.r.HealthTimeout, x.answer = service, time.Minute, c.answer
				x.installs(func() { x.alive = !c.ended })
				run := x.sys.Run
				x.sys.Run = func(ctx context.Context, cmd Command, line func(string)) error {
					if cmd.Path == "systemctl" {
						x.did = append(x.did, "service")
						return nil
					}
					if err := run(ctx, cmd, line); err != nil || cmd.Path != x.target {
						return err
					}
					return errors.New("no space left on device")
				}
				u := &Updater{Home: x.home, Req: x.r, Sys: x.sys}
				begun := time.Now()
				if err := u.Run(context.Background()); err == nil {
					t.Fatal("no error")
				}
				f := u.RunFile()
				if f.Run.State != model.UpdateRunRolledBack || !strings.HasPrefix(f.Run.Result, "Update failed, back on v0.2.90: ") || !strings.HasSuffix(f.Run.Result, c.result) {
					t.Errorf("%s: %q", f.Run.State, f.Run.Result)
				}
				if len(x.did) != 0 || time.Since(begun) > 30*time.Second {
					t.Errorf("the updater did %q in %s", x.did, time.Since(begun))
				}
				if _, ok := stepStates(f)[StepStartOld]; ok {
					t.Error("a step that starts the old version")
				}
				if v, _ := versionOf(x.target); v != "v0.2.90" {
					t.Errorf("installed %s", v)
				}
			})
		}
	}
}

// A new version that ignores SIGTERM is killed before the old version starts: it can hold the port.
func TestUpdaterKillsAServerThatHangs(t *testing.T) {
	server := exec.Command("/bin/sh", "-c", `trap "" TERM; echo ready; while :; do sleep 0.1; done`)
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Read(make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { server.Wait(); close(ended) }()
	defer func() { server.Process.Kill(); <-ended }()
	pid := server.Process.Pid

	x := newTerminal(t)
	x.r.PID = pid
	x.sys.Alive, x.sys.Stop = ProcessAlive, StopProcess
	x.sys.WaitPID = func(p int, _ time.Duration) bool { return p == pid && WaitPID(p, 300*time.Millisecond) }
	x.sys.Start = func(Launch) (int, error) {
		if ProcessAlive(pid) {
			t.Error("the old version starts next to the new one")
		}
		x.did = append(x.did, "start")
		x.answer = answers("v0.2.90", oldPID)
		return oldPID, nil
	}
	x.run(model.UpdateRunRolledBack, noAnswer+". v0.2.90 now runs in the background (process 5151)", "v0.2.90", "start")
}

// The result says when also the kill does not end the new version.
func TestServerThatDoesNotEndIsInTheResult(t *testing.T) {
	x := newTerminal(t)
	x.sys.Stop = func(int) error { x.did = append(x.did, "stop"); return nil }
	x.sys.Kill = func(int) error { x.did = append(x.did, "kill"); return nil }
	x.run(model.UpdateRunFailed, "Update failed: v0.2.91 did not answer within 0s (connection refused). The rollback failed too: "+
		"v0.2.90 did not answer within 0s (connection refused). The server (process 4242) did not end", "v0.2.90", "stop", "kill", "start")
}

// The result names a background process only when this process is the Knoll that answers.
func TestResultNamesOnlyTheServerThatAnswers(t *testing.T) {
	const names = ". v0.2.90 now runs in the background (process 5151)"
	for _, c := range []struct {
		name string
		pid  int  // the process id in the answer: 0 for Knoll 0.3.2 and older
		ends bool // the process of the updater ends
		want string
	}{
		{"it answers", oldPID, false, names},
		{"another process has the port", 7, false, ""},
		{"it answers without a process id", 0, false, names},
		{"it ended, and another one answers without a process id", 0, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newTerminal(t)
			wait := x.sys.WaitPID
			x.sys.WaitPID = func(pid int, d time.Duration) bool { return pid == oldPID && c.ends || wait(pid, d) }
			x.sys.Start = func(Launch) (int, error) {
				x.did = append(x.did, "start")
				x.answer = answers("v0.2.90", c.pid)
				return oldPID, nil
			}
			f := x.run(model.UpdateRunRolledBack, noAnswer+c.want, "v0.2.90", "stop", "start")
			if got := strings.Contains(strings.Join(f.Run.Log, "\n"), StopCommand(oldPID)); got != (c.want != "") {
				t.Errorf("the command in the log: %v", got)
			}
		})
	}
}
