package update

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/mburakdonmez/knoll/internal/model"
)

// startWaiting starts a process that waits until the end of the test.
func startWaiting(t *testing.T) *exec.Cmd {
	t.Helper()
	in, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := lockerCmd(t.TempDir(), in, nil)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	t.Cleanup(func() { _ = hold.Close(); _ = c.Wait() })
	return c
}

func startOf(t *testing.T, pid int) int64 {
	t.Helper()
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	s, err := processStart(h)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The updater ends the process that the server named. A process that has only the same id belongs to somebody else.
func TestEndRestartedServerOnWindows(t *testing.T) {
	home, id := t.TempDir(), NewRunID()
	c := startWaiting(t)
	pid := c.Process.Pid
	u := &Updater{Home: home, Req: RunRequest{ID: id, From: "0.2.90", To: "0.2.91", Start: StartServer}, Log: slog.New(slog.DiscardHandler)}
	u.Sys.defaults()
	u.f = *NewRunFile(u.Req, time.Now())
	nobodyServes := func(int) bool { return false }
	write := func(started int64) {
		t.Helper()
		b, _ := json.Marshal(restarted{PID: pid, Started: started})
		if err := os.MkdirAll(filepath.Dir(restartedPath(home, id)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(restartedPath(home, id), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	alive := func(want bool, when string) {
		t.Helper()
		if ProcessAlive(pid) != want || u.stuck != 0 {
			t.Fatalf("%s: alive %v, want %v, stuck %d", when, !want, want, u.stuck)
		}
	}

	u.endRestarted(nobodyServes)
	alive(true, "a server that names no process")
	write(startOf(t, pid) - 1)
	u.endRestarted(nobodyServes)
	alive(true, "another process with the id")
	write(startOf(t, pid))
	u.endRestarted(func(p int) bool { return p == pid })
	alive(true, "the process answers")
	u.endRestarted(nobodyServes)
	alive(false, "the process that the server named")
	u.endRestarted(nobodyServes)
	alive(false, "again")
}

// The server names the new process only for the run that asked this server for the restart.
func TestRestartedNamesTheProcessOnWindows(t *testing.T) {
	home, server := t.TempDir(), os.Getpid()
	next := startWaiting(t).Process.Pid
	f := NewRunFile(RunRequest{ID: NewRunID(), From: "0.2.90", To: "0.2.91", Kind: KindCLI, PID: server, Start: StartServer}, time.Now())
	named := func() bool {
		t.Helper()
		if err := WriteRun(home, f); err != nil {
			t.Fatal(err)
		}
		if err := Restarted(home, server, next); err != nil {
			t.Fatal(err)
		}
		return exists(restartedPath(home, f.Run.ID))
	}
	if named() {
		t.Error("before the updater asked")
	}
	now := time.Now()
	f.RestartAt = &now
	if !named() {
		t.Fatal("no process")
	}
	var p restarted
	b, _ := os.ReadFile(restartedPath(home, f.Run.ID))
	if err := json.Unmarshal(b, &p); err != nil || p.PID != next || p.Started != startOf(t, next) {
		t.Errorf("%s: %v", b, err)
	}
}

// The updater keeps the id of the old server: no other process can get it before the end of the run.
func TestHoldPIDOnWindows(t *testing.T) {
	c := startWaiting(t)
	pid := c.Process.Pid
	start := startOf(t, pid)
	release, _ := holdPID(pid, time.Now())
	defer release()
	if err := KillProcess(pid); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait() // it closes the handle of this test
	if got := startOf(t, pid); got != start || ProcessAlive(pid) {
		t.Errorf("start %d, want %d, alive %v", got, start, ProcessAlive(pid))
	}
}

// The update goes back, and no Knoll answers. The updater then stops the server that asked for the update, but only when
// the process with its id started before the request. In doubt, the process stays.
func TestStopOnlyTheServerThatAskedOnWindows(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration // the request, after the start of the process
		stops bool
	}{
		{"the server that asked", time.Millisecond, true},
		{"a process that started after the request", -time.Millisecond, false},
		{"the clock went back after the request", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			target, staged := filepath.Join(dir, "knoll.exe"), filepath.Join(dir, ".knoll.new.exe")
			if err := errors.Join(os.WriteFile(target, knollScript("0.2.90"), 0o755), os.WriteFile(staged, knollScript("0.2.91"), 0o755)); err != nil {
				t.Fatal(err)
			}
			pid := startWaiting(t).Process.Pid
			asked := time.Unix(0, startOf(t, pid)).Add(tc.after)
			for tc.stops && !time.Now().After(asked) { // the time of the request is over; the clock can move in steps of 16 ms
				time.Sleep(time.Millisecond)
			}
			r := NewRequest(Plan{Method: model.UpdateMethodSelf, Kind: KindCLI, Target: target, GOOS: "windows", GOARCH: "amd64"},
				home, NewRunID(), Version{Minor: 2, Patch: 90}, Version{Minor: 2, Patch: 91})
			r.StagedItem, r.Start, r.PID, r.HealthTimeout = staged, StartServer, pid, 50*time.Millisecond
			if err := WriteRun(home, NewRunFile(r, asked)); err != nil {
				t.Fatal(err)
			}
			back := false
			sys := fakeSys(func(_ context.Context, c Command, line func(string)) error {
				v, err := BinaryVersion(c.Path)
				line("knoll version " + v)
				return err
			}, func(context.Context) (string, error) {
				if back {
					return "v0.2.90", nil
				}
				return "", nobody
			})
			sys.Alive, sys.WaitPID, sys.Stop, sys.Kill = ProcessAlive, WaitPID, StopProcess, KillProcess
			sys.Start = func(Launch) (int, error) { back = true; return 0, nil }
			u := &Updater{Home: home, Req: r, Sys: sys}
			_ = u.Run(t.Context())
			if f := u.RunFile(); f.Run.State != model.UpdateRunRolledBack || !back {
				t.Fatalf("%s: %q, log %q", f.Run.State, f.Run.Result, f.Run.Log)
			}
			if ProcessAlive(pid) == tc.stops {
				t.Errorf("the process runs: %v, want %v", tc.stops, !tc.stops)
			}
		})
	}
}

// Another process can read the run file at each moment. Windows refuses to replace the file then: the write waits.
func TestWriteRunDuringAReadOnWindows(t *testing.T) {
	home := t.TempDir()
	f := NewRunFile(RunRequest{ID: NewRunID(), From: "0.2.90", To: "0.2.91"}, time.Now())
	if err := WriteRun(home, f); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(RunPath(home, f.Run.ID))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { _ = reader.Close() })
	f.Run.Result = "written during the read"
	if err := WriteRun(home, f); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadRun(home, f.Run.ID); err != nil || got.Run.Result != f.Run.Result {
		t.Errorf("%+v, %v", got, err)
	}
	if left, _ := os.ReadDir(RunDir(home)); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}
