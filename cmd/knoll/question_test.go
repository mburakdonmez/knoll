package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// askingCommand is a command with the context ctx that reads its answers from in.
func askingCommand(ctx context.Context, in io.Reader) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetIn(in)
	cmd.SetErr(io.Discard)
	return cmd
}

// wantExitCode calls ask, which must end in time with this exit code.
func wantExitCode(t *testing.T, code int, ask func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- ask() }()
	select {
	case err := <-done:
		if ee, ok := errors.AsType[*exitError](err); !ok || ee.code != code {
			t.Fatalf("got %v, want the exit code %d", err, code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the question waits for an answer after the interrupt")
	}
}

// A command can miss the Ctrl-C that comes just before its question. The question then ends at once. Only
// the cancel question waits, because that Ctrl-C is the reason for it.
func TestCtrlCBeforeTheQuestion(t *testing.T) {
	onTerminal(t)
	catchInterrupts(t)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	interruptSelf(t)
	<-ctx.Done()

	for range 100 { // an answer that is ready does not win
		ready := strings.NewReader("y\n")
		wantExitCode(t, exitInterrupted, func() error { return confirm(askingCommand(ctx, ready), false, "Continue?") })
		if ready.Len() != 2 {
			t.Fatal("the question took the answer")
		}
	}

	in, _, _ := waitingInput(t)
	wantExitCode(t, exitInterrupted, func() error { return confirm(askingCommand(ctx, in), false, "Continue?") })

	in, typed, asked := waitingInput(t)
	go func() {
		<-asked
		_, _ = io.WriteString(typed, "y\n")
	}()
	next, stopNext := nextSignal(ctx)
	defer stopNext()
	if yes, err := askCancel(next, askingCommand(ctx, in), "Cancel?"); !yes || err != nil {
		t.Fatalf("the cancel question gave %v, %v", yes, err)
	}
}

// On macOS, a signal ends the step that hides the input of a background job. The signal counts, not the error.
func TestSignalWhileTheInputCannotHide(t *testing.T) {
	catchInterrupts(t)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	noTerminal := strings.NewReader("")
	var out strings.Builder
	ask := func(ctx context.Context) error {
		cmd := askingCommand(ctx, noTerminal)
		cmd.SetErr(&out)
		_, err := readAnswer(ctx, cmd, true)
		return err
	}
	if err := ask(ctx); err == nil || out.String() != "\n" {
		t.Errorf("without a signal: %v, output %q", err, out.String())
	}
	interruptSelf(t)
	<-ctx.Done()
	out.Reset()
	wantExitCode(t, exitInterrupted, func() error { return ask(ctx) })
	if out.String() != "\n" {
		t.Errorf("output %q, want a new line", out.String())
	}
}

// signalFirst is a terminal that gets Ctrl-C and an answer together: it sends the signal, then it gives the line.
type signalFirst struct{ signal func() }

func (in *signalFirst) Read(p []byte) (int, error) {
	in.signal()
	return copy(p, "y\n"), nil
}

func TestAnswerAfterCtrlCDoesNotCount(t *testing.T) {
	onTerminal(t)
	catchInterrupts(t)
	for range 100 {
		in := &signalFirst{func() { interruptSelf(t) }}
		wantExitCode(t, exitInterrupted, func() error { return confirm(askingCommand(context.Background(), in), false, "Continue?") })
	}
}

// endsFirst is a Windows console: Ctrl-C ends the read before the signal arrives.
type endsFirst struct{ signal func() }

func (in *endsFirst) Read([]byte) (int, error) {
	time.AfterFunc(50*time.Millisecond, in.signal)
	return 0, io.EOF
}

func TestCtrlCThatEndsTheReadFirst(t *testing.T) {
	onTerminal(t)
	catchInterrupts(t)
	old := signalDelay
	t.Cleanup(func() { signalDelay = old })

	signalDelay = 10 * time.Second
	in := &endsFirst{func() { interruptSelf(t) }}
	wantExitCode(t, exitInterrupted, func() error { return confirm(askingCommand(context.Background(), in), false, "Continue?") })

	// The end of the input without a signal is an error as before.
	signalDelay = time.Millisecond
	err := confirm(askingCommand(context.Background(), &endsFirst{func() {}}), false, "Continue?")
	if ee, ok := errors.AsType[*exitError](err); err == nil || ok {
		t.Fatalf("got %v, exit error %v", err, ee)
	}
}
