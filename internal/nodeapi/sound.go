package nodeapi

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// WebSocket close codes of the den sound. A browser cannot read the body of a refused WebSocket, so these cases close
// an open one. closePortStopped is also used.
const (
	closeSoundNone  websocket.StatusCode = 4010 // no sound server in the den
	closeSoundMany  websocket.StatusCode = 4011 // too many listeners
	closeSoundEnded websocket.StatusCode = 4012 // the sound server or its helper ended
	closeSoundPort  websocket.StatusCode = 4013 // the node cannot reach the sound port of the den
	closeSoundBusy  websocket.StatusCode = 4014 // another program has the sound port
)

// Message types of the den sound (docs/ARCHITECTURE.md, Sound).
const (
	soundAudio     byte = 1
	soundHeartbeat byte = 2
	soundAck       byte = 3
)

const (
	soundFrameMS  = 20
	soundInFlight = 500 / soundFrameMS // frames without an ack
	maxOpusFrame  = 1276
	pcmFrame      = 1920 // 20 ms at 24 kHz, stereo, 16 bit
	ackSize       = 5

	// The helper sends 50 frames and one heartbeat each second. More comes only after the engine or the computer
	// stopped for some time.
	soundRate  = 100  // messages per second
	soundBurst = 1000 // messages at once
)

// soundTimes are the time limits of a speaker connection.
type soundTimes struct {
	den   time.Duration // no frame from the helper, which sends a heartbeat each second
	ack   time.Duration // no ack from the client, which answers each heartbeat
	write time.Duration // one message to the client
	beat  time.Duration // the least time between two heartbeats to the client
}

var defaultSoundTimes = soundTimes{den: 10 * time.Second, ack: 15 * time.Second, write: 10 * time.Second, beat: 500 * time.Millisecond}

// soundHeader is the first message of a speaker connection.
type soundHeader struct {
	Codec    string `json:"codec"`
	Rate     int    `json:"rate"`
	Channels int    `json:"channels"`
	FrameMS  int    `json:"frame_ms"`
}

// soundRunner is what the speaker endpoint needs from the runner.
type soundRunner interface {
	CheckSpeaker(ctx context.Context, id string) error
	OpenSpeaker(ctx context.Context, id, codec string) (runner.PortConn, string, error)
	Running(ctx context.Context, id string) bool
}

type sound struct {
	r     soundRunner
	fail  func(w http.ResponseWriter, req *http.Request, err error)
	open  func(id string, c activity.Caller, codec string) func(bytes int64) // the activity log
	log   *slog.Logger
	times soundTimes
}

// speaker sends the sound of a desktop den to one listener. The den gets nothing from the listener: the node reads only
// acks and drops the sound that the listener is too slow for.
func (s *sound) speaker(w http.ResponseWriter, req *http.Request) {
	id, codec := req.PathValue("id"), req.URL.Query().Get("codec")
	switch codec {
	case "":
		codec = runner.CodecOpus
	case runner.CodecOpus, runner.CodecPCM:
	default:
		s.fail(w, req, &runner.Error{Code: model.ErrBadRequest, Message: "codec must be opus or pcm"})
		return
	}
	if err := s.r.CheckSpeaker(req.Context(), id); err != nil {
		s.fail(w, req, err)
		return
	}
	// No Origin check: the local server or the relay checked the token of the caller before this handler, and a browser
	// never sends that token by itself (it is not a cookie). A call through a relay has no Origin here, because the
	// relay removes it, so a check would say nothing about it.
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(ackSize)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	var win soundWindow
	var lastAck atomic.Int64
	go func() {
		defer cancel()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary || len(data) != ackSize || data[0] != soundAck || !win.ack(binary.BigEndian.Uint32(data[1:])) {
				c.Close(websocket.StatusPolicyViolation, "this connection takes only acks")
				return
			}
			lastAck.Store(time.Now().UnixNano())
		}
	}()

	conn, codec, err := s.r.OpenSpeaker(ctx, id, codec)
	switch {
	case ctx.Err() != nil:
		if err == nil {
			conn.Close()
		}
		return
	case errors.Is(err, runner.ErrNoSoundServer): // a close reason has at most 123 bytes, so it is not err
		c.Close(closeSoundNone, runner.ErrNoSoundServer.Error())
		return
	case errors.Is(err, runner.ErrTooManyListeners):
		c.Close(closeSoundMany, runner.ErrTooManyListeners.Error())
		return
	case errors.Is(err, runner.ErrNoSoundPort):
		c.Close(closeSoundPort, runner.ErrNoSoundPort.Error())
		return
	case errors.Is(err, runner.ErrSoundPortBusy):
		c.Close(closeSoundBusy, runner.ErrSoundPortBusy.Error())
		return
	case err != nil:
		s.log.Warn("den sound did not start", "den", id, "err", err)
		s.ended(ctx, c, id, "")
		return
	}
	defer conn.Close()
	h := soundHeader{Codec: codec, Rate: 48000, Channels: 2, FrameMS: soundFrameMS}
	if codec == runner.CodecPCM {
		h.Rate = 24000
	}
	head, _ := json.Marshal(h)
	if err := s.write(ctx, c, websocket.MessageText, head); err != nil {
		return
	}
	var sent int64
	end := s.open(id, activity.CallerFrom(req.Context()), codec)
	defer func() { end(sent) }()
	lastAck.Store(time.Now().UnixNano())

	// The queue has room for each frame without an ack, and for some heartbeats. So the reader never waits for the
	// client, and no sound collects in the den or on the way.
	queue := make(chan []byte, soundInFlight+2)
	den := make(chan error, 1)
	go func() { den <- s.read(conn, codec, &win, queue) }()
	for {
		select {
		case msg := <-queue:
			if err := s.write(ctx, c, websocket.MessageBinary, msg); err != nil {
				return
			}
			sent += int64(len(msg))
			if time.Since(time.Unix(0, lastAck.Load())) > s.times.ack {
				return // the client is gone, for example a suspended laptop
			}
		case err := <-den:
			if conn.Reason() == "" && ctx.Err() == nil && !errors.Is(err, io.EOF) {
				s.log.Warn("den sound ended", "den", id, "err", err)
			}
			s.ended(ctx, c, id, conn.Reason())
			return
		case <-ctx.Done():
			return
		}
	}
}

func (s *sound) write(ctx context.Context, c *websocket.Conn, typ websocket.MessageType, msg []byte) error {
	ctx, cancel := context.WithTimeout(ctx, s.times.write)
	defer cancel()
	return c.Write(ctx, typ, msg)
}

// ended closes c after the end of the helper: the den stopped, or only its sound server ended.
func (s *sound) ended(ctx context.Context, c *websocket.Conn, id, reason string) {
	if reason == runner.ReasonStopped || !s.r.Running(ctx, id) {
		c.Close(closePortStopped, runner.ReasonStopped)
		return
	}
	c.Close(closeSoundEnded, "the sound server ended")
}

// read checks the frames of the helper and queues them for the client until the helper ends. The den is not trusted:
// the node gives the sequence numbers. A frame with a wrong type, size, length or time ends the connection, and also
// much more sound than real time.
func (s *sound) read(conn runner.PortConn, codec string, win *soundWindow, queue chan<- []byte) error {
	r := bufio.NewReaderSize(conn, 4096)
	var head [3]byte
	var beat, paid time.Time // paid: the messages so far are real time up to here
	var last uint32          // the time of the last sound
	for seq := uint32(1); ; {
		_ = conn.SetReadDeadline(time.Now().Add(s.times.den))
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return err
		}
		now := time.Now()
		if from := now.Add(-soundBurst * time.Second / soundRate); paid.Before(from) {
			paid = from
		}
		if paid = paid.Add(time.Second / soundRate); paid.After(now) {
			return errors.New("the sound helper sent much more than real time")
		}
		typ, n := head[0], int(binary.BigEndian.Uint16(head[1:]))
		payload := n - 4 // after the time
		ok := false
		switch typ {
		case soundAudio:
			ok = codec == runner.CodecPCM && payload == pcmFrame || codec == runner.CodecOpus && payload > 0 && payload <= maxOpusFrame
		case soundHeartbeat:
			ok = payload == 0
		}
		if !ok {
			return fmt.Errorf("the sound helper sent a frame of type %d with %d bytes", typ, n)
		}
		if typ == soundHeartbeat {
			msg := make([]byte, 1+n)
			msg[0] = typ
			if _, err := io.ReadFull(r, msg[1:]); err != nil {
				return err
			}
			if now.Sub(beat) >= s.times.beat && len(queue) < cap(queue) {
				beat = now
				queue <- msg
			}
			continue
		}
		start, err := r.Peek(min(n, 6)) // the time and the first bytes of the packet
		if err != nil {
			return err
		}
		if codec == runner.CodecOpus && !opus20ms(start[4:]) {
			return errors.New("the sound helper sent an Opus packet that is not 20 ms")
		}
		at := binary.BigEndian.Uint32(start)
		if seq > 1 && int32(at-last) < soundFrameMS { // the time wraps after 49 days
			return errors.New("the sound helper sent a time that does not go forward")
		}
		last = at
		if len(queue) == cap(queue) || !win.add(seq) {
			if _, err := r.Discard(n); err != nil {
				return err
			}
			seq++ // the client sees the gap
			continue
		}
		msg := make([]byte, 5+n)
		msg[0] = typ
		binary.BigEndian.PutUint32(msg[1:], seq)
		if _, err := io.ReadFull(r, msg[5:]); err != nil {
			return err
		}
		queue <- msg // only this goroutine sends, so there is room
		seq++
	}
}

// opus20ms reads the length of an Opus packet from its first bytes (RFC 6716, section 3.1): the length of its frames, and
// how many it has. The decoder of the client makes that much sound, also from a packet of some bytes.
func opus20ms(p []byte) bool {
	var frame int // in units of 2.5 ms
	switch config := p[0] >> 3; {
	case config < 12: // SILK: 10, 20, 40, 60 ms
		frame = []int{4, 8, 16, 24}[config%4]
	case config < 16: // hybrid: 10, 20 ms
		frame = 4 << (config % 2)
	default: // CELT: 2.5, 5, 10, 20 ms
		frame = 1 << (config % 4)
	}
	switch p[0] & 3 {
	case 0:
		return frame == 8
	case 1, 2:
		return 2*frame == 8
	}
	return len(p) > 1 && int(p[1]&0x3f)*frame == 8
}

// soundWindow holds the frames that the client did not ack yet.
type soundWindow struct {
	mu   sync.Mutex
	open []uint32
	last uint32
}

// add takes frame seq, unless soundInFlight frames wait for an ack.
func (w *soundWindow) add(seq uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.open) >= soundInFlight {
		return false
	}
	w.open = append(w.open, seq)
	w.last = seq
	return true
}

// ack drops the frames up to seq. It is false for a frame that the node did not send.
func (w *soundWindow) ack(seq uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq > w.last {
		return false
	}
	w.open = slices.DeleteFunc(w.open, func(s uint32) bool { return s <= seq })
	return true
}
