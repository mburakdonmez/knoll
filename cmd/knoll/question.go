package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/mburakdonmez/knoll/internal/roothelper"
	"github.com/mburakdonmez/knoll/internal/tty"
)

// Exit codes of a command that a signal ended at a question: 128 and the number of the signal.
const (
	exitInterrupted = 130 // Ctrl-C
	exitTerminated  = 143 // SIGTERM
)

// answerGap is how long an answer waits for a signal before it counts. The terminal sends the signal of a Ctrl-C before
// it gives the line after it, but the signal can arrive later than the line.
const answerGap = 50 * time.Millisecond

// signalError ends the command after the signal s at a question. text is the error that the user sees.
func signalError(s os.Signal, text string) error {
	code := exitInterrupted
	if s == syscall.SIGTERM {
		code = exitTerminated
	}
	return &exitError{code: code, err: errors.New(text)}
}

// endedBy is the signal that ended ctx, or nil. The cause that signal.NotifyContext sets starts with its name.
func endedBy(ctx context.Context) os.Signal {
	if err := context.Cause(ctx); err != nil {
		for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
			if strings.HasPrefix(err.Error(), s.String()) {
				return s
			}
		}
	}
	return nil
}

// contextOf is the context of cmd. It ends on Ctrl-C or SIGTERM (main).
func contextOf(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

// inputIsTerminal reports whether the command reads from a terminal.
func inputIsTerminal(cmd *cobra.Command) bool {
	f, ok := cmd.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// lineReaders keeps one buffered reader per input so several questions share it.
var lineReaders = map[io.Reader]*bufio.Reader{}

func lineReader(cmd *cobra.Command, in io.Reader) *bufio.Reader {
	key := cmd.InOrStdin()
	r, ok := lineReaders[key]
	if !ok {
		r = bufio.NewReader(in)
		lineReaders[key] = r
	}
	return r
}

// typed is what a read of a line gave. err is set when the input ended before the line.
type typed struct {
	line []byte
	err  error
}

func (a typed) text() ([]byte, error) {
	if a.err != nil && !errors.Is(a.err, io.EOF) {
		return nil, a.err
	}
	if a.err != nil && len(a.line) == 0 {
		return nil, errors.New("no input on stdin")
	}
	return bytes.TrimRight(a.line, "\r\n"), nil
}

func readTyped(r *bufio.Reader) typed {
	line, err := r.ReadBytes('\n')
	return typed{line, err}
}

// readHidden reads a line byte by byte, so that the shared line reader does not get a secret.
func readHidden(in io.Reader) typed {
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := in.Read(buf)
		switch {
		case n == 0 && err != nil:
			return typed{line, err}
		case n == 0:
		case buf[0] == tty.HiddenLineEnd:
			return typed{line, nil}
		case buf[0] == '\r' || buf[0] == '\n':
		case buf[0] == '\b': // the Windows console leaves this key to the reader
			_, size := utf8.DecodeLastRune(line)
			line = line[:len(line)-size]
		case buf[0] == 0x7f && runtime.GOOS == "windows": // Ctrl+Backspace there: the word before the cursor, up to a blank
			line = bytes.TrimRight(line, " \t")
			line = line[:bytes.LastIndexAny(line, " \t")+1]
		default:
			line = append(line, buf[0])
		}
	}
}

// readLine reads one line of an input that is not a terminal.
func readLine(cmd *cobra.Command) (string, error) {
	line, err := readTyped(lineReader(cmd, newInput(contextOf(cmd), cmd))).text()
	return string(line), err
}

// readAnswer reads the answer to a question, without echo when hidden is true. Every question goes through it.
//
// Ctrl-C or SIGTERM ends the question at once, with the exit code in the error. A signal that ended ctx before the
// question counts too, and an answer never wins against a signal. The terminal is then as before the question, without
// the input that waits there. Only a hidden question changes the state of the terminal. The read cannot stop, so it goes
// on in the background until the process ends. It never changes the terminal.
func readAnswer(ctx context.Context, cmd *cobra.Command, hidden bool) ([]byte, error) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	defer context.AfterFunc(ctx, func() {
		if s := endedBy(ctx); s != nil {
			select {
			case sig <- s:
			default: // sig has it already
			}
		}
	})()

	in := cmd.InOrStdin()
	var terminal *tty.State // only a hidden question changes it
	resumed := make(chan os.Signal, 1)
	if hidden {
		notifyResume(resumed) // before the input is hidden, so that no resume is lost
		defer signal.Stop(resumed)
		for {
			err := tty.WaitForeground(in)
			if err == nil {
				terminal, err = tty.Save(in)
			}
			if err == nil {
				err = terminal.HideInput()
			}
			if err == nil {
				break
			}
			s := signalWith(sig, nil)
			if s == nil && errors.Is(err, syscall.EINTR) {
				continue // on macOS, fg and bg give this error to a background job
			}
			sayln(cmd.ErrOrStderr())
			if s != nil {
				return nil, signalError(s, "canceled")
			}
			return nil, err
		}
	}
	var a typed
	s := endedBy(ctx)
	if s == nil {
		got := make(chan typed, 1)
		if hidden {
			go func() { got <- readHidden(in) }()
		} else {
			r := lineReader(cmd, in)
			go func() { got <- readTyped(r) }()
		}
		for open := true; open; {
			select {
			case s = <-sig:
				open = false
			case a = <-got:
				s = signalWith(sig, a.err)
				open = false
			case <-resumed: // the shell showed the input again
				_ = terminal.HideInput() // when it stops this process again, the next resume repeats it
			}
		}
	}
	if hidden {
		terminal.Restore(s != nil)
	} else if s != nil {
		tty.DropInput(in)
	}
	if hidden || s != nil {
		sayln(cmd.ErrOrStderr()) // the cursor is still in the line of the question
	}
	if s == nil {
		return a.text()
	}
	clear(a.line)
	return nil, signalError(s, "canceled")
}

// signalWith is the signal that came with the end of a read, or nil. On Windows, Ctrl-C ends the read of the
// console before the signal arrives, so a read that ended without a line waits longer.
func signalWith(sig <-chan os.Signal, readErr error) os.Signal {
	wait := answerGap
	if readErr != nil {
		wait = max(wait, signalDelay)
	}
	select {
	case s := <-sig:
		return s
	case <-time.After(wait):
		return nil
	}
}

// sudoError is err of a setup of the root helper. A signal while sudo has the terminal ends the command as at a
// question of Knoll.
func sudoError(ctx context.Context, err error) error {
	s := endedBy(ctx)
	switch {
	case s == nil:
	case errors.Is(err, roothelper.ErrQuestionEnded):
		return signalError(s, "canceled. Parts of the root helper can be there. To see if it answers, run: knoll root-helper status")
	case errors.Is(err, roothelper.ErrEndedAfterSetup):
		return signalError(s, "canceled, but sudo was successful: the root helper is set up")
	}
	return err
}
