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
	closeSoundMany  websocket.StatusCode = 4011 // too many listeners or microphones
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
	soundInFlight = 500 / soundFrameMS // frames without an ack, also between the node and a microphone helper
	maxOpusFrame  = 1276
	pcmFrame      = 1920 // 20 ms at 24 kHz, stereo, 16 bit
	pcmVoice      = 960  // the same in mono, from a microphone
	audioHead     = 9    // before the frame of a sound message
	ackSize       = 5

	// The helper sends 50 frames or acks and one heartbeat each second. More comes only after the engine or the computer
	// stopped for some time.
	soundRate  = 100  // messages per second
	soundBurst = 1000 // messages at once

	// A microphone sends 50 frames each second. The clock of its computer can be a little fast, and a browser that
	// stopped for some time sends the frames of that time at once.
	voiceRate  = 55
	voiceBurst = 250
)

// soundTimes are the time limits of a sound connection.
type soundTimes struct {
	den   time.Duration // no frame from the helper, which sends a heartbeat each second
	ack   time.Duration // no ack from a listener, which answers each heartbeat, or no sound from a microphone
	write time.Duration // one message to the client
	beat  time.Duration // the least time between two heartbeats to the client
}

var defaultSoundTimes = soundTimes{den: 10 * time.Second, ack: 15 * time.Second, write: 10 * time.Second, beat: 500 * time.Millisecond}

// soundHeader is the first message of a sound connection.
type soundHeader struct {
	Codec    string `json:"codec"`
	Rate     int    `json:"rate"`
	Channels int    `json:"channels"`
	FrameMS  int    `json:"frame_ms"`
}

// soundRunner is what the sound endpoints need from the runner.
type soundRunner interface {
	CheckSound(ctx context.Context, id string) error
	OpenSpeaker(ctx context.Context, id, codec string) (runner.PortConn, string, error)
	OpenMicrophone(ctx context.Context, id, codec string) (runner.PortConn, string, error)
	Running(ctx context.Context, id string) bool
}

type sound struct {
	r     soundRunner
	fail  func(w http.ResponseWriter, req *http.Request, err error)
	log   *slog.Logger
	times soundTimes

	// The activity log.
	openSpeaker    func(id string, c activity.Caller, codec string) func(bytes int64)
	openMicrophone func(id string, c activity.Caller, codec string) func(bytes int64)
}

// accept opens the WebSocket of a sound call. c is nil after a refusal.
func (s *sound) accept(w http.ResponseWriter, req *http.Request) (c *websocket.Conn, id, codec string) {
	id, codec = req.PathValue("id"), req.URL.Query().Get("codec")
	switch codec {
	case "":
		codec = runner.CodecOpus
	case runner.CodecOpus, runner.CodecPCM:
	default:
		s.fail(w, req, &runner.Error{Code: model.ErrBadRequest, Message: "codec must be opus or pcm"})
		return nil, "", ""
	}
	if err := s.r.CheckSound(req.Context(), id); err != nil {
		s.fail(w, req, err)
		return nil, "", ""
	}
	// No Origin check: the local server or the relay checked the token of the caller before this handler, and a browser
	// never sends that token by itself (it is not a cookie). A call through a relay has no Origin here, because the
	// relay removes it, so a check would say nothing about it.
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return nil, "", ""
	}
	return c, id, codec
}

// soundReader has the end of the goroutine that reads the messages of a client. A close waits for the answer of the client,
// and a client that is gone gives none for a long time. So the den must be free before each close.
type soundReader struct {
	c          *websocket.Conn
	ctx, good  context.Context // ctx ends with the reader, and good also with a refused message
	stop, free context.CancelFunc
	closed     chan struct{}
}

func newSoundReader(ctx context.Context, c *websocket.Conn) *soundReader {
	r := &soundReader{c: c, closed: make(chan struct{})}
	r.ctx, r.stop = context.WithCancel(ctx)
	r.good, r.free = context.WithCancel(r.ctx)
	return r
}

// refuse closes the connection after a wrong message. The handler frees the den at the same time.
func (r *soundReader) refuse(why string) {
	r.free()
	r.c.Close(websocket.StatusPolicyViolation, why)
}

// done is the end of the goroutine.
func (r *soundReader) done() {
	r.stop()
	close(r.closed)
}

// end is the end of the handler. It waits for the goroutine, so that the client gets the close code.
func (r *soundReader) end() {
	r.stop()
	<-r.closed
}

// opened reports whether the helper of c runs. If not, it closes c with the reason.
func (s *sound) opened(ctx context.Context, c *websocket.Conn, id string, conn runner.PortConn, err error) bool {
	switch {
	case ctx.Err() != nil:
		if err == nil {
			conn.Close()
		}
	case errors.Is(err, runner.ErrNoSoundServer): // a close reason has at most 123 bytes, so it is not err
		c.Close(closeSoundNone, runner.ErrNoSoundServer.Error())
	case errors.Is(err, runner.ErrTooManyListeners):
		c.Close(closeSoundMany, runner.ErrTooManyListeners.Error())
	case errors.Is(err, runner.ErrTooManyMicrophones):
		c.Close(closeSoundMany, runner.ErrTooManyMicrophones.Error())
	case errors.Is(err, runner.ErrNoSoundPort):
		c.Close(closeSoundPort, runner.ErrNoSoundPort.Error())
	case errors.Is(err, runner.ErrSoundPortBusy):
		c.Close(closeSoundBusy, runner.ErrSoundPortBusy.Error())
	case err != nil:
		s.log.Warn("den sound did not start", "den", id, "err", err)
		s.ended(ctx, c, id, "")
	default:
		return true
	}
	return false
}

// header sends the first message.
func (s *sound) header(ctx context.Context, c *websocket.Conn, codec string, channels int) error {
	h := soundHeader{Codec: codec, Rate: 48000, Channels: channels, FrameMS: soundFrameMS}
	if codec == runner.CodecPCM {
		h.Rate = 24000
	}
	head, _ := json.Marshal(h)
	return s.write(ctx, c, websocket.MessageText, head)
}

// speaker sends the sound of a desktop den to one listener. The den gets nothing from the listener: the node reads only
// acks and drops the sound that the listener is too slow for.
func (s *sound) speaker(w http.ResponseWriter, req *http.Request) {
	c, id, codec := s.accept(w, req)
	if c == nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(ackSize)
	in := newSoundReader(req.Context(), c)
	defer in.end()
	ctx := in.ctx
	var win soundWindow
	var lastAck atomic.Int64
	go func() {
		defer in.done()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageBinary || len(data) != ackSize || data[0] != soundAck || !win.ack(binary.BigEndian.Uint32(data[1:])) {
				in.refuse("this connection takes only acks")
				return
			}
			lastAck.Store(time.Now().UnixNano())
		}
	}()

	conn, codec, err := s.r.OpenSpeaker(in.good, id, codec)
	if !s.opened(in.good, c, id, conn, err) {
		return
	}
	defer conn.Close()
	if err := s.header(ctx, c, codec, 2); err != nil {
		return
	}
	var sent int64
	end := s.openSpeaker(id, activity.CallerFrom(req.Context()), codec)
	free := sync.OnceFunc(func() {
		conn.Close()
		end(sent)
	})
	defer free()
	lastAck.Store(time.Now().UnixNano())

	// The queue has room for each frame without an ack, and for some heartbeats. So the reader never waits for the
	// client, and no sound collects in the den or on the way.
	queue := make(chan []byte, soundInFlight+2)
	den := make(chan error, 1)
	go func() { den <- s.read(conn, codec, &win, queue, nil) }()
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
			reason := conn.Reason()
			if reason == "" && in.good.Err() == nil && !errors.Is(err, io.EOF) {
				s.log.Warn("den sound ended", "den", id, "err", err)
			}
			free()
			s.ended(ctx, c, id, reason)
			return
		case <-in.good.Done():
			return
		}
	}
}

// microphone plays the sound of one client on the microphone of a desktop den. The client is not trusted: the node checks
// each message, and keeps only one. The acks come from the helper in the den, so they measure the whole way. While the den
// is slow, the client gets none and drops its sound. A client that sends more loses it here, so the buffers of the
// connection to the den never hold more than soundInFlight frames.
func (s *sound) microphone(w http.ResponseWriter, req *http.Request) {
	c, id, codec := s.accept(w, req)
	if c == nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(audioHead + maxOpusFrame)
	in := newSoundReader(req.Context(), c)
	defer in.end()
	ctx := in.ctx
	started, frames := make(chan string, 1), make(chan []byte)
	go func() {
		defer in.done()
		v := voice{pace: soundPace{rate: voiceRate, burst: voiceBurst}}
		for {
			typ, msg, err := c.Read(ctx)
			if err != nil {
				return
			}
			if v.codec == "" {
				select {
				case v.codec = <-started:
				default:
				}
			}
			if typ != websocket.MessageBinary || !v.check(msg, time.Now()) {
				in.refuse("this connection takes only the sound of a microphone, in real time")
				return
			}
			select {
			case frames <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	conn, codec, err := s.r.OpenMicrophone(in.good, id, codec)
	if !s.opened(in.good, c, id, conn, err) {
		return
	}
	defer conn.Close()
	started <- codec
	if err := s.header(ctx, c, codec, 1); err != nil {
		return
	}
	var got int64
	end := s.openMicrophone(id, activity.CallerFrom(req.Context()), codec)
	free := sync.OnceFunc(func() {
		conn.Close()
		end(got)
	})
	defer free()
	heard := time.Now()

	var win soundWindow
	beats, acks := make(chan []byte, 2), make(chan uint32, 1)
	den := make(chan error, 1)
	go func() { den <- s.read(conn, "", &win, beats, acks) }() // no codec: the helper sends no sound
	stop := func(err error) {
		reason := conn.Reason()
		if reason == "" && in.good.Err() == nil && !errors.Is(err, io.EOF) {
			s.log.Warn("den microphone ended", "den", id, "err", err)
		}
		free()
		s.ended(ctx, c, id, reason)
	}
	for {
		select {
		case msg := <-frames:
			heard = time.Now()
			if !win.add(binary.BigEndian.Uint32(msg[1:])) {
				continue
			}
			got += int64(len(msg))
			// The frame of the helper has the number where the message has the time.
			copy(msg[5:], msg[1:5])
			frame := msg[2:]
			frame[0] = soundAudio
			binary.BigEndian.PutUint16(frame[1:], uint16(len(frame)-3))
			_ = conn.SetWriteDeadline(heard.Add(s.times.write))
			if _, err := conn.Write(frame); err != nil {
				stop(err)
				return
			}
		case seq := <-acks:
			var ack [ackSize]byte
			ack[0] = soundAck
			binary.BigEndian.PutUint32(ack[1:], seq)
			if err := s.write(ctx, c, websocket.MessageBinary, ack[:]); err != nil {
				return
			}
		case msg := <-beats:
			if time.Since(heard) > s.times.ack {
				return // the client is gone, for example a suspended laptop
			}
			if err := s.write(ctx, c, websocket.MessageBinary, msg); err != nil {
				return
			}
		case err := <-den:
			stop(err)
			return
		case <-in.good.Done():
			return
		}
	}
}

// voice checks the messages of a microphone.
type voice struct {
	codec   string // empty before the helper runs: no message is right then
	pace    soundPace
	begun   bool
	seq, ms uint32 // of the last message
}

func (v *voice) check(msg []byte, now time.Time) bool {
	if len(msg) <= audioHead || msg[0] != soundAudio || !v.pace.take(now) {
		return false
	}
	switch frame := msg[audioHead:]; v.codec {
	case runner.CodecOpus:
		if len(frame) > maxOpusFrame || !opus20ms(frame) {
			return false
		}
	case runner.CodecPCM:
		if len(frame) != pcmVoice {
			return false
		}
	default:
		return false
	}
	seq, ms := binary.BigEndian.Uint32(msg[1:]), binary.BigEndian.Uint32(msg[5:])
	if v.begun && (int32(seq-v.seq) < 1 || int32(ms-v.ms) < soundFrameMS) {
		return false
	}
	v.begun, v.seq, v.ms = true, seq, ms
	return true
}

// soundPace permits rate messages each second, and burst at once after a pause.
type soundPace struct {
	rate, burst int
	paid        time.Time // the messages so far are real time up to here
}

func (p *soundPace) take(now time.Time) bool {
	one := time.Second / time.Duration(p.rate)
	if from := now.Add(-time.Duration(p.burst) * one); p.paid.Before(from) {
		p.paid = from
	}
	p.paid = p.paid.Add(one)
	return !p.paid.After(now)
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
// much more sound than real time. A microphone has acks, which holds the newest ack of the helper.
func (s *sound) read(conn runner.PortConn, codec string, win *soundWindow, queue chan<- []byte, acks chan uint32) error {
	r := bufio.NewReaderSize(conn, 4096)
	var head [3]byte
	pace := soundPace{rate: soundRate, burst: soundBurst}
	var beat time.Time
	var last uint32 // the time of the last sound
	for seq := uint32(1); ; {
		_ = conn.SetReadDeadline(time.Now().Add(s.times.den))
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return err
		}
		now := time.Now()
		if !pace.take(now) {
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
		case soundAck:
			ok = payload == 0 && acks != nil
		}
		if !ok {
			return fmt.Errorf("the sound helper sent a frame of type %d with %d bytes", typ, n)
		}
		if typ == soundAck {
			var body [4]byte
			if _, err := io.ReadFull(r, body[:]); err != nil {
				return err
			}
			seq := binary.BigEndian.Uint32(body[:])
			if !win.ack(seq) {
				return errors.New("the sound helper acked a frame that it did not get")
			}
			select {
			case <-acks: // an ack also counts for the frames before it
			default:
			}
			acks <- seq // only this goroutine sends, so there is room
			continue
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

// soundWindow holds the frames without an ack: of a listener, or of the helper of a microphone.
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
