package main

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/tty"
)

// inputGap is how long the end of a pipe waits for a signal before it counts. In a pipeline, Ctrl-C can end the program
// before knoll first. Tests change it.
var inputGap = answerGap

// signalInput is the input of a command until Ctrl-C or SIGTERM ends ctx. Then each read gives the error of signalError
// at once, so an upload breaks off and does not look complete. Questions have readAnswer.
//
// A read of a terminal or a pipe cannot stop, so it goes on in the background until the process ends. It has its own
// buffer: the caller can use its buffer again after the signal.
type signalInput struct {
	ctx context.Context
	cmd *cobra.Command
	in  io.Reader
	tty bool
	gap time.Duration
	buf []byte
	err error // of each read after the end

	complete atomic.Bool // the command got all of the input
}

func newInput(ctx context.Context, cmd *cobra.Command) *signalInput {
	r := &signalInput{ctx: ctx, cmd: cmd, in: cmd.InOrStdin(), tty: inputTTY(cmd), gap: inputGap}
	if r.tty {
		r.gap = max(answerGap, signalDelay) // on Windows, Ctrl-C ends the read of the console before the signal arrives
	} else if f, ok := r.in.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode().IsRegular() {
			r.gap = 0 // no signal ends a file
		}
	}
	return r
}

func (r *signalInput) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.ctx.Err() != nil {
		return 0, r.stop()
	}
	if r.buf == nil {
		r.buf = make([]byte, 64<<10)
	}
	type read struct {
		n   int
		err error
	}
	buf, got := r.buf[:min(len(p), len(r.buf))], make(chan read, 1)
	go func() {
		n, err := r.in.Read(buf)
		got <- read{n, err}
	}()
	select {
	case <-r.ctx.Done():
		return 0, r.stop()
	case a := <-got:
		if a.err != nil && r.gap > 0 {
			select {
			case <-r.ctx.Done():
			case <-time.After(r.gap):
			}
		}
		if r.ctx.Err() != nil {
			return 0, r.stop()
		}
		r.err = a.err
		r.complete.Store(a.err == io.EOF)
		return copy(p, buf[:a.n]), a.err
	}
}

// stop ends the input after the end of ctx. The text that waits in the terminal does not go to the shell.
func (r *signalInput) stop() error {
	r.err = r.ctx.Err()
	if s := endedBy(r.ctx); s != nil {
		r.err = signalError(s, "canceled")
	}
	if r.tty {
		tty.DropInput(r.in)
		sayln(r.cmd.ErrOrStderr()) // the cursor is still in the line of the input
	}
	return r.err
}

// sendError is err of a request that sends the input. After a signal, only the signal counts. A signal after the end of the
// input can be too late: what, for example "the den", can be there then.
func (r *signalInput) sendError(err error, what string) error {
	s := endedBy(r.ctx)
	switch {
	case s == nil || err == nil:
		return err
	case r.complete.Load():
		return signalError(s, "canceled, but the command sent all of the input: "+what+" can be there")
	}
	return signalError(s, "canceled")
}
