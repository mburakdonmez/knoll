package recording

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeVNC is an RFB 3.8 server with VNC authentication. It answers each
// update request with one raw rectangle in a new colour, after a CopyRect.
type fakeVNC struct {
	t        *testing.T
	password string
	w, h     int
	updates  atomic.Int32
}

func (f *fakeVNC) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	io.WriteString(c, "RFB 003.008\n")
	var ver [12]byte
	if _, err := io.ReadFull(br, ver[:]); err != nil {
		return
	}
	c.Write([]byte{1, 2})
	if t, _ := br.ReadByte(); t != 2 {
		return
	}
	var ch [16]byte
	for i := range ch {
		ch[i] = byte(i * 7)
	}
	c.Write(ch[:])
	var resp [16]byte
	if _, err := io.ReadFull(br, resp[:]); err != nil {
		return
	}
	want, _ := vncAuth(f.password, ch)
	if resp != want {
		binary.Write(c, binary.BigEndian, uint32(1))
		msg := "bad password"
		binary.Write(c, binary.BigEndian, uint32(len(msg)))
		io.WriteString(c, msg)
		return
	}
	binary.Write(c, binary.BigEndian, uint32(0))
	if shared, _ := br.ReadByte(); shared != 1 {
		f.t.Errorf("client must ask for a shared session")
	}
	init := make([]byte, 24)
	binary.BigEndian.PutUint16(init, uint16(f.w))
	binary.BigEndian.PutUint16(init[2:], uint16(f.h))
	binary.BigEndian.PutUint32(init[20:], 1)
	c.Write(append(init, 'x'))
	for {
		t, err := br.ReadByte()
		if err != nil {
			return
		}
		switch t {
		case 0:
			br.Discard(19)
		case 2:
			var hdr [3]byte
			io.ReadFull(br, hdr[:])
			br.Discard(4 * int(binary.BigEndian.Uint16(hdr[1:])))
		case 3:
			br.Discard(9)
			n := f.updates.Add(1)
			var msg bytes.Buffer
			msg.Write([]byte{0, 0, 0, 2})
			rect := func(x, y, w, h int, enc int32) {
				binary.Write(&msg, binary.BigEndian, [4]uint16{uint16(x), uint16(y), uint16(w), uint16(h)})
				binary.Write(&msg, binary.BigEndian, enc)
			}
			rect(0, 0, 2, 2, 1)
			msg.Write([]byte{0, 4, 0, 4})
			rect(0, 0, f.w, f.h, 0)
			msg.Write(bytes.Repeat([]byte{byte(n * 40), byte(n * 20), byte(n * 10), 0}, f.w*f.h))
			if _, err := c.Write(msg.Bytes()); err != nil {
				return
			}
		default:
			f.t.Errorf("unexpected client message %d", t)
			return
		}
	}
}

func listen(t *testing.T, f *fakeVNC) func() net.Conn {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return func() net.Conn {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
}

func TestConnectAndFrames(t *testing.T) {
	f := &fakeVNC{t: t, password: "secret12", w: 16, h: 8}
	dial := listen(t, f)
	if _, err := Connect(dial(), "wrong"); err == nil || !strings.Contains(err.Error(), "bad password") {
		t.Fatalf("wrong password: %v", err)
	}
	s, err := Connect(dial(), "secret12")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if w, h := s.Size(); w != 16 || h != 8 {
		t.Fatalf("size %dx%d", w, h)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { s.Run(ctx, 10*time.Millisecond); close(ran) }()
	frame := make([]byte, 16*8*4)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if changed, n := s.Frame(frame, 16, 8); changed && n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no updates")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-ran
	if frame[0] == 0 && frame[1] == 0 && frame[2] == 0 {
		t.Fatalf("frame is black: %v", frame[:8])
	}
	// A smaller target is cropped, a bigger one padded with black. An update
	// can land between the loop and the stop, so read the full frame again
	// now that nothing changes it.
	reread := func(dst []byte, w, h int) {
		s.mu.Lock()
		s.changed = true
		s.mu.Unlock()
		s.Frame(dst, w, h)
	}
	reread(frame, 16, 8)
	small := make([]byte, 4*4*4)
	reread(small, 4, 4)
	if !bytes.Equal(small[:4], frame[:4]) {
		t.Fatalf("cropped frame %v, want %v", small[:4], frame[:4])
	}
}

func TestCaptureStopsCleanly(t *testing.T) {
	f := &fakeVNC{t: t, password: "pw", w: 8, h: 4}
	dial := listen(t, f)
	var frames atomic.Int32
	var gotCmd []string
	fake := func(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		gotCmd = cmd
		buf := make([]byte, 8*4*4)
		for {
			if _, err := io.ReadFull(stdin, buf); err != nil {
				io.WriteString(stdout, "finished")
				return 0, nil
			}
			frames.Add(1)
		}
	}
	stop := make(chan struct{})
	var out bytes.Buffer
	var size string
	done := make(chan error, 1)
	go func() {
		done <- capture(t, dial(), model.RecordOptions{Format: "mp4", FPS: 20, Scale: 1}, fake, &out,
			func(w, h int, _ time.Time) { size = strconv.Itoa(w) + "x" + strconv.Itoa(h) }, stop)
	}()
	time.Sleep(500 * time.Millisecond)
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if frames.Load() < 2 || out.String() != "finished" || size != "8x4" {
		t.Fatalf("frames %d, out %q, size %q", frames.Load(), out.String(), size)
	}
	if !strings.Contains(strings.Join(gotCmd, " "), "-video_size 8x4") {
		t.Fatalf("encoder command %v", gotCmd)
	}
}

func TestCaptureScreenGone(t *testing.T) {
	f := &fakeVNC{t: t, password: "pw", w: 8, h: 4}
	dial := listen(t, f)
	c := dial()
	fake := func(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		io.Copy(io.Discard, stdin)
		return 0, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- capture(t, c, model.RecordOptions{Format: "mp4", FPS: 10, Scale: 1}, fake, io.Discard, nil, make(chan struct{}))
	}()
	time.Sleep(300 * time.Millisecond)
	c.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), ErrScreenGone.Error()) {
			t.Fatalf("want ErrScreenGone, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("capture did not end when the display closed")
	}
}

// TestCaptureFFmpeg encodes with a real ffmpeg when the machine has one.
func TestCaptureFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	f := &fakeVNC{t: t, password: "pw", w: 64, h: 40}
	dial := listen(t, f)
	run := func(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
		err := c.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), nil
		}
		return 0, err
	}
	path := filepath.Join(t.TempDir(), "v.mp4")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := NewWriter(file, true)
	stop := make(chan struct{})
	go func() { time.Sleep(2 * time.Second); close(stop) }()
	if err := capture(t, dial(), model.RecordOptions{Format: "mp4", FPS: 10, Scale: 1}, run, w, nil, stop); err != nil {
		t.Fatal(err)
	}
	w.Close()
	data, _ := os.ReadFile(path)
	if len(data) < 100 || string(data[4:8]) != "ftyp" || boxEnd(data) != len(data) {
		t.Fatalf("not a whole MP4: %d bytes", len(data))
	}
	if _, err := exec.LookPath("ffprobe"); err == nil {
		out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", path).Output()
		d, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		if err != nil || d < 1.0 || d > 3.5 {
			t.Fatalf("duration %q (%v), want about 2 s", out, err)
		}
	}
}

// capture grabs the display of the fake VNC server (password "pw") and encodes it at once.
func capture(t *testing.T, conn net.Conn, o model.RecordOptions, exec ExecFunc, out io.Writer, started func(w, h int, at time.Time), stop <-chan struct{}) error {
	t.Helper()
	g, err := StartGrab(conn, "pw", o.FPS)
	if err != nil {
		return err
	}
	return g.Encode(context.Background(), o, exec, out, started, stop)
}

// TestGrabKeepsFramesWhileTheEncoderStarts: the encoder starts 1 s late, and
// the frames still reach it with the gaps of their capture times.
func TestGrabKeepsFramesWhileTheEncoderStarts(t *testing.T) {
	f := &fakeVNC{t: t, password: "pw", w: 8, h: 4}
	dial := listen(t, f)
	begin := time.Now()
	g, err := StartGrab(dial(), "pw", 10)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // a slow encoder container start
	var arrivals []time.Time
	fake := func(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		buf := make([]byte, 8*4*4)
		for {
			if _, err := io.ReadFull(stdin, buf); err != nil {
				return 0, nil
			}
			arrivals = append(arrivals, time.Now())
		}
	}
	stop := make(chan struct{})
	go func() { time.Sleep(time.Second); close(stop) }()
	var firstAt time.Time
	if err := g.Encode(context.Background(), model.RecordOptions{Format: "mp4", FPS: 10, Scale: 1}, fake, io.Discard,
		func(_, _ int, at time.Time) { firstAt = at }, stop); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(begin)
	if firstAt.Sub(begin) > 300*time.Millisecond {
		t.Fatalf("first frame captured %s after the start, want at once", firstAt.Sub(begin))
	}
	if len(arrivals) < 10 {
		t.Fatalf("%d frames", len(arrivals))
	}
	span := arrivals[len(arrivals)-1].Sub(arrivals[0])
	if d := wall - span; d < 0 || d > 1300*time.Millisecond {
		t.Fatalf("frames span %s of %s: the gaps of the waiting frames are lost", span, wall)
	}
	if span < 1700*time.Millisecond {
		t.Fatalf("frames span %s, want about 2 s", span)
	}
}

func TestGrabBufferIsBounded(t *testing.T) {
	f := &fakeVNC{t: t, password: "pw", w: 8, h: 4}
	dial := listen(t, f)
	limit := int64(3 * 8 * 4 * 4)
	g, err := startGrab(dial(), "pw", 30, limit)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	time.Sleep(800 * time.Millisecond)
	g.mu.Lock()
	n, queued := len(g.queue), g.queued
	g.mu.Unlock()
	if queued > limit || n != 3 {
		t.Fatalf("%d frames, %d bytes waiting; limit %d bytes", n, queued, limit)
	}
}
