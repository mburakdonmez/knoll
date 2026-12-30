//go:build darwin || linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// readAll waits until the command read all that f has.
func readAll(t *testing.T, f *os.File) {
	t.Helper()
	for end := time.Now().Add(textLimit); ; time.Sleep(pollEvery) {
		n, err := unix.IoctlGetInt(int(f.Fd()), unreadBytes)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the command did not read its input in %s", textLimit)
		}
	}
}

// A signal ends a command that reads its input from a terminal, and nothing changes in the den or on the node.
func TestSignalWhileACommandReadsATerminal(t *testing.T) {
	for name, c := range readsInput {
		for sig, code := range map[string]int{"Ctrl-C": exitInterrupted, "SIGTERM": exitTerminated} {
			t.Run(name+"/"+sig, func(t *testing.T) {
				t.Parallel()
				h := inputHub(t)
				k := startKnoll(t, nil, inputArgs(c.args, h.url)...)
				k.types("abc\n")
				k.shows("abc\r\n")
				readAll(t, k.stdin)
				k.typesPart("def", false)
				if sig == "Ctrl-C" {
					k.types(ctrlC)
				} else {
					k.signal(syscall.SIGTERM)
				}
				k.endsWith(code, "")
				k.shows("\r\nknoll: ")
				if got := c.sent(h); got != "" {
					t.Errorf("the node took %q", got)
				}
			})
		}
	}
}

// Ctrl-D ends the input at a terminal. The command then sends all of it.
func TestInputAtATerminal(t *testing.T) {
	for name, c := range readsInput {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := inputHub(t)
			k := startKnoll(t, nil, inputArgs(c.args, h.url)...)
			k.types("abc\ndef\n")
			k.shows("def\r\n")
			readAll(t, k.stdin) // the limit of endsWith is not for a slow start
			k.types("\x04")
			k.endsWith(0, "")
			if got := strings.TrimPrefix(c.sent(h), "cat: "); got != "abc\ndef\n" {
				t.Errorf("the node took %q. Output: %q", got, k.output())
			}
		})
	}
}

// A signal also ends a command that waits for more from a pipe.
func TestSignalWhileACommandReadsAPipe(t *testing.T) {
	type command struct {
		start func(t *testing.T) (args []string, nothing func(t *testing.T))
	}
	commands := map[string]command{}
	for name, c := range readsInput {
		commands[name] = command{func(t *testing.T) ([]string, func(*testing.T)) {
			h := inputHub(t)
			return inputArgs(c.args, h.url), func(t *testing.T) {
				if got := c.sent(h); got != "" {
					t.Errorf("the node took %q", got)
				}
			}
		}}
	}
	for name, args := range map[string]func(session string) []string{
		"secret set": func(s string) []string {
			return []string{"secret", "set", "db", "--team", "anns-team", "--token", s, "--url"}
		},
		"admin unlock": func(s string) []string { return []string{"admin", "secrets", "unlock", "--token", s, "--url"} },
		"login":        func(string) []string { return []string{"login", "--password", "--email", "ann@example.com", "--relay"} },
	} {
		commands[name] = command{func(t *testing.T) ([]string, func(*testing.T)) {
			hub := relay(t)
			seen := countChanges(t, hub.URL())
			return append(args(hub.Session("ann@example.com")), seen.url), func(t *testing.T) { seen.want(t) }
		}}
	}
	for name, c := range commands {
		for sig, code := range map[os.Signal]int{os.Interrupt: exitInterrupted, syscall.SIGTERM: exitTerminated} {
			t.Run(name+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()
				args, nothing := c.start(t)
				r, w := testPipe(t)
				home := tempDir(t)
				knoll := exec.Command(os.Args[0], args...)
				knoll.Env = []string{asKnoll + "=1", "PATH=" + os.Getenv("PATH"), "HOME=" + home, "KNOLL_HOME=" + home, "KNOLL_LISTEN=127.0.0.1:1"}
				var out bytes.Buffer
				knoll.Stdin, knoll.Stdout, knoll.Stderr = r, &out, &out
				if err := knoll.Start(); err != nil {
					t.Fatal(err)
				}
				ended := make(chan struct{})
				go func() { defer close(ended); _ = knoll.Wait() }()
				t.Cleanup(func() {
					select {
					case <-ended:
					default:
						_ = knoll.Process.Kill()
						<-ended
					}
				})
				if _, err := w.WriteString("a long passphrase"); err != nil {
					t.Fatal(err)
				}
				readAll(t, r)
				if err := knoll.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
				select {
				case <-ended:
				case <-time.After(endLimit):
					t.Fatalf("the command still runs after %s", endLimit)
				}
				if got := knoll.ProcessState.ExitCode(); got != code {
					t.Errorf("exit code %d, want %d. Output: %q", got, code, out.String())
				}
				nothing(t)
			})
		}
	}
}
