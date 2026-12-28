package nodeapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// fakeSound is a runner with one desktop den. den is the helper side of the last connection.
type fakeSound struct {
	err     error // of OpenSpeaker
	codec   string
	stopped atomic.Bool
	conns   chan *fakeSpeaker
	events  chan string
}

type fakeSpeaker struct {
	net.Conn // node side
	den      net.Conn
	done     chan struct{}
	once     sync.Once
	reason   string
}

func (c *fakeSpeaker) CloseWrite() error     { return nil }
func (c *fakeSpeaker) Done() <-chan struct{} { return c.done }
func (c *fakeSpeaker) Close() error          { c.shut(""); return nil }
func (c *fakeSpeaker) Reason() string {
	select {
	case <-c.done:
		return c.reason
	default:
		return ""
	}
}

func (c *fakeSpeaker) shut(reason string) {
	c.once.Do(func() {
		c.reason = reason
		close(c.done)
		c.Conn.Close()
	})
}

func (f *fakeSound) CheckSpeaker(_ context.Context, id string) error {
	if id != "b" {
		return &runner.Error{Code: "conflict", Message: "den " + id + " is stopped, not running"}
	}
	return nil
}

func (f *fakeSound) OpenSpeaker(_ context.Context, _, codec string) (runner.PortConn, string, error) {
	if f.err != nil {
		return nil, "", f.err
	}
	if f.codec != "" {
		codec = f.codec
	}
	a, b := net.Pipe()
	c := &fakeSpeaker{Conn: a, den: b, done: make(chan struct{})}
	f.conns <- c
	return c, codec, nil
}

func (f *fakeSound) Running(context.Context, string) bool { return !f.stopped.Load() }

// listen opens a speaker connection and returns the client side, with the header read, and the den side.
func (f *fakeSound) listen(t *testing.T, codec string, times soundTimes) (*websocket.Conn, *fakeSpeaker, soundHeader) {
	t.Helper()
	c := f.dial(t, codec, times)
	typ, data, err := c.Read(t.Context())
	var h soundHeader
	if err != nil || typ != websocket.MessageText || json.Unmarshal(data, &h) != nil {
		t.Fatalf("header: %v %q %v", typ, data, err)
	}
	return c, <-f.conns, h
}

func (f *fakeSound) dial(t *testing.T, codec string, times soundTimes) *websocket.Conn {
	t.Helper()
	f.conns, f.events = make(chan *fakeSpeaker, 1), make(chan string, 4)
	s := &sound{r: f, log: slog.New(slog.DiscardHandler), times: times,
		fail: func(w http.ResponseWriter, _ *http.Request, err error) { w.WriteHeader(Status(runner.Code(err))) },
		open: func(id string, _ activity.Caller, codec string) func(int64) {
			f.events <- "open " + id + " " + codec
			return func(n int64) { f.events <- fmt.Sprint("close ", n > 0) }
		}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{id}", s.speaker)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _, err := websocket.Dial(t.Context(), srv.URL+"/b?codec="+codec, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return c
}

func frame(typ byte, ms uint32, payload []byte) []byte {
	b := []byte{typ}
	b = binary.BigEndian.AppendUint16(b, uint16(4+len(payload)))
	b = binary.BigEndian.AppendUint32(b, ms)
	return append(b, payload...)
}

// packet is an Opus packet of 20 ms with one more byte.
func packet(b byte) []byte { return []byte{0xfc, b} }

func ack(seq uint32) []byte { return binary.BigEndian.AppendUint32([]byte{soundAck}, seq) }

// slow never reaches a time limit; each heartbeat of the helper passes.
var slow = soundTimes{den: time.Minute, ack: time.Minute, write: time.Minute}

func wantClose(t *testing.T, c *websocket.Conn, code websocket.StatusCode) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			if got := websocket.CloseStatus(err); got != code {
				t.Fatalf("close %d (%v), want %d", got, err, code)
			}
			return
		}
	}
}

// A listener that does not ack gets 500 ms of sound. After its ack comes the newest sound, not the old one.
func TestSpeakerDropsForASlowListener(t *testing.T) {
	f := &fakeSound{}
	c, conn, h := f.listen(t, "opus", slow)
	if h != (soundHeader{"opus", 48000, 2, 20}) {
		t.Fatalf("header %+v", h)
	}
	for i := range uint32(100) {
		conn.den.Write(frame(soundAudio, i*20, packet(byte(i))))
	}
	conn.den.Write(frame(soundHeartbeat, 2000, nil))
	var seqs []uint32
	for {
		_, msg, err := c.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if msg[0] == soundHeartbeat {
			break
		}
		seq, ms := binary.BigEndian.Uint32(msg[1:]), binary.BigEndian.Uint32(msg[5:])
		if ms != (seq-1)*20 || len(msg) != 11 || msg[10] != byte(seq-1) {
			t.Fatalf("message %v", msg)
		}
		seqs = append(seqs, seq)
	}
	if len(seqs) != soundInFlight || seqs[0] != 1 || seqs[len(seqs)-1] != soundInFlight {
		t.Fatalf("without an ack the listener got %v", seqs)
	}
	if err := c.Write(t.Context(), websocket.MessageBinary, ack(soundInFlight)); err != nil {
		t.Fatal(err)
	}
	got := make(chan uint32, 1)
	go func() {
		for {
			_, msg, err := c.Read(t.Context())
			if err != nil {
				return
			}
			if msg[0] == soundAudio {
				got <- binary.BigEndian.Uint32(msg[1:])
				return
			}
		}
	}()
	for i := uint32(100); ; i++ {
		conn.den.Write(frame(soundAudio, i*20, packet(1)))
		select {
		case seq := <-got:
			if seq <= 100 {
				t.Fatalf("old sound after the ack: frame %d", seq)
			}
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// The den is not trusted: a frame that is not sound ends the connection, and nothing of it reaches the listener.
func TestSpeakerRefusesHostileFrames(t *testing.T) {
	for name, tc := range map[string]struct {
		codec string
		data  []byte
	}{
		"unknown type":        {"opus", frame(9, 0, []byte("x"))},
		"ack type":            {"opus", frame(soundAck, 0, nil)},
		"empty opus":          {"opus", frame(soundAudio, 0, nil)},
		"large opus":          {"opus", frame(soundAudio, 0, slices.Concat(packet(0), make([]byte, maxOpusFrame-1)))},
		"opus of 120 ms":      {"opus", frame(soundAudio, 0, []byte{0xff, 6, 0})},
		"opus of 60 ms":       {"opus", frame(soundAudio, 0, []byte{3 << 3, 0})},
		"opus without count":  {"opus", frame(soundAudio, 0, []byte{0xff})},
		"short pcm":           {"pcm", frame(soundAudio, 0, make([]byte, pcmFrame-1))},
		"long pcm":            {"pcm", frame(soundAudio, 0, make([]byte, pcmFrame+4))},
		"heartbeat with data": {"opus", frame(soundHeartbeat, 0, []byte("x"))},
		"body without time":   {"opus", []byte{soundAudio, 0, 2, 1, 2}},
		"text":                {"opus", []byte("hello, this is not sound")},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSound{}
			c, conn, _ := f.listen(t, tc.codec, slow)
			go conn.den.Write(tc.data)
			_, msg, err := c.Read(t.Context())
			if websocket.CloseStatus(err) != closeSoundEnded {
				t.Fatalf("got %v, %v", msg, err)
			}
		})
	}
}

func TestOpus20ms(t *testing.T) {
	for want, packets := range map[bool][][]byte{
		true: {
			{1 << 3}, {13 << 3}, {19 << 3}, {31<<3 | 4, 9}, // one frame: SILK, hybrid, CELT, stereo
			{0<<3 | 1}, {30<<3 | 2}, {28<<3 | 3, 8}, {31<<3 | 3, 0xc1}, // 2 x 10, 2 x 10, 8 x 2.5, 1 x 20 with padding
		},
		false: {{0}, {2 << 3}, {12 << 3}, {28 << 3}, {31<<3 | 1}, {31<<3 | 2, 1}, {31<<3 | 3, 0}, {31<<3 | 3, 2}, {28<<3 | 3, 7}, {3}},
	} {
		for _, p := range packets {
			if opus20ms(p) != want {
				t.Errorf("%v: %v", p, !want)
			}
		}
	}
}

// The time of the den says what is silence. It must go forward, also when it wraps.
func TestSpeakerRefusesAWrongTime(t *testing.T) {
	const top = ^uint32(0) - 19 // the last frame before the wrap
	for name, tc := range map[string]struct {
		codec string
		times []uint32
		ok    bool
	}{
		"forward":     {"opus", []uint32{40, 60, 9000}, true},
		"wrap":        {"pcm", []uint32{top, 0, 20}, true},
		"same time":   {"opus", []uint32{40, 40}, false},
		"back":        {"pcm", []uint32{40, 20}, false},
		"small steps": {"opus", []uint32{40, 41}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSound{}
			c, conn, _ := f.listen(t, tc.codec, slow)
			go func() {
				for _, ms := range tc.times {
					payload := packet(0)
					if tc.codec == "pcm" {
						payload = make([]byte, pcmFrame)
					}
					conn.den.Write(frame(soundAudio, ms, payload))
				}
			}()
			got := 0
			for got < len(tc.times) {
				if _, _, err := c.Read(t.Context()); err != nil {
					if websocket.CloseStatus(err) != closeSoundEnded {
						t.Fatal(err)
					}
					break
				}
				got++
			}
			if tc.ok != (got == len(tc.times)) {
				t.Fatalf("got %d of %d frames", got, len(tc.times))
			}
		})
	}
}

// A helper can send much sound at once after a pause of the computer, but not all the time.
func TestSpeakerEndsAFastHelper(t *testing.T) {
	f := &fakeSound{}
	c, conn, _ := f.listen(t, "opus", slow)
	go func() {
		for {
			if _, _, err := c.Read(t.Context()); err != nil {
				return
			}
		}
	}()
	begin := time.Now()
	sent := 0
	for ; sent < 100*soundBurst; sent++ {
		if _, err := conn.den.Write(frame(soundAudio, uint32(sent)*20, packet(0))); err != nil {
			break
		}
	}
	most := soundBurst + int(time.Since(begin).Seconds()*soundRate) + 2
	if sent < soundBurst || sent > most {
		t.Fatalf("the node read %d frames, want %d to %d", sent, soundBurst, most)
	}
}

// A listener can send only acks for sound that it got. Nothing that it sends reaches the den.
func TestSpeakerTakesOnlyAcks(t *testing.T) {
	for name, tc := range map[string]struct {
		typ  websocket.MessageType
		data []byte
		code websocket.StatusCode
	}{
		"text":           {websocket.MessageText, []byte("hello"), websocket.StatusPolicyViolation},
		"audio":          {websocket.MessageBinary, []byte{soundAudio, 0, 0, 0, 0}, websocket.StatusPolicyViolation},
		"short":          {websocket.MessageBinary, []byte{soundAck}, websocket.StatusPolicyViolation},
		"ack of nothing": {websocket.MessageBinary, ack(1), websocket.StatusPolicyViolation},
		"large":          {websocket.MessageBinary, make([]byte, 64), websocket.StatusMessageTooBig},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSound{}
			c, conn, _ := f.listen(t, "opus", slow)
			fromNode := make(chan int, 1)
			go func() {
				n, _ := io.Copy(io.Discard, conn.den)
				fromNode <- int(n)
			}()
			if err := c.Write(t.Context(), websocket.MessageBinary, ack(0)); err != nil { // the answer to a heartbeat
				t.Fatal(err)
			}
			if err := c.Write(t.Context(), tc.typ, tc.data); err != nil {
				t.Fatal(err)
			}
			wantClose(t, c, tc.code)
			if n := <-fromNode; n != 0 {
				t.Fatalf("the den got %d bytes", n)
			}
		})
	}
}

func TestSpeakerCloseCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code websocket.StatusCode
	}{
		"no sound server":    {fmt.Errorf("den %s: %w", strings.Repeat("n", 200), runner.ErrNoSoundServer), closeSoundNone},
		"no way to the port": {fmt.Errorf("den %s: %w", strings.Repeat("n", 200), runner.ErrNoSoundPort), closeSoundPort},
		"busy port":          {fmt.Errorf("den %s: %w", strings.Repeat("n", 200), runner.ErrSoundPortBusy), closeSoundBusy},
		"too many listeners": {runner.ErrTooManyListeners, closeSoundMany},
		"helper error":       {fmt.Errorf("exec failed"), closeSoundEnded},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSound{err: tc.err}
			wantClose(t, f.dial(t, "", slow), tc.code)
			if len(f.events) != 0 {
				t.Fatalf("logged %q", <-f.events)
			}
		})
	}
	t.Run("den stops", func(t *testing.T) {
		f := &fakeSound{}
		c, conn, _ := f.listen(t, "", slow)
		conn.shut(runner.ReasonStopped)
		wantClose(t, c, closePortStopped)
	})
	t.Run("den ends by itself", func(t *testing.T) {
		f := &fakeSound{}
		c, conn, _ := f.listen(t, "", slow)
		f.stopped.Store(true)
		conn.den.Close()
		wantClose(t, c, closePortStopped)
	})
	t.Run("sound server ends", func(t *testing.T) {
		f := &fakeSound{codec: "pcm"} // a den without libopus
		c, conn, h := f.listen(t, "opus", slow)
		if h != (soundHeader{"pcm", 24000, 2, 20}) {
			t.Fatalf("header %+v", h)
		}
		conn.den.Write(frame(soundAudio, 0, make([]byte, pcmFrame)))
		conn.den.Close()
		wantClose(t, c, closeSoundEnded)
		got := []string{<-f.events, <-f.events}
		if want := []string{"open b pcm", "close true"}; !slices.Equal(got, want) {
			t.Fatalf("logged %q", got)
		}
	})
	t.Run("silent helper", func(t *testing.T) {
		f := &fakeSound{}
		times := slow
		times.den = 20 * time.Millisecond
		c, conn, _ := f.listen(t, "", times)
		wantClose(t, c, closeSoundEnded)
		<-conn.done
	})
}

// A listener that does not answer the heartbeats is gone: its helper ends.
func TestSpeakerEndsWithoutAcks(t *testing.T) {
	f := &fakeSound{}
	times := slow
	times.ack = 50 * time.Millisecond
	_, conn, _ := f.listen(t, "", times)
	limit := time.After(10 * time.Second)
	for {
		go conn.den.Write(frame(soundHeartbeat, 0, nil))
		select {
		case <-conn.done:
			return
		case <-limit:
			t.Fatal("the connection stays open")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestSpeakerRefusals(t *testing.T) {
	f := &fakeSound{}
	s := &sound{r: f, fail: func(w http.ResponseWriter, _ *http.Request, err error) { w.WriteHeader(Status(runner.Code(err))) }}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{id}", s.speaker)
	for path, want := range map[string]int{"/b?codec=mp3": 400, "/stopped": 409} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	rec := httptest.NewRecorder()
	New(nil).ServeHTTP(rec, httptest.NewRequest("POST", "/api/v1/dens/b/audio/speaker", strings.NewReader("")))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", rec.Code)
	}
}
