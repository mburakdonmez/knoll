package activity

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	batchEvery    = time.Second
	batchMax      = 200
	moveEvery     = 100 * time.Millisecond
	maxClipText   = 64 << 10
	maxClientMsg  = 1 << 16 // longest buffered client message (SetEncodings, SetDesktopSize)
	rfbVersionLen = 12
)

// RFB stages of the client stream (RFC 6143).
const (
	rfbVersion = iota
	rfbSecurity
	rfbAuth
	rfbInit
	rfbMessages
	rfbCut  // inside a ClientCutText payload
	rfbDead // capture stopped: the stream is not understood
)

// Display records one VNC connection: open and close always, and the input
// of the viewer (keys, pointer, clipboard) in detailed mode. It reads a copy
// of the RFB streams and never changes them.
type Display struct {
	l       *Log
	id      string
	c       Caller
	session string
	start   time.Time
	in, out atomic.Int64

	mu       sync.Mutex
	stage    int
	minor    int
	secType  int // -1 until known
	srv      []byte
	buf      []byte
	mask     byte
	x, y     int
	cutLeft  int64
	cutLen   int64
	cutHash  hash.Hash
	cutText  []byte
	cutStart time.Time

	batch      [][]any
	batchStart time.Time
	lastMove   time.Time
	keys       int
	clicks     int
	moves      int
	scrolls    int
	typed      []rune
	timer      *time.Timer
	closed     bool
}

// OpenDisplay logs display.open and returns the connection recorder.
func (l *Log) OpenDisplay(id string, c Caller) *Display {
	d := &Display{l: l, id: id, c: c, session: NewSession(), start: l.now(), secType: -1}
	e := c.Event(id, model.ActivityGroupDisplay, "display.open")
	e.Session, e.Text = d.session, "Opened the display"
	l.Add(e)
	return d
}

// Session is the id of the display session.
func (d *Display) Session() string { return d.session }

// Server reads bytes from the VNC server to the viewer. Only the handshake
// matters: protocol 3.3 servers choose the security type.
func (d *Display) Server(p []byte) {
	d.out.Add(int64(len(p)))
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.secType >= 0 || d.stage == rfbDead || len(d.srv) >= rfbVersionLen+4 {
		return
	}
	need := rfbVersionLen + 4 - len(d.srv)
	d.srv = append(d.srv, p[:min(need, len(p))]...)
	if len(d.srv) == rfbVersionLen+4 && d.minor == 3 {
		d.secType = int(binary.BigEndian.Uint32(d.srv[rfbVersionLen:]))
		d.parse(d.l.now())
	}
}

// Client reads bytes from the viewer to the VNC server.
func (d *Display) Client(p []byte) {
	d.in.Add(int64(len(p)))
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stage == rfbDead || d.closed {
		return
	}
	now := d.l.now()
	for len(p) > 0 && d.stage == rfbCut {
		p = d.cut(now, p)
	}
	if len(p) == 0 {
		return
	}
	if len(d.buf)+len(p) > maxClientMsg+8 {
		d.stop("a client message is too long")
		return
	}
	d.buf = append(d.buf, p...)
	d.parse(now)
}

// parse consumes complete client messages of d.buf.
func (d *Display) parse(now time.Time) {
	for d.stage != rfbDead {
		switch d.stage {
		case rfbVersion:
			if len(d.buf) < rfbVersionLen {
				return
			}
			var major, minor int
			if _, err := fmt.Sscanf(string(d.buf[:rfbVersionLen]), "RFB %03d.%03d\n", &major, &minor); err != nil || major != 3 {
				d.stop("unknown RFB version")
				return
			}
			if minor != 3 && minor != 7 {
				minor = 8
			}
			d.minor = minor
			d.buf = d.buf[rfbVersionLen:]
			d.stage = rfbSecurity
		case rfbSecurity:
			if d.minor != 3 {
				if len(d.buf) < 1 {
					return
				}
				d.secType = int(d.buf[0])
				d.buf = d.buf[1:]
			} else if d.secType < 0 {
				return
			}
			switch d.secType {
			case 1:
				d.stage = rfbInit
			case 2:
				d.stage = rfbAuth
			default:
				d.stop(fmt.Sprintf("security type %d is not readable", d.secType))
				return
			}
		case rfbAuth:
			if len(d.buf) < 16 {
				return
			}
			d.buf = d.buf[16:]
			d.stage = rfbInit
		case rfbInit:
			if len(d.buf) < 1 {
				return
			}
			d.buf = d.buf[1:]
			d.stage = rfbMessages
		case rfbMessages:
			if len(d.buf) == 0 {
				return
			}
			n, ok := d.msgLen()
			if !ok {
				return
			}
			if n < 0 {
				d.stop(fmt.Sprintf("client message %d is unknown", d.buf[0]))
				return
			}
			if d.buf[0] == 6 {
				d.startCut(now)
				continue
			}
			if len(d.buf) < n {
				return
			}
			d.message(now, d.buf[:n])
			d.buf = d.buf[n:]
		case rfbCut:
			rest := d.cut(now, d.buf)
			d.buf = append(d.buf[:0], rest...)
			if d.stage == rfbCut {
				return
			}
		}
	}
}

// msgLen is the length of the client message at d.buf; ok is false when
// more bytes are needed to know it, and the length is -1 for an unknown type.
func (d *Display) msgLen() (int, bool) {
	b := d.buf
	need := func(n int) bool { return len(b) >= n }
	switch b[0] {
	case 0:
		return 20, true
	case 2:
		if !need(4) {
			return 0, false
		}
		return 4 + 4*int(binary.BigEndian.Uint16(b[2:4])), true
	case 3:
		return 10, true
	case 4:
		return 8, true
	case 5:
		return 6, true
	case 6:
		if !need(8) {
			return 0, false
		}
		return 8, true
	case 150:
		return 10, true
	case 248:
		if !need(2) {
			return 0, false
		}
		if b[1] != 0 {
			return -1, true
		}
		return 12, true
	case 251:
		if !need(8) {
			return 0, false
		}
		return 8 + int(b[6])*16, true
	case 252:
		if !need(9) {
			return 0, false
		}
		return 9 + int(b[8]), true
	}
	return -1, true
}

func (d *Display) message(now time.Time, m []byte) {
	if !d.l.Detailed(d.id) {
		if m[0] == 5 {
			d.mask, d.x, d.y = m[1], int(binary.BigEndian.Uint16(m[2:4])), int(binary.BigEndian.Uint16(m[4:6]))
		}
		return
	}
	switch m[0] {
	case 4:
		if m[1] != 0 {
			d.key(now, binary.BigEndian.Uint32(m[4:8]))
		}
	case 248:
		if binary.BigEndian.Uint16(m[2:4]) != 0 {
			d.key(now, binary.BigEndian.Uint32(m[4:8]))
		}
	case 5:
		d.pointer(now, m[1], int(binary.BigEndian.Uint16(m[2:4])), int(binary.BigEndian.Uint16(m[4:6])))
	}
}

var buttons = [...]string{"left", "middle", "right"}
var scrolls = [...]string{"up", "down", "left", "right"}

func (d *Display) pointer(now time.Time, mask byte, x, y int) {
	changed := mask ^ d.mask
	for i, name := range buttons {
		bit := byte(1) << i
		if changed&bit == 0 {
			continue
		}
		if mask&bit != 0 {
			d.item(now, "c", name, x, y)
			d.clicks++
		} else {
			d.item(now, "u", name, x, y)
		}
	}
	for i, name := range scrolls {
		bit := byte(1) << (i + 3)
		if changed&bit != 0 && mask&bit != 0 {
			d.item(now, "s", name, x, y)
			d.scrolls++
		}
	}
	if changed == 0 && (x != d.x || y != d.y) {
		if n := len(d.batch); n > 0 && d.batch[n-1][1] == "m" && now.Sub(d.lastMove) < moveEvery {
			d.batch[n-1][2], d.batch[n-1][3] = x, y
		} else {
			d.item(now, "m", x, y)
			d.lastMove = now
			d.moves++
		}
	}
	d.mask, d.x, d.y = mask, x, y
}

func (d *Display) key(now time.Time, sym uint32) {
	name := KeyName(sym)
	d.item(now, "k", name)
	d.keys++
	switch {
	case sym == 0xff08:
		if n := len(d.typed); n > 0 {
			d.typed = d.typed[:n-1]
		}
	case sym == 0xff0d:
		d.typed = append(d.typed, '⏎')
	case sym == 0x20:
		d.typed = append(d.typed, ' ')
	case utf8.RuneCountInString(name) == 1:
		d.typed = append(d.typed, []rune(name)...)
	}
}

// item adds one input to the batch; a batch is one entry of at most a second.
func (d *Display) item(now time.Time, kind string, v ...any) {
	if len(d.batch) == 0 {
		d.batchStart = now
		if d.timer == nil {
			d.timer = time.AfterFunc(batchEvery, d.flushTimer)
		} else {
			d.timer.Reset(batchEvery)
		}
	}
	d.batch = append(d.batch, append([]any{now.Sub(d.batchStart).Milliseconds(), kind}, v...))
	if len(d.batch) >= batchMax || now.Sub(d.batchStart) >= batchEvery {
		d.flush()
	}
}

func (d *Display) flushTimer() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.flush()
}

// flush writes the batch as a display.input entry. The caller holds d.mu.
func (d *Display) flush() {
	if len(d.batch) == 0 {
		return
	}
	e := d.c.Event(d.id, model.ActivityGroupInput, "display.input")
	e.Detailed, e.Session, e.Time = true, d.session, d.batchStart
	e.Details = map[string]any{"items": d.batch, "keys": d.keys, "clicks": d.clicks, "moves": d.moves, "scrolls": d.scrolls}
	var parts []string
	if len(d.typed) > 0 {
		e.Details["typed"] = string(d.typed)
		parts = append(parts, fmt.Sprintf("typed %q", oneLine(string(d.typed), 60)))
	} else if d.keys > 0 {
		parts = append(parts, plural(d.keys, "key"))
	}
	if d.clicks > 0 {
		parts = append(parts, plural(d.clicks, "click"))
	}
	if d.scrolls > 0 {
		parts = append(parts, plural(d.scrolls, "scroll"))
	}
	if len(parts) == 0 {
		parts = append(parts, "moved the pointer")
	}
	e.Text = "Display input: " + strings.Join(parts, ", ")
	d.l.Add(e)
	d.batch = nil
	d.keys, d.clicks, d.moves, d.scrolls = 0, 0, 0, 0
	d.typed = nil
}

func plural(n int, s string) string {
	if n == 1 {
		return "1 " + s
	}
	return fmt.Sprintf("%d %ss", n, s)
}

// startCut begins a ClientCutText; a negative length is the extended format.
func (d *Display) startCut(now time.Time) {
	n := int64(int32(binary.BigEndian.Uint32(d.buf[4:8])))
	if n < 0 {
		n = -n
	}
	d.buf = d.buf[8:]
	d.cutLeft, d.cutLen, d.cutStart = n, n, now
	d.cutHash, d.cutText = sha256.New(), nil
	d.stage = rfbCut
	if n == 0 {
		d.endCut()
	}
}

// cut consumes clipboard bytes and returns the rest of p.
func (d *Display) cut(now time.Time, p []byte) []byte {
	n := int(min(int64(len(p)), d.cutLeft))
	d.cutHash.Write(p[:n])
	if room := maxClipText - len(d.cutText); room > 0 {
		d.cutText = append(d.cutText, p[:min(n, room)]...)
	}
	d.cutLeft -= int64(n)
	if d.cutLeft == 0 {
		d.endCut()
	}
	return p[n:]
}

func (d *Display) endCut() {
	d.stage = rfbMessages
	if !d.l.Detailed(d.id) {
		return
	}
	e := d.c.Event(d.id, model.ActivityGroupInput, "display.clipboard")
	e.Detailed, e.Session, e.Time = true, d.session, d.cutStart
	sum := hex.EncodeToString(d.cutHash.Sum(nil))
	e.Details = map[string]any{"length": d.cutLen, "sha256": sum}
	e.Text = fmt.Sprintf("Sent %d bytes to the clipboard of the den", d.cutLen)
	if d.l.ClipboardText(d.id) && utf8.Valid(d.cutText) {
		e.Details["text"] = string(d.cutText)
		if d.cutLen > maxClipText {
			e.Details["truncated"] = true
		}
	}
	d.l.Add(e)
	d.cutText = nil
}

// stop ends the capture of a stream that is not understood.
func (d *Display) stop(why string) {
	d.stage = rfbDead
	d.buf = nil
	if !d.l.Detailed(d.id) {
		return
	}
	e := d.c.Event(d.id, model.ActivityGroupLog, "activity.capture")
	e.Session, e.Result, e.Error = d.session, model.ActivityFailed, why
	e.Text = "Display input of this connection is not logged: " + why
	d.l.Add(e)
}

// Close writes the last batch and logs display.close.
func (d *Display) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	if d.timer != nil {
		d.timer.Stop()
	}
	d.flush()
	d.mu.Unlock()
	dur := d.l.now().Sub(d.start)
	e := d.c.Event(d.id, model.ActivityGroupDisplay, "display.close")
	e.Session, e.Text = d.session, "Closed the display after "+shortDuration(dur)
	e.Details = map[string]any{"duration_ms": dur.Milliseconds(), "bytes_in": d.in.Load(), "bytes_out": d.out.Load()}
	d.l.Add(e)
}

// KeyName names an X11 keysym: the character, or a key name.
func KeyName(sym uint32) string {
	if n, ok := keyNames[sym]; ok {
		return n
	}
	switch {
	case sym >= 0x20 && sym <= 0x7e, sym >= 0xa0 && sym <= 0xff:
		return string(rune(sym))
	case sym >= 0x01000100 && sym <= 0x0110ffff:
		return string(rune(sym - 0x01000000))
	case sym >= 0xffbe && sym <= 0xffd5:
		return fmt.Sprintf("F%d", sym-0xffbe+1)
	}
	return fmt.Sprintf("0x%x", sym)
}

var keyNames = map[uint32]string{
	0xff08: "BackSpace", 0xff09: "Tab", 0xff0d: "Return", 0xff1b: "Escape", 0xffff: "Delete",
	0xff50: "Home", 0xff51: "Left", 0xff52: "Up", 0xff53: "Right", 0xff54: "Down",
	0xff55: "PageUp", 0xff56: "PageDown", 0xff57: "End", 0xff63: "Insert",
	0xffe1: "Shift", 0xffe2: "Shift", 0xffe3: "Control", 0xffe4: "Control",
	0xffe9: "Alt", 0xffea: "Alt", 0xffeb: "Super", 0xffec: "Super", 0xffe7: "Meta", 0xffe8: "Meta",
	0xffe5: "CapsLock", 0xff8d: "KP_Enter", 0x20: "Space",
}
