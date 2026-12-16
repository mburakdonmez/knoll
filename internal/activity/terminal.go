package activity

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Event is the base of an entry of den id made by c.
func (c Caller) Event(id, group, action string) model.ActivityEvent {
	return model.ActivityEvent{
		Den: id, Group: group, Action: action, Actor: c.Actor, Via: c.Via, Relay: c.Relay,
		IP: c.IP, RequestID: c.RequestID, Result: model.ActivityOK,
	}
}

// NewSession is a random session id.
func NewSession() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

const maxLine = 4096

// Terminal records one terminal session: open and close always, and the
// input lines in detailed mode.
type Terminal struct {
	l       *Log
	id      string
	c       Caller
	session string
	start   time.Time
	in, out atomic.Int64

	mu        sync.Mutex
	line      strings.Builder
	runes     int
	keys      int
	lineStart time.Time
	esc       []byte // an escape sequence in progress
	partial   []byte // an incomplete UTF-8 character
	closed    bool
	prevCR    bool
}

// OpenTerminal logs terminal.open and returns the session recorder.
func (l *Log) OpenTerminal(id string, c Caller, cols, rows int) *Terminal {
	t := &Terminal{l: l, id: id, c: c, session: NewSession(), start: l.now()}
	e := c.Event(id, model.ActivityGroupCommands, "terminal.open")
	e.Session, e.Text = t.session, "Opened a terminal"
	e.Details = map[string]any{"cols": cols, "rows": rows}
	l.Add(e)
	return t
}

// Session is the id of the terminal session.
func (t *Terminal) Session() string { return t.session }

// Input records keystrokes sent to the terminal.
func (t *Terminal) Input(p []byte) {
	t.in.Add(int64(len(p)))
	if !t.l.Detailed(t.id) {
		return
	}
	now := t.l.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	if len(t.partial) > 0 {
		p = append(t.partial, p...)
		t.partial = nil
	}
	for len(p) > 0 {
		if len(t.esc) > 0 {
			p = t.escape(p)
			continue
		}
		b := p[0]
		afterCR := t.prevCR
		t.prevCR = b == '\r'
		switch {
		case b == 0x1b && len(p) == 1:
			t.add(now, "⟨esc⟩")
		case b == 0x1b:
			t.esc = append(t.esc[:0], b)
			p = p[1:]
			continue
		case b == '\n' && afterCR:
		case b == '\r' || b == '\n':
			t.keys++
			t.emit(now)
		case b == 0x7f || b == 0x08:
			t.keys++
			t.backspace()
		case b == '\t':
			t.add(now, "⇥")
		case b == 0x03 || b == 0x04:
			t.add(now, "^"+string(rune('@'+b)))
			t.emit(now)
		case b < 0x20:
			t.add(now, "^"+string(rune('@'+b)))
		case b < utf8.RuneSelf:
			t.add(now, string(rune(b)))
		default:
			if !utf8.FullRune(p) {
				t.partial = append([]byte(nil), p...)
				return
			}
			r, n := utf8.DecodeRune(p)
			t.add(now, string(r))
			p = p[n:]
			continue
		}
		p = p[1:]
	}
}

// escape consumes an escape sequence (arrows, home, end, delete, paste marks).
func (t *Terminal) escape(p []byte) []byte {
	for len(p) > 0 {
		b := p[0]
		p = p[1:]
		t.esc = append(t.esc, b)
		if len(t.esc) == 2 && b != '[' && b != 'O' {
			t.add(t.l.now(), "⟨alt-"+string(rune(b))+"⟩")
			t.esc = t.esc[:0]
			return p
		}
		if len(t.esc) > 2 && b >= 0x40 && b <= 0x7e || len(t.esc) > 16 {
			t.add(t.l.now(), escName(string(t.esc[1:])))
			t.esc = t.esc[:0]
			return p
		}
	}
	return p
}

func escName(seq string) string {
	switch seq {
	case "[A", "OA":
		return "⟨up⟩"
	case "[B", "OB":
		return "⟨down⟩"
	case "[C", "OC":
		return "⟨right⟩"
	case "[D", "OD":
		return "⟨left⟩"
	case "[H", "OH", "[1~":
		return "⟨home⟩"
	case "[F", "OF", "[4~":
		return "⟨end⟩"
	case "[3~":
		return "⟨del⟩"
	case "[200~", "[201~":
		return ""
	}
	return "⟨esc⟩"
}

func (t *Terminal) add(now time.Time, s string) {
	if s == "" {
		return
	}
	t.keys++
	if t.runes == 0 {
		t.lineStart = now
	}
	if t.runes >= maxLine {
		return
	}
	t.line.WriteString(s)
	t.runes += utf8.RuneCountInString(s)
}

func (t *Terminal) backspace() {
	s := t.line.String()
	if s == "" {
		return
	}
	_, n := utf8.DecodeLastRuneInString(s)
	t.line.Reset()
	t.line.WriteString(s[:len(s)-n])
	t.runes--
}

// emit writes the current line as a terminal.input entry.
func (t *Terminal) emit(now time.Time) {
	if t.keys == 0 {
		return
	}
	text := t.line.String()
	start := t.lineStart
	if start.IsZero() {
		start = now
	}
	e := t.c.Event(t.id, model.ActivityGroupInput, "terminal.input")
	e.Detailed, e.Session, e.Time = true, t.session, start
	e.Text = "Typed: " + oneLine(text, 120)
	e.Details = map[string]any{"text": text, "keys": t.keys, "duration_ms": now.Sub(start).Milliseconds()}
	if t.runes >= maxLine {
		e.Details["truncated"] = true
	}
	t.l.Add(e)
	t.line.Reset()
	t.runes, t.keys = 0, 0
	t.lineStart = time.Time{}
}

// Output counts bytes from the terminal to the viewer.
func (t *Terminal) Output(n int) { t.out.Add(int64(n)) }

// Close writes the last partial line and logs terminal.close.
func (t *Terminal) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	now := t.l.now()
	if t.keys > 0 && t.l.Detailed(t.id) {
		t.emit(now)
	}
	t.mu.Unlock()
	e := t.c.Event(t.id, model.ActivityGroupCommands, "terminal.close")
	d := now.Sub(t.start)
	e.Session, e.Text = t.session, "Closed a terminal after "+shortDuration(d)
	e.Details = map[string]any{"duration_ms": d.Milliseconds(), "bytes_in": t.in.Load(), "bytes_out": t.out.Load()}
	t.l.Add(e)
}

// oneLine cuts s to n characters on one line.
func oneLine(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}
