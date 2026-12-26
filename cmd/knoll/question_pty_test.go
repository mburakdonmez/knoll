//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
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

// shell runs its arguments as a shell script does. It writes the PID and the exit code to file 3. Then it keeps the
// terminal until the end of file 4, so that the test can read what is left there. Ctrl-C does not end it.
const shell = `trap : INT
/bin/sh -c 'echo $$ >&3; exec "$@" 3>&- 4<&-' sh "$@"
echo $? >&3
read -r _ <&4`

// leftInput reads what waits in the terminal, also a line without its end. The state of the terminal stays the same.
func leftInput(fd int) (string, error) {
	old, err := unix.IoctlGetTermios(fd, readTermios)
	if err != nil {
		return "", err
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := errors.Join(unix.IoctlSetTermios(fd, writeTermios, &raw), unix.SetNonblock(fd, true)); err != nil {
		return "", err
	}
	var left []byte
	buf := make([]byte, 256)
	for {
		n, err := unix.Read(fd, buf)
		switch {
		case errors.Is(err, unix.EINTR):
		case err == nil && n > 0:
			left = append(left, buf[:n]...)
		case err == nil || errors.Is(err, unix.EAGAIN):
			return string(left), unix.IoctlSetTermios(fd, writeTermios, old)
		default:
			return "", err
		}
	}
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
	textLimit = time.Minute      // of each wait for a text: a process can start slowly
	endLimit  = 10 * time.Second // of the wait for the end of the command
	pollEvery = 5 * time.Millisecond
)

// knollRun is a knoll process, or a shell that runs knoll, with its own terminal.
type knollRun struct {
	t      *testing.T
	user   *os.File    // the side of the user of the terminal
	before *term.State // of the terminal, before the command started
	pid    int
	ended  chan struct{}
	code   int    // after ended
	left   string // after ended: the input that knoll left in the terminal for its next reader

	mu  sync.Mutex
	out bytes.Buffer
}

// startKnoll runs knoll on a new terminal, with a new home and no other environment than env.
func startKnoll(t *testing.T, env []string, args ...string) *knollRun {
	t.Helper()
	return startOnTerminal(t, env, append([]string{os.Args[0]}, args...)...)
}

func startOnTerminal(t *testing.T, env []string, argv ...string) *knollRun {
	t.Helper()
	user, command := openPTY(t)
	reports, reportsEnd := testPipe(t)
	holdEnd, hold := testPipe(t)
	k := &knollRun{t: t, user: user, ended: make(chan struct{}), code: -1}
	k.before = k.state()
	home := tempDir(t)
	sh := exec.Command("/bin/sh", append([]string{"-c", shell, "sh"}, argv...)...)
	sh.Env = append([]string{asKnoll + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home, "KNOLL_HOME=" + home,
		"KNOLL_LISTEN=127.0.0.1:1", "KNOLL_SUDO=/nonexistent/knoll-test-sudo"}, env...)
	sh.Stdin, sh.Stdout, sh.Stderr = command, command, command
	sh.ExtraFiles = []*os.File{reportsEnd, holdEnd}
	sh.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := sh.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = reportsEnd.Close(), holdEnd.Close() // the shell has its own
	t.Cleanup(func() {
		_ = hold.Close()
		_ = sh.Wait()
	})
	if _, err := fmt.Fscanln(reports, &k.pid); err != nil {
		t.Fatal("no PID from the shell: ", err)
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
		defer close(k.ended)
		if _, err := fmt.Fscanln(reports, &k.code); err != nil {
			t.Error("no exit code from the shell: ", err)
			return
		}
		var err error
		if k.left, err = leftInput(int(command.Fd())); err != nil {
			t.Error("read the terminal: ", err)
		}
	}()
	t.Cleanup(func() {
		select {
		case <-k.ended:
		default:
			_ = unix.Kill(k.pid, unix.SIGKILL)
			<-k.ended
		}
	})
	return k
}

func testPipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.Close(), w.Close() })
	return r, w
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
	for end := time.Now().Add(textLimit); !ok(); time.Sleep(pollEvery) {
		if time.Now().After(end) {
			k.t.Fatalf("no %s in %s. Output: %q", what, textLimit, k.output())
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

// typesPart types a text without Enter, and waits until the terminal has it.
func (k *knollRun) typesPart(text string, hidden bool) {
	k.t.Helper()
	k.types(text)
	if hidden {
		time.Sleep(100 * time.Millisecond) // nothing shows that the kernel has it
		return
	}
	k.shows(text)
}

// signal sends s to knoll only.
func (k *knollRun) signal(s syscall.Signal) {
	k.t.Helper()
	if err := unix.Kill(k.pid, s); err != nil {
		k.t.Fatal(err)
	}
}

// endsWith checks the end of the command: in time, with this exit code, with the terminal as before, and with this
// input for the next reader of the terminal.
func (k *knollRun) endsWith(code int, left string) {
	k.t.Helper()
	select {
	case <-k.ended:
	case <-time.After(endLimit):
		k.t.Fatalf("the command still runs after %s. Output: %q", endLimit, k.output())
	}
	if k.code != code {
		k.t.Errorf("exit code %d, want %d. Output: %q", k.code, code, k.output())
	}
	if k.left != left {
		k.t.Errorf("the next reader of the terminal gets %q, want %q", k.left, left)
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

// countChanges gives a second address, in url, for the hub at hubURL.
func countChanges(t *testing.T, hubURL string) *changes {
	t.Helper()
	target, err := url.Parse(hubURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}
	c := &changes{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			c.mu.Lock()
			c.list = append(c.list, r.Method+" "+r.URL.Path)
			c.mu.Unlock()
		}
		proxy.ServeHTTP(w, r)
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

// A signal at a question ends the command at once. Nothing changes, the terminal is as before, and the text that the
// user typed without Enter does not go to the shell.
func TestSignalAtAQuestion(t *testing.T) {
	// Each command gives the URL of its hub, and its arguments. The last one is the flag for that URL.
	onRelay := func(args func(session string) []string) func(*testing.T) (string, []string) {
		return func(t *testing.T) (string, []string) {
			hub := relay(t)
			return hub.URL(), args(hub.Session("ann@example.com"))
		}
	}
	for _, tc := range []struct {
		name     string
		command  func(*testing.T) (hubURL string, args []string)
		question string
		hidden   bool
	}{
		{"confirm", func(t *testing.T) (string, []string) {
			hub := newHub(t)
			return hub.URL(), []string{"den", "rm", "dev", "--token", hub.Token, "--url"}
		}, "[y/N] ", false},
		{"node", func(t *testing.T) (string, []string) {
			hub := multiNodeHub(t)
			return hub.URL(), []string{"den", "create", "--kind", "shell", "--token", hub.Token, "--url"}
		}, "Node [1-2]: ", false},
		{"this machine or a team", func(t *testing.T) (string, []string) {
			return newImportHub(t, false, "ops").url, []string{"den", "create", "--kind", "shell", "--url"}
		}, "not usable now: sign in first\r\nNode [1-2]: ", false},
		{"prompt", onRelay(func(string) []string {
			return []string{"login", "--password", "--relay"}
		}), "Email: ", false},
		{"typed name", onRelay(func(session string) []string {
			return []string{"secret", "rm", "db", "--token", session, "--url"}
		}), "to confirm: ", false},
		{"password", onRelay(func(string) []string {
			return []string{"login", "--password", "--email", "ann@example.com", "--relay"}
		}), "Password for ann@example.com: ", true},
		{"secret value", onRelay(func(session string) []string {
			return []string{"secret", "set", "db", "--team", "anns-team", "--token", session, "--url"}
		}), "Value (hidden): ", true},
		{"passphrase", onRelay(func(session string) []string {
			return []string{"admin", "secrets", "unlock", "--token", session, "--url"}
		}), "(hidden): ", true},
	} {
		start := func(t *testing.T) (*knollRun, *changes) {
			hubURL, args := tc.command(t)
			seen := countChanges(t, hubURL)
			k := startKnoll(t, nil, append(args, seen.url)...)
			k.shows(tc.question)
			if tc.hidden {
				k.hidden()
			}
			return k, seen
		}
		t.Run(tc.name+"/Ctrl-C", func(t *testing.T) {
			t.Parallel()
			k, seen := start(t)
			k.typesPart("hunter2", tc.hidden)
			k.types(ctrlC)
			k.endsWith(130, "")
			k.shows("\r\nknoll: ")
			seen.want(t)
			if tc.hidden && strings.Contains(k.output(), "hunter2") {
				t.Errorf("the terminal shows the hidden text: %q", k.output())
			}
		})
		t.Run(tc.name+"/SIGTERM", func(t *testing.T) {
			t.Parallel()
			k, seen := start(t)
			k.typesPart("hunter2", tc.hidden)
			k.signal(syscall.SIGTERM)
			k.endsWith(143, "")
			k.shows("\r\nknoll: ")
			seen.want(t)
			if tc.hidden && strings.Contains(k.output(), "hunter2") {
				t.Errorf("the terminal shows the hidden text: %q", k.output())
			}
		})
	}
}

// A paste can have Ctrl-C and an answer in one block. The answer never counts.
func TestAnswerTogetherWithCtrlC(t *testing.T) {
	hub := newHub(t)
	seen := countChanges(t, hub.URL())
	for range 10 {
		k := startKnoll(t, nil, "den", "--url", seen.url, "--token", hub.Token, "rm", "dev")
		k.shows("[y/N] ")
		k.types(ctrlC + "y\n")
		select {
		case <-k.ended:
		case <-time.After(endLimit):
			t.Fatalf("the command still runs. Output: %q", k.output())
		}
		if k.code != 130 {
			t.Errorf("exit code %d, want 130. Output: %q", k.code, k.output())
		}
		seen.want(t)
		if t.Failed() {
			return // the den is gone
		}
	}
}

// Answers at a terminal stay as they are: "no" has exit code 1, and a hidden value arrives complete.
func TestAnswersAtATerminal(t *testing.T) {
	t.Run("no", func(t *testing.T) {
		t.Parallel()
		hub := newHub(t)
		seen := countChanges(t, hub.URL())
		for _, answer := range []string{"n\n", "\n", "\x04"} {
			k := startKnoll(t, nil, "den", "--url", seen.url, "--token", hub.Token, "rm", "dev")
			k.shows("[y/N] ")
			k.types(answer)
			k.endsWith(1, "")
		}
		k := startKnoll(t, nil, "den", "--url", seen.url, "--token", hub.Token, "rm", "dev")
		k.shows("[y/N] ")
		k.types("n\nnext") // the text for the next reader stays
		k.endsWith(1, "next")
		seen.want(t)
	})
	t.Run("hidden value", func(t *testing.T) {
		t.Parallel()
		hub := relay(t)
		team := hub.AddTeam("ops", "ann@example.com")
		k := startKnoll(t, nil, "secret", "--url", hub.URL(), "--token", hub.Session("ann@example.com"), "--team", team, "set", "db")
		k.shows("Value (hidden): ")
		k.hidden()
		k.types(" gün x\x7fy \nnext")
		k.endsWith(0, "next")
		if v, _ := hub.SecretValue(team, "db"); string(v) != " gün y " {
			t.Errorf("value %q", v)
		}
		if strings.Contains(k.output(), "gün") {
			t.Errorf("the terminal shows the value: %q", k.output())
		}
	})
	t.Run("email, then password", func(t *testing.T) {
		t.Parallel()
		hub := relay(t)
		k := startKnoll(t, nil, "login", "--relay", hub.URL(), "--password")
		k.shows("Email: ")
		k.types("ann@example.com\n")
		k.shows("Password for ann@example.com: ")
		k.hidden()
		k.types("password1\n")
		k.endsWith(0, "")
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
			t.Parallel()
			hub := newHub(t)
			hub.SetEngines("n1", []model.Engine{
				{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: model.EngineNotInstalled, Actions: []string{model.EngineActionInstall, model.EngineActionCancel}},
			})
			hub.KeepEnginesBusy()
			seen := countChanges(t, hub.URL())
			k := startKnoll(t, nil, "runtime", "--url", seen.url, "--token", hub.Token, "install", "builtin")
			k.shows("builtin: installing")
			k.types(ctrlC)
			k.shows("Downloads stay for the next try. [y/N] ")
			tc.end(k)
			k.endsWith(tc.code, "")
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

// The shell shows the input after Ctrl-Z, and while a command runs in the background. A hidden question hides it after fg.
func TestHiddenQuestionAfterFg(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("this test needs bash for Ctrl-Z and fg")
	}
	const ready = "ready> "
	for name, tc := range map[string]struct {
		start string
		types string
		code  int
		value string
	}{
		"Ctrl-Z, value":      {"", "hunter2\n", 0, "hunter2"},
		"Ctrl-Z, Ctrl-C":     {"", "hunter2" + ctrlC, 130, ""},
		"background, value":  {" &", "hunter2\n", 0, "hunter2"},
		"background, Ctrl-C": {" &", "hunter2" + ctrlC, 130, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hub := relay(t)
			team := hub.AddTeam("ops", "ann@example.com")
			script := filepath.Join(tempDir(t), "ask")
			line := "exec '" + strings.Join([]string{os.Args[0], "secret", "--url", hub.URL(), "--token",
				hub.Session("ann@example.com"), "--team", team, "set", "db"}, "' '") + "'\n"
			if err := os.WriteFile(script, []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			k := startOnTerminal(t, []string{"ASK=" + script}, bash, "--norc", "--noprofile", "--noediting", "-i")
			prompts := 0
			prompt := func() {
				t.Helper()
				prompts++
				k.until("prompt of the shell", func() bool { return strings.Count(k.output(), ready) >= prompts })
			}
			k.types("PS1='rea''dy> '\n") // not the text of the prompt, because the terminal shows it
			prompt()
			k.types("sh \"$ASK\"" + tc.start + "\n")
			k.shows("Value (hidden): ")
			if tc.start != "" {
				prompt()
				k.until("stop of the background job", func() bool {
					if !reflect.DeepEqual(k.state(), k.before) {
						t.Skip("this kernel lets a background job change and read the terminal (gVisor), so fg has nothing to continue")
					}
					k.types("jobs\n")
					prompt()
					return strings.Contains(k.output(), "Stopped")
				})
				k.types("fg\n")
			}
			k.hidden()
			for range 2 {
				k.types("\x1a")
				prompt()
				if !reflect.DeepEqual(k.state(), k.before) {
					t.Fatal("the shell did not show the input again: this test shows nothing")
				}
				k.types("fg\n")
				k.hidden()
			}
			k.types(tc.types)
			prompt()
			k.types("exit\n") // with the exit code of knoll. After such an end, bash keeps the state that knoll left
			k.endsWith(tc.code, "")
			if strings.Contains(k.output(), "hunter2") {
				t.Errorf("the terminal shows the value: %q", k.output())
			}
			if v, _ := hub.SecretValue(team, "db"); string(v) != tc.value {
				t.Errorf("value %q, want %q", v, tc.value)
			}
		})
	}
}

// startSudo runs a setup of the root helper with script as sudo, and waits for its password question.
func startSudo(t *testing.T, script string) *knollRun {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root needs no sudo")
	}
	dir := tempDir(t)
	sudo := filepath.Join(dir, "sudo")
	script = "#!/bin/sh\n[ \"$1\" = -n ] && exit 1\n" + script
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	k := startKnoll(t, []string{"KNOLL_SUDO=" + sudo}, "root-helper", "setup", "--config", filepath.Join(dir, "config"),
		"--socket", filepath.Join(dir, "socket"), "--exe", filepath.Join(dir, "helper"), "--service", "knoll-test")
	k.shows("Password: ")
	k.hidden()
	return k
}

// partsStay is the text after a sudo that failed: knoll does not know if the root step began.
const partsStay = "Parts of the root helper can be there. To see if it answers, run: knoll root-helper status\r\n"

// sudo asks for the password in the terminal of knoll. A signal there ends knoll as at its own questions.
func TestSignalAtThePasswordOfSudo(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*knollRun)
		code int
	}{
		"Ctrl-C":  {func(k *knollRun) { k.types(ctrlC) }, 130},
		"SIGTERM": {func(k *knollRun) { k.signal(syscall.SIGTERM) }, 143},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// It has no trap: the signal leaves the terminal without echo.
			k := startSudo(t, "stty -echo\nprintf 'Password: '\nread -r _\n")
			k.typesPart("hunter2", true)
			tc.end(k)
			k.endsWith(tc.code, "")
			k.shows("\r\nknoll: ")
			k.shows(partsStay)
		})
	}
}

// Knoll cannot end a sudo that runs as root. It then waits for sudo, and the password stays hidden.
func TestSignalThatDoesNotEndSudo(t *testing.T) {
	const isSetUp = "the root helper is set up\r\n"
	for name, tc := range map[string]struct {
		signal   func(*knollRun)
		sudoExit string
		code     int
	}{
		"Ctrl-C, sudo is successful":  {func(k *knollRun) { k.types(ctrlC) }, "0", 130},
		"SIGTERM, sudo is successful": {func(k *knollRun) { k.signal(syscall.SIGTERM) }, "0", 143},
		"SIGTERM, sudo fails":         {func(k *knollRun) { k.signal(syscall.SIGTERM) }, "1", 143},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := startSudo(t, "trap '' INT TERM\nstty -echo\nprintf 'Password: '\nread -r _\necho ROOT STEP\nexit "+tc.sudoExit+"\n")
			tc.signal(k)
			k.shows("sudo still runs")
			if reflect.DeepEqual(k.state(), k.before) {
				t.Error("the terminal shows the password while sudo asks for it")
			}
			k.types("password1\nhunter2")
			k.endsWith(tc.code, "")
			k.shows("\r\nknoll: ")
			out := k.output()
			if strings.Contains(out, "password1") || !strings.Contains(out, "ROOT STEP") {
				t.Errorf("output %q", out)
			}
			if got, want := strings.Contains(out, isSetUp), tc.sudoExit == "0"; got != want {
				t.Errorf("%q in the output: %v, want %v. Output: %q", isSetUp, got, want, out)
			}
			if got, want := strings.Contains(out, partsStay), tc.sudoExit != "0"; got != want {
				t.Errorf("%q in the output: %v, want %v. Output: %q", partsStay, got, want, out)
			}
		})
	}
}
