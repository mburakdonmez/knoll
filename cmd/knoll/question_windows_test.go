package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/mburakdonmez/knoll/internal/tty"
)

// The keys as a terminal sends them to a console of Windows.
const (
	ctrlC         = "\x03"
	backspace     = "\x7f"
	ctrlBackspace = "\x08"
)

// Knoll asks on a real console (ConPTY), in a process of its own, as a user sees it.
func TestQuestionsOnWindowsConsole(t *testing.T) {
	login := []string{"login", "--password", "--email", "ann@example.com", "--relay"}
	remove := []string{"team", "rm", "crew", "--token", "ws_test", "--url"}
	input := []string{"den", "input", "dev", "type", "--file", "-", "--token", "ws_test", "--url"}
	for _, tc := range []struct {
		name     string
		args     []string
		typed    string // before the question: the console shows it only when the command reads
		question string // hidden when it is the password
		keys     string
		code     int      // docs/cli.md, "Questions"
		requests []string // at the relay
		password string
	}{
		{"Backspace", login, "", "ann@example.com:", "secrex" + backspace + "t\r", 0, []string{"POST /api/v1/auth/login"}, "secret"},
		{"Backspace after a character outside ASCII", login, "", "ann@example.com:", "secre\u00e9" + backspace + "t\r", 0, []string{"POST /api/v1/auth/login"}, "secret"},
		{"Ctrl+Backspace", login, "", "ann@example.com:", "my wrong" + ctrlBackspace + "secret\r", 0, []string{"POST /api/v1/auth/login"}, "my secret"},
		{"Ctrl-C at a hidden question", login, "", "ann@example.com:", "secre" + ctrlC, 130, nil, ""},
		{"Ctrl-C at a [y/N] question", remove, "", "[y/N]", "y" + ctrlC, 130, nil, ""},
		{"Ctrl-C while a command reads its input", input, "half", "half", ctrlC, 130, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := newTestRelay(t)
			hidden := tc.question == "ann@example.com:"
			c := startConsole(t, append(slices.Clone(tc.args), relay.url))
			c.types(tc.typed)
			c.shows(tc.question)
			if hidden {
				c.reports("hidden")
			}
			c.types(tc.keys)
			end := c.reports("ended")
			var code int
			var before, after uint32
			if _, err := fmt.Sscan(end, &code, &before, &after); err != nil {
				t.Fatalf("report %q: %v", end, err)
			}
			if code != tc.code {
				t.Errorf("exit code %d, want %d. Screen: %q", code, tc.code, c.screen())
			}
			if after != before {
				t.Errorf("the console mode is 0x%x, before the command it was 0x%x", after, before)
			}
			relay.mu.Lock()
			defer relay.mu.Unlock()
			if !slices.Equal(relay.changes, tc.requests) || relay.password != tc.password {
				t.Errorf("requests %q, password %+q, want %q, %+q", relay.changes, relay.password, tc.requests, tc.password)
			}
			if hidden && strings.Contains(c.screen(), "secre") {
				t.Errorf("the console shows the password: %q", c.screen())
			}
		})
	}
}

// Ctrl+Backspace deletes the word before the cursor, up to a blank.
func TestDeleteWordOnWindows(t *testing.T) {
	for typed, want := range map[string]string{
		"secret\x7f": "", "\x7fa": "a", "one two\x7f": "one ", "one two \x7f": "one ", "one two\x7f\x7fx": "x", "\u00e9 \u00e9\x7fa": "\u00e9 a",
	} {
		if a := readHidden(strings.NewReader(typed + string(rune(tty.HiddenLineEnd)))); a.err != nil || string(a.line) != want {
			t.Errorf("%+q gives %+q, %v, want %+q", typed, a.line, a.err, want)
		}
	}
}

// testRelay accepts each request, and records the ones that can change something.
type testRelay struct {
	url string

	mu       sync.Mutex
	changes  []string
	password string // of the last login
}

func newTestRelay(t *testing.T) *testRelay {
	t.Helper()
	r := &testRelay{}
	s := httptest.NewServer(r)
	t.Cleanup(s.Close)
	r.url = s.URL
	return r
}

func (r *testRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.Method != http.MethodGet {
		r.changes = append(r.changes, req.Method+" "+req.URL.Path)
	}
	user := map[string]any{"id": "u1", "email": "ann@example.com", "email_verified": true}
	answer := map[string]any{"context": "relay", "user": user, "version": "0.0.0"}
	if req.URL.Path == "/api/v1/auth/login" {
		var in struct{ Password string }
		_ = json.NewDecoder(req.Body).Decode(&in)
		r.password = in.Password
		answer = map[string]any{"token": "ws_test", "user": user, "expires_at": time.Now().Add(time.Hour).UTC()}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

// console is a pseudo console with a shell that runs knoll. The test is its terminal: it types and reads the screen.
type console struct {
	t      *testing.T
	in     *os.File
	report *bufio.Reader // from the shell
	conn   net.Conn

	mu  sync.Mutex
	out []byte
	got chan struct{} // more output
}

func startConsole(t *testing.T, args []string) *console {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	home := t.TempDir()
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "KNOLL_") {
			env = append(env, e)
		}
	}
	env = append(env, asShell+"="+l.Addr().String(), asKnoll+"=1", "KNOLL_HOME="+home, "KNOLL_LISTEN=127.0.0.1:1")

	var inRead, inWrite, outRead, outWrite, pty windows.Handle
	if err := errors.Join(windows.CreatePipe(&inRead, &inWrite, nil, 0), windows.CreatePipe(&outRead, &outWrite, nil, 0)); err != nil {
		t.Fatal(err)
	}
	err = windows.CreatePseudoConsole(windows.Coord{X: 200, Y: 50}, inRead, outWrite, 0, &pty)
	windows.CloseHandle(inRead) // the pseudo console has its own
	windows.CloseHandle(outWrite)
	c := &console{t: t, in: os.NewFile(uintptr(inWrite), "console input"), got: make(chan struct{}, 1)}
	out := os.NewFile(uintptr(outRead), "console output")
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() { defer close(read); c.read(out) }()
	shell, err := startIn(pty, append([]string{os.Args[0]}, args...), env)
	t.Cleanup(func() {
		if err == nil {
			if ev, werr := windows.WaitForSingleObject(shell, 10_000); werr != nil || ev != windows.WAIT_OBJECT_0 {
				t.Error("the shell of the console did not end")
				_ = windows.TerminateProcess(shell, 1)
			}
			windows.CloseHandle(shell)
		}
		windows.ClosePseudoConsole(pty) // it ends the output, and each process that is still in the console
		<-read
		_, _ = c.in.Close(), out.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = l.(*net.TCPListener).SetDeadline(time.Now().Add(waitLimit))
	if c.conn, err = l.Accept(); err != nil {
		t.Fatalf("no report from the shell: %v. Screen: %q", err, c.screen())
	}
	t.Cleanup(func() { _ = c.conn.Close() }) // before the end of the console: the shell waits for it
	c.report = bufio.NewReader(c.conn)
	return c
}

// startIn starts argv in the pseudo console pty.
func startIn(pty windows.Handle, argv, env []string) (windows.Handle, error) {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, err
	}
	defer attrs.Delete()
	value := *(*unsafe.Pointer)(unsafe.Pointer(&pty)) // the value of this attribute is the handle itself
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, value, unsafe.Sizeof(pty)); err != nil {
		return 0, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES // empty handles: else the process takes the ones of the test
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return 0, err
	}
	block := utf16.Encode([]rune(strings.Join(env, "\x00") + "\x00\x00"))
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		&block[0], nil, &si.StartupInfo, &pi); err != nil {
		return 0, err
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}

// read collects the output. It answers the question of the console for the type of its terminal: Windows Server 2025
// waits for this answer.
func (c *console) read(out *os.File) {
	buf := make([]byte, 4096)
	for answered := false; ; {
		n, err := out.Read(buf)
		c.mu.Lock()
		c.out = append(c.out, buf[:n]...)
		asks := !answered && strings.Contains(string(c.out), "\x1b[c")
		c.mu.Unlock()
		if asks {
			answered = true
			_, _ = c.in.WriteString("\x1b[?1;0c")
		}
		select {
		case c.got <- struct{}{}:
		default:
		}
		if err != nil {
			return
		}
	}
}

func (c *console) screen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.out)
}

// shows waits for a text without spaces: the console can write a space as a move of the cursor.
func (c *console) shows(text string) {
	c.t.Helper()
	limit := time.After(waitLimit)
	for !strings.Contains(c.screen(), text) {
		select {
		case <-c.got:
		case <-limit:
			c.t.Fatalf("no text %q. Screen: %q", text, c.screen())
		}
	}
}

func (c *console) types(keys string) {
	c.t.Helper()
	if _, err := c.in.WriteString(keys); err != nil {
		c.t.Fatal(err)
	}
}

// reports waits for the next line of the shell, which must start with what, and gives the rest of it.
func (c *console) reports(what string) string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(waitLimit))
	line, err := c.report.ReadString('\n')
	rest, ok := strings.CutPrefix(line, what)
	if !ok {
		c.t.Fatalf("the shell reports %q (%v), want %q. Screen: %q", line, err, what, c.screen())
	}
	return rest
}

// consoleShell runs the arguments of this process as knoll, as a shell in the console does. It reports when the console
// stops to show the input, and at the end the exit code of knoll and the mode of the console before and after it.
func consoleShell(report string) int {
	conn, err := net.Dial("tcp", report)
	if err != nil {
		return 1
	}
	fail := func(err error) int {
		fmt.Fprintf(conn, "error: %v\n", err)
		return 1
	}
	signal.Notify(make(chan os.Signal, 1), os.Interrupt) // Ctrl-C goes to each process of the console: only knoll ends
	// A process takes the state "ignore Ctrl-C" from its parent, and the programs of a CI job can have it.
	if r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler").Call(0, 0); r == 0 {
		return fail(err)
	}
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return fail(err)
	}
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		return fail(err)
	}
	var before, after uint32
	if err := windows.GetConsoleMode(windows.Handle(in.Fd()), &before); err != nil {
		return fail(err)
	}
	knoll := exec.Command(os.Args[0], os.Args[1:]...)
	knoll.Env = append(os.Environ(), asShell+"=")
	knoll.Stdin, knoll.Stdout, knoll.Stderr = in, out, out
	if err := knoll.Start(); err != nil {
		return fail(err)
	}
	ended := make(chan struct{})
	go func() { _ = knoll.Wait(); close(ended) }()
	for hidden := false; ; {
		select {
		case <-ended:
			if err := windows.GetConsoleMode(windows.Handle(in.Fd()), &after); err != nil {
				return fail(err)
			}
			fmt.Fprintf(conn, "ended %d %d %d\n", knoll.ProcessState.ExitCode(), before, after)
			_, _ = conn.Read(make([]byte, 1)) // until the test read the screen
			return 0
		case <-time.After(5 * time.Millisecond): // no event tells of a new mode
			var mode uint32
			if err := windows.GetConsoleMode(windows.Handle(in.Fd()), &mode); err == nil && !hidden && mode&windows.ENABLE_ECHO_INPUT == 0 {
				hidden = true
				fmt.Fprintln(conn, "hidden")
			}
		}
	}
}
