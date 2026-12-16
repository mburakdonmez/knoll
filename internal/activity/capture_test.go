package activity

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func detailedFixture(t *testing.T, s model.ActivitySettings) *fixture {
	f := newFixture(t)
	s.Mode = model.ActivityDetailed
	if err := f.l.Register(den, "b1", "", &s); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) actions(action string) []model.ActivityEvent {
	var out []model.ActivityEvent
	for _, e := range f.page(den, Query{Detailed: true, Limit: 1000}).Events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	// oldest first
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func TestTerminalLines(t *testing.T) {
	f := detailedFixture(t, model.ActivitySettings{})
	term := f.l.OpenTerminal(den, user("ana@example.com"), 80, 24)
	in := []string{"ls -l", "a\r", "echo hii\x7f\x7fi", "\r\n", "sudo x\x1b[A\x1b[D\r", "pass", "wörd\r", "\x03", "vim\x1b", "\r", "half"}
	for _, s := range in {
		f.clk.add(100 * time.Millisecond)
		term.Input([]byte(s))
	}
	term.Output(1234)
	term.Close()
	var got []string
	for _, e := range f.actions("terminal.input") {
		if !e.Detailed || e.Session != term.Session() || e.Actor.Email != "ana@example.com" {
			t.Fatalf("entry %+v", e)
		}
		got = append(got, e.Details["text"].(string))
	}
	want := []string{"ls -la", "echo hi", "sudo x⟨up⟩⟨left⟩", "passwörd", "^C", "vim⟨esc⟩", "half"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines %q, want %q", got, want)
	}
	cl := f.actions("terminal.close")
	if len(cl) != 1 || cl[0].Details["bytes_out"] != float64(1234) || len(f.actions("terminal.open")) != 1 {
		t.Fatalf("open/close %+v", cl)
	}
}

func TestTerminalBasicModeKeepsNoInput(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	term := f.l.OpenTerminal(den, user("ana@example.com"), 80, 24)
	term.Input([]byte("secret\r"))
	term.Close()
	if n := len(f.actions("terminal.input")); n != 0 {
		t.Fatalf("%d input entries in basic mode", n)
	}
	if cl := f.actions("terminal.close"); len(cl) != 1 || cl[0].Details["bytes_in"] != float64(7) {
		t.Fatalf("close %+v", cl)
	}
}

func rfbKey(sym uint32, down bool) []byte {
	m := []byte{4, 0, 0, 0, 0, 0, 0, 0}
	if down {
		m[1] = 1
	}
	binary.BigEndian.PutUint32(m[4:], sym)
	return m
}

func rfbPointer(mask byte, x, y int) []byte {
	m := []byte{5, mask, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(m[2:], uint16(x))
	binary.BigEndian.PutUint16(m[4:], uint16(y))
	return m
}

func rfbCutText(text string) []byte {
	m := []byte{6, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(m[4:], uint32(len(text)))
	return append(m, text...)
}

// handshake38 is what a 3.8 client sends with VNC authentication, and
// SetEncodings and an update request after it.
func handshake38() [][]byte {
	enc := []byte{2, 0, 0, 2, 0, 0, 0, 7, 0xff, 0xff, 0xff, 0x21}
	return [][]byte{[]byte("RFB 003.008\n"), {2}, make([]byte, 16), {1}, enc, {3, 1, 0, 0, 0, 0, 4, 0, 3, 0}}
}

func TestDisplayCapture(t *testing.T) {
	f := detailedFixture(t, model.ActivitySettings{})
	d := f.l.OpenDisplay(den, user("ana@example.com"))
	send := func(b []byte) { d.Client(b) }
	for _, m := range handshake38() {
		send(m)
	}
	// "Hi", Return, with key releases; split one message over two writes.
	k := rfbKey('H', true)
	send(k[:3])
	send(k[3:])
	for _, m := range [][]byte{rfbKey('H', false), rfbKey('i', true), rfbKey(0xff0d, true)} {
		send(m)
	}
	// 30 moves in 300 ms: coalesced per 100 ms.
	for i := range 30 {
		f.clk.add(10 * time.Millisecond)
		send(rfbPointer(0, 100+i, 200))
	}
	send(rfbPointer(1, 130, 200)) // left press
	send(rfbPointer(0, 130, 200)) // release
	send(rfbPointer(8, 130, 200)) // wheel up
	send(rfbPointer(0, 130, 200))
	send(rfbCutText("pa55word"))
	d.Close()

	in := f.actions("display.input")
	if len(in) != 1 {
		t.Fatalf("%d display.input entries", len(in))
	}
	e := in[0]
	if e.Details["typed"] != "Hi⏎" || e.Details["keys"] != float64(3) || e.Details["clicks"] != float64(1) || e.Details["scrolls"] != float64(1) {
		t.Fatalf("summary %+v", e.Details)
	}
	moves := e.Details["moves"].(float64)
	if moves < 3 || moves > 4 {
		t.Fatalf("moves %v, want 3 or 4 (coalesced per 100 ms)", moves)
	}
	items := e.Details["items"].([]any)
	var kinds []string
	for _, it := range items {
		kinds = append(kinds, it.([]any)[1].(string))
	}
	if !strings.HasPrefix(strings.Join(kinds, ""), "kkkm") || !strings.HasSuffix(strings.Join(kinds, ""), "cus") {
		t.Fatalf("items %v", kinds)
	}
	cut := f.actions("display.clipboard")
	sum := sha256.Sum256([]byte("pa55word"))
	if len(cut) != 1 || cut[0].Details["sha256"] != hex.EncodeToString(sum[:]) || cut[0].Details["length"] != float64(8) || cut[0].Details["text"] != nil {
		t.Fatalf("clipboard %+v", cut)
	}
	if cl := f.actions("display.close"); len(cl) != 1 {
		t.Fatalf("close %+v", cl)
	}
}

func TestDisplayClipboardTextOptIn(t *testing.T) {
	f := detailedFixture(t, model.ActivitySettings{ClipboardText: true})
	d := f.l.OpenDisplay(den, user("ana@example.com"))
	for _, m := range handshake38() {
		d.Client(m)
	}
	c := rfbCutText("hello clipboard")
	d.Client(c[:10])
	d.Client(c[10:])
	d.Client(rfbKey('x', true))
	d.Close()
	cut := f.actions("display.clipboard")
	if len(cut) != 1 || cut[0].Details["text"] != "hello clipboard" {
		t.Fatalf("clipboard %+v", cut)
	}
	if in := f.actions("display.input"); len(in) != 1 || in[0].Details["typed"] != "x" {
		t.Fatalf("input after the cut %+v", in)
	}
}

func TestDisplayProtocol33AndUnknownMessage(t *testing.T) {
	f := detailedFixture(t, model.ActivitySettings{})
	d := f.l.OpenDisplay(den, user("ana@example.com"))
	d.Server([]byte("RFB 003.003\n"))
	d.Client([]byte("RFB 003.003\n"))
	d.Server([]byte{0, 0, 0, 2}) // VNC authentication
	d.Client(make([]byte, 16))
	d.Client([]byte{1})
	d.Client(rfbKey('q', true))
	d.Client([]byte{200, 1, 2, 3}) // not an RFB client message
	d.Client(rfbKey('z', true))
	d.Close()
	in := f.actions("display.input")
	if len(in) != 1 || in[0].Details["typed"] != "q" {
		t.Fatalf("input %+v", in)
	}
	if c := f.actions("activity.capture"); len(c) != 1 || c[0].Result != model.ActivityFailed {
		t.Fatalf("capture stop %+v", c)
	}
}

// TestInputOverhead measures the work the capture adds to each input
// message on the display path. It must stay under 2 ms at p99.
func TestInputOverhead(t *testing.T) {
	f := detailedFixture(t, model.ActivitySettings{})
	f.l.now = time.Now
	d := f.l.OpenDisplay(den, user("ana@example.com"))
	for _, m := range handshake38() {
		d.Client(m)
	}
	const n = 20000
	durs := make([]time.Duration, n)
	for i := range n {
		var m []byte
		switch i % 4 {
		case 0:
			m = rfbKey(uint32('a'+i%26), true)
		case 1:
			m = rfbKey(uint32('a'+i%26), false)
		default:
			m = rfbPointer(byte(i%2), i%1920, i%1080)
		}
		start := time.Now()
		d.Client(m)
		durs[i] = time.Since(start)
	}
	d.Close()
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	p50, p99, worst := durs[n/2], durs[n*99/100], durs[n-1]
	t.Logf("display input overhead per message: p50 %v, p99 %v, max %v", p50, p99, worst)
	if p99 > 2*time.Millisecond {
		t.Fatalf("p99 %v is over 2 ms", p99)
	}
	term := f.l.OpenTerminal(den, user("ana@example.com"), 80, 24)
	for i := range n {
		b := []byte{byte('a' + i%26)}
		if i%30 == 29 {
			b = []byte{'\r'}
		}
		start := time.Now()
		term.Input(b)
		durs[i] = time.Since(start)
	}
	term.Close()
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	t.Logf("terminal input overhead per write: p50 %v, p99 %v, max %v", durs[n/2], durs[n*99/100], durs[n-1])
	if durs[n*99/100] > 2*time.Millisecond {
		t.Fatalf("terminal p99 %v is over 2 ms", durs[n*99/100])
	}
}

// TestMeasureDetailedDiskUse plays 10 minutes of active desktop use and of
// terminal use on a fake clock and reports the disk use per hour. The
// figures go into Estimate and docs/activity.md.
func TestMeasureDetailedDiskUse(t *testing.T) {
	size := func(f *fixture) (int64, int64) {
		f.l.Flush()
		if _, err := f.l.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		st, _ := f.l.Status(den)
		info, _ := os.Stat(f.path)
		wal, _ := os.Stat(f.path + "-wal")
		n := info.Size()
		if wal != nil {
			n += wal.Size()
		}
		return st.DetailedBytes, n
	}
	const minutes = 10
	// Desktop: the pointer moves at 60 Hz half of the time, 3 keys a second
	// a quarter of the time, a click every 5 s, a wheel step every 2 s.
	f := detailedFixture(t, model.ActivitySettings{})
	_, base := size(f)
	d := f.l.OpenDisplay(den, user("ana@example.com"))
	for _, m := range handshake38() {
		d.Client(m)
	}
	step := time.Second / 60
	for i := range minutes * 60 * 60 {
		f.clk.add(step)
		sec := i / 60
		if sec%2 == 0 {
			d.Client(rfbPointer(0, i%1920, (i/7)%1080))
		}
		if sec%4 == 1 && i%20 == 0 {
			d.Client(rfbKey(uint32('a'+i%26), true))
			d.Client(rfbKey(uint32('a'+i%26), false))
		}
		if i%300 == 0 {
			d.Client(rfbPointer(1, 500, 500))
			d.Client(rfbPointer(0, 500, 500))
		}
		if i%120 == 0 {
			d.Client(rfbPointer(16, 500, 500))
			d.Client(rfbPointer(0, 500, 500))
		}
	}
	d.Close()
	logical, file := size(f)
	desktop := float64(logical) * 60 / minutes / mb
	desktopFile := float64(file-base) * 60 / minutes / mb
	t.Logf("desktop: %.2f MB per hour (%.2f MB per hour of database file)", desktop, desktopFile)

	// Terminal: 3 keys a second, a line every 25 keys.
	g := detailedFixture(t, model.ActivitySettings{})
	_, base = size(g)
	term := g.l.OpenTerminal(den, user("ana@example.com"), 80, 24)
	for i := range minutes * 60 * 3 {
		g.clk.add(time.Second / 3)
		b := []byte{byte('a' + i%26)}
		if i%25 == 24 {
			b = []byte{'\r'}
		}
		term.Input(b)
	}
	term.Close()
	logical, file = size(g)
	terminal := float64(logical) * 60 / minutes / mb
	terminalFile := float64(file-base) * 60 / minutes / mb
	t.Logf("terminal: %.2f MB per hour (%.2f MB per hour of database file)", terminal, terminalFile)
	if desktop > Estimate.DesktopMBPerHour || terminal > Estimate.TerminalMBPerHour {
		t.Fatalf("measured %.2f / %.2f MB per hour is over the estimate %+v", desktop, terminal, Estimate)
	}
	codecCost(t, append(plainBodies(f), plainBodies(g)...))
}

func plainBodies(f *fixture) [][]byte {
	rows, err := f.l.db.Query(`SELECT fmt, body FROM events`)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var format int64
		var stored []byte
		if err := rows.Scan(&format, &stored); err != nil {
			f.t.Fatal(err)
		}
		plain, err := decodeBody(format, stored)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, plain)
	}
	return out
}

// codecCost reports the compression cost of one entry and the read speed. It checks the limit
// (p99 under 2 ms) only with KNOLL_ACTIVITY_BENCH=1: wall-clock times in the parallel race suite
// measure the load of the machine (p99 up to 90 ms there, 0.7 ms alone), not the codec.
func codecCost(t *testing.T, bodies [][]byte) {
	durs := make([]time.Duration, 0, len(bodies))
	stored := make([][]byte, 0, len(bodies))
	formats := make([]int, 0, len(bodies))
	for _, b := range bodies {
		start := time.Now()
		s, f := encodeBody(b)
		durs = append(durs, time.Since(start))
		stored, formats = append(stored, s), append(formats, f)
	}
	sort.Slice(durs, func(i, j int) bool { return durs[i] < durs[j] })
	n := len(durs)
	start := time.Now()
	for i, s := range stored {
		plain, err := decodeBody(int64(formats[i]), s)
		if err != nil {
			t.Fatal(err)
		}
		var e model.ActivityEvent
		if err := json.Unmarshal(plain, &e); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("compression of %d entries: p50 %v, p99 %v, max %v; read (decode and parse) %.0f entries/s",
		n, durs[n/2], durs[n*99/100], durs[n-1], float64(n)/time.Since(start).Seconds())
	if os.Getenv("KNOLL_ACTIVITY_BENCH") == "1" && durs[n*99/100] > 2*time.Millisecond {
		t.Fatalf("compression p99 %v is over 2 ms", durs[n*99/100])
	}
}
