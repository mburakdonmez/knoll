package recording

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ErrScreenGone is a VNC connection that ended: the den stopped.
var ErrScreenGone = errors.New("the display of the den closed")

// ExecFunc runs the encoder command with stdin and stdout until it exits.
type ExecFunc func(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (exitCode int, err error)

// Encoder finish timeout after the last frame.
const finishTimeout = 30 * time.Second

// firstFrameWait is how long the capture waits for the first screen update
// before it sends a black frame.
const firstFrameWait = 5 * time.Second

// MaxBuffered bounds the waiting frames; when full, a new frame replaces the newest one.
const MaxBuffered = 128 << 20

type timedFrame struct {
	buf []byte
	at  time.Time
}

// Grab keeps timed frames from the start request until the encoder container runs.
type Grab struct {
	screen *Screen
	w, h   int
	cancel context.CancelFunc
	stop   chan struct{} // closed by Encode: capture the last frame and end
	once   sync.Once

	mu     sync.Mutex
	queue  []timedFrame
	free   [][]byte
	queued int64
	limit  int64
	ended  bool  // the capture loop ended
	err    error // why it ended; nil after stop
	wake   chan struct{}
}

// StartGrab connects to the VNC server on conn and starts to keep frames at
// most at fps frames a second. Close it when Encode is not called.
func StartGrab(conn net.Conn, password string, fps int) (*Grab, error) {
	return startGrab(conn, password, fps, MaxBuffered)
}

func startGrab(conn net.Conn, password string, fps int, limit int64) (*Grab, error) {
	screen, err := Connect(conn, password)
	if err != nil {
		conn.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &Grab{screen: screen, cancel: cancel, stop: make(chan struct{}), limit: limit, wake: make(chan struct{}, 1)}
	g.w, g.h = screen.Size()
	screenDone := make(chan error, 1)
	go func() { screenDone <- screen.Run(ctx, time.Second/time.Duration(fps)) }()
	go g.loop(ctx, fps, screenDone)
	return g, nil
}

// Size is the size of the display.
func (g *Grab) Size() (w, h int) { return g.w, g.h }

// Close ends the capture and drops the waiting frames.
func (g *Grab) Close() {
	g.cancel()
	g.screen.Close()
	g.mu.Lock()
	g.queue, g.free, g.queued = nil, nil, 0
	g.mu.Unlock()
}

func (g *Grab) loop(ctx context.Context, fps int, screenDone <-chan error) {
	frame := make([]byte, g.w*g.h*4)
	tick := time.NewTicker(time.Second / time.Duration(fps))
	defer tick.Stop()
	start := time.Now()
	var last time.Time
	push := func() {
		last = time.Now()
		g.push(frame, last)
	}
	var err error
loop:
	for {
		select {
		case <-g.stop:
			g.screen.Frame(frame, g.w, g.h)
			push()
			break loop
		case <-ctx.Done():
			err = ctx.Err()
			break loop
		case serr := <-screenDone:
			if ctx.Err() != nil {
				err = ctx.Err()
			} else {
				err = fmt.Errorf("%w: %v", ErrScreenGone, serr)
			}
			break loop
		case <-tick.C:
			changed, updates := g.screen.Frame(frame, g.w, g.h)
			if updates == 0 && time.Since(start) < firstFrameWait {
				continue
			}
			if changed || last.IsZero() || time.Since(last) >= time.Second {
				push()
			}
		}
	}
	g.mu.Lock()
	g.ended, g.err = true, err
	g.mu.Unlock()
	g.signal()
}

func (g *Grab) signal() {
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// push queues a copy of frame. A full buffer overwrites the newest frame.
func (g *Grab) push(frame []byte, at time.Time) {
	g.mu.Lock()
	n := len(g.queue)
	if n > 0 && g.queued+int64(len(frame)) > g.limit {
		copy(g.queue[n-1].buf, frame)
		g.queue[n-1].at = at
		g.mu.Unlock()
		return
	}
	var buf []byte
	if k := len(g.free); k > 0 {
		buf, g.free = g.free[k-1], g.free[:k-1]
	} else {
		buf = make([]byte, len(frame))
	}
	copy(buf, frame)
	g.queue = append(g.queue, timedFrame{buf: buf, at: at})
	g.queued += int64(len(buf))
	g.mu.Unlock()
	g.signal()
}

// next waits for the oldest frame. ok is false when the capture ended and
// no frame waits; then err is why it ended.
func (g *Grab) next(ctx context.Context) (f timedFrame, ok bool, err error) {
	for {
		g.mu.Lock()
		if len(g.queue) > 0 {
			f = g.queue[0]
			g.queue[0] = timedFrame{}
			g.queue = g.queue[1:]
			g.queued -= int64(len(f.buf))
			g.mu.Unlock()
			return f, true, nil
		}
		if g.ended {
			err = g.err
			g.mu.Unlock()
			return f, false, err
		}
		g.mu.Unlock()
		select {
		case <-g.wake:
		case <-ctx.Done():
			return f, false, ctx.Err()
		}
	}
}

func (g *Grab) recycle(buf []byte) {
	g.mu.Lock()
	g.free = append(g.free, buf)
	g.mu.Unlock()
}

// Encode writes the video to out, waiting frames first, each a fixed delay after its capture
// (ffmpeg stamps arrival time). It ends on stop, with ErrScreenGone, or on ctx; it closes the Grab.
func (g *Grab) Encode(ctx context.Context, o model.RecordOptions, exec ExecFunc, out io.Writer,
	started func(w, h int, at time.Time), stop <-chan struct{}) error {
	defer g.Close()
	pr, pw := io.Pipe()
	var stderr tailBuffer
	encDone := make(chan error, 1)
	go func() {
		code, err := exec(ctx, FFmpegArgs(o, g.w, g.h), pr, out, &stderr)
		if err == nil && code != 0 {
			err = fmt.Errorf("encoder exit %d: %s", code, stderr.String())
		}
		pr.CloseWithError(errEncoderEnded)
		encDone <- err
	}()
	go func() {
		select {
		case <-stop:
			g.once.Do(func() { close(g.stop) })
		case <-ctx.Done():
		}
	}()

	perr := g.feed(ctx, pw, started, encDone)
	pw.Close()
	if errors.Is(perr, errEncoderEnded) {
		return <-encDone
	}
	var encErr error
	select {
	case encErr = <-encDone:
	case <-time.After(finishTimeout):
		encErr = errors.New("encoder did not finish in time")
	case <-ctx.Done():
		encErr = ctx.Err()
	}
	if perr != nil {
		return perr
	}
	return encErr
}

// feed writes the frames to w, each at its capture time plus the delay of
// the first frame.
func (g *Grab) feed(ctx context.Context, w io.Writer, started func(w, h int, at time.Time), encDone <-chan error) error {
	var delay time.Duration
	first := true
	for {
		f, ok, err := g.next(ctx)
		if !ok {
			return err
		}
		if !first {
			if wait := time.Until(f.at.Add(delay)); wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-t.C:
				case err := <-encDone:
					t.Stop()
					if err == nil {
						err = errors.New("encoder ended early")
					}
					return err
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				}
			}
		} else if started != nil {
			started(g.w, g.h, f.at)
		}
		if _, err := w.Write(f.buf); err != nil {
			return errEncoderEnded
		}
		if first {
			delay, first = time.Since(f.at), false
		}
		g.recycle(f.buf)
	}
}

var errEncoderEnded = errors.New("encoder ended")

// tailBuffer keeps the last 4 KiB written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if t.buf.Len() > 4096 {
		b := t.buf.Bytes()[t.buf.Len()-4096:]
		t.buf.Reset()
		t.buf.Write(b)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(t.buf.String())
}
