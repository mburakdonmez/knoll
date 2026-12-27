package launch

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/update"
)

// The test binary is also the app and the watcher of TestWatcherProcess.
const (
	watchRole   = "KNOLL_TEST_WATCH_ROLE"
	watchResult = "KNOLL_TEST_WATCH_RESULT" // the file that the watcher process writes
)

func TestMain(m *testing.M) {
	switch os.Getenv(watchRole) {
	case "app":
		watchedApp()
	case "watcher":
		watcherProcess()
	default:
		os.Exit(m.Run())
	}
}

// watchedApp starts its watcher, then ends as the line on its stdin tells.
func watchedApp() {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	os.Setenv(watchRole, "watcher")
	w := &Watcher{Order: WatchOrder{PID: os.Getpid(), Started: time.Now().Add(-time.Hour),
		Relaunch: update.Launch{Path: exe, Args: []string{"--background"}}}}
	if err := w.Set(true); err != nil {
		panic(err)
	}
	fmt.Println("ready")
	how, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.TrimSpace(how) {
	case "quit":
		w.End()
		if err := w.Set(true); err != nil || w.in != nil {
			panic("a watcher started after the end")
		}
	case "relay off":
		if err := w.Set(false); err != nil {
			panic(err)
		}
	}
	os.Exit(3)
}

func watcherProcess() {
	var out strings.Builder
	err := RunWatcher(os.Stdin, WatchSys{Now: time.Now, Sleep: time.Sleep, WaitPID: update.WaitPID, Start: func(l update.Launch) error {
		fmt.Fprintln(&out, "start", strings.Join(l.Args, " "))
		return nil
	}})
	fmt.Fprintln(&out, "end", err)
	file := os.Getenv(watchResult)
	if os.WriteFile(file+".new", []byte(out.String()), 0o600) == nil {
		os.Rename(file+".new", file)
	}
	os.Exit(0)
}

// A crash of the app starts it again one time. A quit, and a relay that is off, start nothing.
func TestWatcherProcess(t *testing.T) {
	for how, want := range map[string]string{
		"crash":     "start --background\nend <nil>\n",
		"quit":      "end <nil>\n",
		"relay off": "end <nil>\n",
	} {
		t.Run(how, func(t *testing.T) {
			result := filepath.Join(t.TempDir(), "result")
			app := exec.Command(os.Args[0])
			app.Env = append(os.Environ(), watchRole+"=app", watchResult+"="+result)
			in, err := app.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := app.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := app.Start(); err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(out).ReadString('\n'); strings.TrimSpace(line) != "ready" {
				t.Fatalf("the app says %q, %v", line, err)
			}
			if _, err := io.WriteString(in, how+"\n"); err != nil {
				t.Fatal(err)
			}
			app.Wait() // it always ends with an exit code that is not 0
			deadline := time.Now().Add(30 * time.Second)
			for {
				b, err := os.ReadFile(result)
				if err == nil {
					if string(b) != want {
						t.Fatalf("the watcher did %q, want %q", b, want)
					}
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("the watcher did not end")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// An app that crashes at once starts at most one time a minute.
func TestWatcherThrottle(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	order, err := json.Marshal(WatchOrder{PID: 42, Started: t0, Relaunch: update.Launch{Path: "/app"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		lived time.Duration
		ended bool
		input string
		want  []string
	}{
		{"10 s", 10 * time.Second, true, "", []string{"wait 42", "sleep 50s", "start /app"}},
		{"60 s", time.Minute, true, "", []string{"wait 42", "start /app"}},
		{"a day", 24 * time.Hour, true, "", []string{"wait 42", "start /app"}},
		{"the clock went back", -time.Hour, true, "", []string{"wait 42", "sleep 1m0s", "start /app"}},
		{"a cut stop line", time.Hour, true, "sto", []string{"wait 42", "start /app"}},
		{"a clean stop", time.Second, true, watchStop, nil},
		{"the app still runs", time.Hour, false, "", []string{"wait 42"}},
	} {
		var did []string
		err := RunWatcher(strings.NewReader(string(order)+"\n"+c.input), WatchSys{
			Now:     func() time.Time { return t0.Add(c.lived) },
			Sleep:   func(d time.Duration) { did = append(did, "sleep "+d.String()) },
			WaitPID: func(pid int, _ time.Duration) bool { did = append(did, fmt.Sprint("wait ", pid)); return c.ended },
			Start:   func(l update.Launch) error { did = append(did, "start "+l.Path); return nil },
		})
		if !slices.Equal(did, c.want) || (err == nil) != c.ended {
			t.Errorf("%s: %q, %v, want %q", c.name, did, err, c.want)
		}
	}
}
