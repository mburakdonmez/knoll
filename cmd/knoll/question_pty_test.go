//go:build darwin || linux

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// asKnoll makes the test binary run as the real knoll: startKnoll sets it.
const asKnoll = "KNOLL_TEST_AS_KNOLL"

func TestMain(m *testing.M) {
	if os.Getenv(asKnoll) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func openTTY(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

const (
	ctrlC     = "\x03"
	limit10s  = 10 * time.Second // of each wait for the command
	pollEvery = 5 * time.Millisecond
)

// knollRun is a knoll process with its own terminal.
type knollRun struct {
	t      *testing.T
	cmd    *exec.Cmd
	user   *os.File    // the side of the user of the terminal
	before *term.State // of the terminal, before the command started
	ended  chan struct{}

	mu  sync.Mutex
	out bytes.Buffer
}

// startKnoll runs knoll on a new terminal, with a new home and no other environment than env.
func startKnoll(t *testing.T, env []string, args ...string) *knollRun {
	t.Helper()
	user, command := openPTY(t)
	k := &knollRun{t: t, user: user, ended: make(chan struct{})}
	k.before = k.state()
	home := tempDir(t)
	k.cmd = exec.Command(os.Args[0], args...)
	k.cmd.Env = append([]string{asKnoll + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home, "KNOLL_HOME=" + home,
		"KNOLL_LISTEN=127.0.0.1:1", "KNOLL_SUDO=/nonexistent/knoll-test-sudo"}, env...)
	k.cmd.Stdin, k.cmd.Stdout, k.cmd.Stderr = command, command, command
	k.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := k.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := user.Read(buf)
			k.mu.Lock()
			k.out.Write(buf[:n])
			k.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	go func() {
		_ = k.cmd.Wait()
		close(k.ended)
	}()
	t.Cleanup(func() {
		select {
		case <-k.ended:
		default:
			_ = k.cmd.Process.Kill()
			<-k.ended
		}
	})
	return k
}

func (k *knollRun) state() *term.State {
	k.t.Helper()
	s, err := term.GetState(int(k.user.Fd()))
	if err != nil {
		k.t.Fatal(err)
	}
	return s
}

func (k *knollRun) output() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.out.String()
}

// until waits for a condition of the command.
func (k *knollRun) until(what string, ok func() bool) {
	k.t.Helper()
	for end := time.Now().Add(limit10s); !ok(); time.Sleep(pollEvery) {
		if time.Now().After(end) {
			k.t.Fatalf("no %s in %s. Output: %q", what, limit10s, k.output())
		}
	}
}

func (k *knollRun) shows(text string) {
	k.t.Helper()
	k.until("text "+text, func() bool { return strings.Contains(k.output(), text) })
}

// hidden waits until the terminal does not show what the user types.
func (k *knollRun) hidden() {
	k.t.Helper()
	k.until("hidden input", func() bool { return !reflect.DeepEqual(k.state(), k.before) })
}

func (k *knollRun) types(text string) {
	k.t.Helper()
	if _, err := k.user.WriteString(text); err != nil {
		k.t.Fatal(err)
	}
}

func (k *knollRun) signal(s os.Signal) {
	k.t.Helper()
	if err := k.cmd.Process.Signal(s); err != nil {
		k.t.Fatal(err)
	}
}

// endsWith checks the end of the command: in time, with this exit code, and with the terminal as before.
func (k *knollRun) endsWith(code int) {
	k.t.Helper()
	select {
	case <-k.ended:
	case <-time.After(limit10s):
		k.t.Fatalf("the command still runs after %s. Output: %q", limit10s, k.output())
	}
	if got := k.cmd.ProcessState.ExitCode(); got != code {
		k.t.Errorf("exit code %d, want %d. Output: %q", got, code, k.output())
	}
	if !reflect.DeepEqual(k.state(), k.before) {
		k.t.Errorf("the terminal is not as before the command. Output: %q", k.output())
	}
}

// changes counts the requests that can change something at a hub.
type changes struct {
	mu   sync.Mutex
	list []string
	url  string
}

func countChanges(t *testing.T, hub *apiclienttest.Hub) *changes {
	c := &changes{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			c.mu.Lock()
			c.list = append(c.list, r.Method+" "+r.URL.Path)
			c.mu.Unlock()
		}
		hub.Server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	c.url = s.URL
	return c
}

func (c *changes) want(t *testing.T, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.list, want) {
		t.Errorf("changes at the hub %q, want %q", c.list, want)
	}
}

// A signal at a question ends the command at once. Nothing changes, and the terminal is as before.
func TestSignalAtAQuestion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		hub      func(*testing.T) *apiclienttest.Hub
		args     func(hub *apiclienttest.Hub, url string) []string
		question string
		hidden   bool
	}{
		{"confirm", newHub, func(hub *apiclienttest.Hub, url string) []string {
			return []string{"den", "--url", url, "--token", hub.Token, "rm", "dev"}
		}, "[y/N] ", false},
		{"node", multiNodeHub, func(hub *apiclienttest.Hub, url string) []string {
			return []string{"den", "--url", url, "--token", hub.Token, "create", "--kind", "shell"}
		}, "Node [1-2]: ", false},
		{"prompt", relay, func(_ *apiclienttest.Hub, url string) []string {
			return []string{"login", "--relay", url, "--password"}
		}, "Email: ", false},
		{"typed name", relay, func(hub *apiclienttest.Hub, url string) []string {
			return []string{"secret", "--url", url, "--token", hub.Session("ann@example.com"), "rm", "db"}
		}, "to confirm: ", false},
		{"password", relay, func(_ *apiclienttest.Hub, url string) []string {
			return []string{"login", "--relay", url, "--password", "--email", "ann@example.com"}
		}, "Password for ann@example.com: ", true},
		{"secret value", relay, func(hub *apiclienttest.Hub, url string) []string {
			return []string{"secret", "--url", url, "--token", hub.Session("ann@example.com"), "--team", "anns-team", "set", "db"}
		}, "Value (hidden): ", true},
		{"passphrase", relay, func(hub *apiclienttest.Hub, url string) []string {
			return []string{"admin", "--url", url, "--token", hub.Session("ann@example.com"), "secrets", "unlock"}
		}, "(hidden): ", true},
	} {
		start := func(t *testing.T) (*knollRun, *changes) {
			hub := tc.hub(t)
			seen := countChanges(t, hub)
			k := startKnoll(t, nil, tc.args(hub, seen.url)...)
			k.shows(tc.question)
			if tc.hidden {
				k.hidden()
			}
			return k, seen
		}
		t.Run(tc.name+"/Ctrl-C", func(t *testing.T) {
			k, seen := start(t)
			k.types(ctrlC)
			k.endsWith(130)
			k.shows("\r\nknoll: ")
			seen.want(t)
		})
		t.Run(tc.name+"/SIGTERM", func(t *testing.T) {
			k, seen := start(t)
			k.types("y") // not sent: no Enter
			k.signal(syscall.SIGTERM)
			k.endsWith(143)
			k.shows("\r\nknoll: ")
			seen.want(t)
		})
	}
}

// Answers at a terminal stay as they are: "no" has exit code 1, and a hidden value arrives complete.
func TestAnswersAtATerminal(t *testing.T) {
	t.Run("no", func(t *testing.T) {
		hub := newHub(t)
		seen := countChanges(t, hub)
		for _, answer := range []string{"n\n", "\n", "\x04"} {
			k := startKnoll(t, nil, "den", "--url", seen.url, "--token", hub.Token, "rm", "dev")
			k.shows("[y/N] ")
			k.types(answer)
			k.endsWith(1)
		}
		seen.want(t)
	})
	t.Run("hidden value", func(t *testing.T) {
		hub := relay(t)
		team := hub.AddTeam("ops", "ann@example.com")
		k := startKnoll(t, nil, "secret", "--url", hub.URL(), "--token", hub.Session("ann@example.com"), "--team", team, "set", "db")
		k.shows("Value (hidden): ")
		k.hidden()
		k.types(" gün x\x7fy \n")
		k.endsWith(0)
		if v, _ := hub.SecretValue(team, "db"); string(v) != " gün y " {
			t.Errorf("value %q", v)
		}
		if strings.Contains(k.output(), "gün") {
			t.Errorf("the terminal shows the value: %q", k.output())
		}
	})
	t.Run("email, then password", func(t *testing.T) {
		hub := relay(t)
		k := startKnoll(t, nil, "login", "--relay", hub.URL(), "--password")
		k.shows("Email: ")
		k.types("ann@example.com\n")
		k.shows("Password for ann@example.com: ")
		k.hidden()
		k.types("password1\n")
		k.endsWith(0)
		k.shows("Signed in to ")
	})
}

// The first Ctrl-C asks if the command cancels the install. A signal at that question ends the command as at every
// other question. As after the answer "no", the install goes on, and the command says so one time.
func TestSignalAtTheCancelQuestion(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*knollRun)
		code int
	}{
		"no":      {func(k *knollRun) { k.types("n\n") }, 0},
		"Enter":   {func(k *knollRun) { k.types("\n") }, 0},
		"Ctrl-C":  {func(k *knollRun) { k.types(ctrlC) }, 130},
		"SIGTERM": {func(k *knollRun) { k.signal(syscall.SIGTERM) }, 143},
	} {
		t.Run(name, func(t *testing.T) {
			hub := newHub(t)
			hub.SetEngines("n1", []model.Engine{
				{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: model.EngineNotInstalled, Actions: []string{model.EngineActionInstall, model.EngineActionCancel}},
			})
			seen := countChanges(t, hub)
			k := startKnoll(t, nil, "runtime", "--url", seen.url, "--token", hub.Token, "install", "builtin")
			k.shows("builtin: installing")
			k.types(ctrlC)
			k.shows("Downloads stay for the next try. [y/N] ")
			tc.end(k)
			k.endsWith(tc.code)
			k.shows("still installing in the background")
			if n := strings.Count(k.output(), "in the background"); n != 1 {
				t.Errorf("the command tells %d times that the install goes on. Output: %q", n, k.output())
			}
			if reqs := hub.EngineActions(); len(reqs) != 1 || reqs[0].Action != model.EngineActionInstall {
				t.Errorf("runtime actions %+v", reqs)
			}
		})
	}
}

// sudo asks for the password in the terminal of knoll. A signal there ends knoll as at its own questions.
func TestSignalAtThePasswordOfSudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root needs no sudo")
	}
	dir := tempDir(t)
	sudo := filepath.Join(dir, "sudo")
	// It has no trap: the kill leaves the terminal without echo.
	script := "#!/bin/sh\n[ \"$1\" = -n ] && exit 1\nstty -echo\nprintf 'Password: '\nread -r _\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		end  func(*knollRun)
		code int
	}{
		"Ctrl-C":  {func(k *knollRun) { k.types(ctrlC) }, 130},
		"SIGTERM": {func(k *knollRun) { k.signal(syscall.SIGTERM) }, 143},
	} {
		t.Run(name, func(t *testing.T) {
			k := startKnoll(t, []string{"KNOLL_SUDO=" + sudo}, "root-helper", "setup", "--config", filepath.Join(dir, "config"),
				"--socket", filepath.Join(dir, "socket"), "--exe", filepath.Join(dir, "helper"), "--service", "knoll-test")
			k.shows("Password: ")
			k.hidden()
			tc.end(k)
			k.endsWith(tc.code)
			k.shows("\r\nknoll: ")
		})
	}
}
