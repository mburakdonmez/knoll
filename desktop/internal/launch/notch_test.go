package launch

import (
	"fmt"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A 14-inch MacBook Pro: 1512x982 points, 32 pt notch from x=663 to x=849.
var macBookPro14 = Screen{
	Frame:      Rect{X: 0, Y: 0, W: 1512, H: 982},
	VisibleTop: 950,
	SafeTop:    32,
	LeftAux:    Rect{X: 0, Y: 950, W: 663, H: 32},
	RightAux:   Rect{X: 849, Y: 950, W: 663, H: 32},
}

// An external display at x=1512, origin y=-200, menu bar 25 pt, no notch.
var external = Screen{Frame: Rect{X: 1512, Y: -200, W: 2560, H: 1440}, VisibleTop: 1215}

func TestCollapsedIsNotchHighAndExtendsRightForTheCount(t *testing.T) {
	widths := map[int]float64{}
	for _, c := range []struct {
		count int
		text  string
		glyph bool
	}{{1, "1", true}, {9, "9", true}, {10, "10", true}, {99, "99", true}, {100, "99+", false}, {12345, "99+", false}} {
		l := LayoutNotch(macBookPro14, c.count, 200)
		p := l.Collapsed.Panel
		if !l.HasNotch || p.H != 32 || p.Y+p.H != 982 {
			t.Fatalf("%d: collapsed %+v is not exactly the notch band at the top", c.count, p)
		}
		if p.X != 663 {
			t.Errorf("%d: collapsed starts at %v, want the notch left edge 663 (no extension to the left)", c.count, p.X)
		}
		ext := p.X + p.W - 849
		if ext <= 0 || ext > maxPillExtension {
			t.Errorf("%d: extension right of the notch %v, want 0 < ext <= %d", c.count, ext, maxPillExtension)
		}
		f := l.Collapsed
		if f.CountText != c.text {
			t.Errorf("%d: text %q, want %q", c.count, f.CountText, c.text)
		}
		if (f.Glyph.W > 0) != c.glyph {
			t.Errorf("%d: glyph %+v, want shown=%v", c.count, f.Glyph, c.glyph)
		}
		// The count sits right of the notch, inside the panel, with the padding at the end.
		if f.Count.X+p.X < 849 || f.Count.X+f.Count.W != p.W-pillPad || f.Count.H != 32 || f.Count.Y != 0 {
			t.Errorf("%d: count box %+v in panel %+v", c.count, f.Count, p)
		}
		if f.Glyph.W > 0 && (f.Glyph.X+p.X < 849 || f.Glyph.X+f.Glyph.W > f.Count.X) {
			t.Errorf("%d: glyph %+v overlaps the notch or the count %+v", c.count, f.Glyph, f.Count)
		}
		widths[c.count] = p.W
	}
	if !(widths[1] == widths[9] && widths[9] < widths[10] && widths[10] == widths[99]) {
		t.Errorf("widths 1, 9, 10, 99: %v %v %v %v; one digit < two digits", widths[1], widths[9], widths[10], widths[99])
	}
	if widths[12345] != widths[100] {
		t.Errorf("99+ widths differ: %v %v", widths[100], widths[12345])
	}
}

func TestExpandedGrowsDownCenteredOnTheNotch(t *testing.T) {
	l := LayoutNotch(macBookPro14, 7, 300)
	e := l.Expanded
	if e.Panel.W != NotchWidth || e.Panel.H != 32+300 || e.Panel.Y+e.Panel.H != 982 {
		t.Fatalf("expanded %+v, want %v wide, 332 high, top at 982", e.Panel, NotchWidth)
	}
	if e.Panel.X+e.Panel.W/2 != (663+849)/2.0 {
		t.Errorf("expanded not centered on the notch: %+v", e.Panel)
	}
	if e.Web != (Box{X: 0, Y: 32, W: NotchWidth, H: 300}) {
		t.Errorf("list box %+v, want under the band, full width", e.Web)
	}
	// The count keeps its place on the screen in both states.
	c := l.Collapsed
	if c.Count.X+c.Panel.X != e.Count.X+e.Panel.X || c.Glyph.X+c.Panel.X != e.Glyph.X+e.Panel.X {
		t.Errorf("count moves: collapsed %v, expanded %v", c.Count.X+c.Panel.X, e.Count.X+e.Panel.X)
	}
	// Collapsed, the list keeps its screen place and lies outside the panel (clipped).
	if c.Web.X+c.Panel.X != e.Web.X+e.Panel.X || c.Web.Y < c.Panel.H {
		t.Errorf("collapsed list box %+v", c.Web)
	}
	if c.RoundTop || e.RoundTop {
		t.Error("with a notch only the bottom corners are round")
	}
}

func TestNoNotchPillTopCenterUnderTheMenuBar(t *testing.T) {
	l := LayoutNotch(external, 3, 150)
	if l.HasNotch {
		t.Fatal("notch detected on a display without one")
	}
	c, e := l.Collapsed, l.Expanded
	if c.Panel.H != 25 || c.Panel.Y+c.Panel.H != 1215 {
		t.Errorf("collapsed %+v, want 25 pt (the menu bar) high under the menu bar at 1215", c.Panel)
	}
	if c.Panel.X+c.Panel.W/2 != 1512+1280 || e.Panel.X+e.Panel.W/2 != 1512+1280 {
		t.Errorf("not top-center: %+v %+v", c.Panel, e.Panel)
	}
	if !c.RoundTop || c.Radius != 12.5 {
		t.Errorf("collapsed pill radius %v round top %v", c.Radius, c.RoundTop)
	}
	if e.Panel.H != 25+150 || e.Panel.Y+e.Panel.H != 1215 {
		t.Errorf("expanded %+v", e.Panel)
	}
	// A safe-area inset alone (no auxiliary areas) is not a notch.
	s := external
	s.SafeTop = 24
	if LayoutNotch(s, 1, 0).HasNotch {
		t.Error("safe-area inset without auxiliary areas counted as a notch")
	}
}

func TestExpandedStaysOnTheScreen(t *testing.T) {
	small := Screen{Frame: Rect{X: 0, Y: 0, W: 300, H: 600}, VisibleTop: 576}
	e := LayoutNotch(small, 1, 100).Expanded.Panel
	if e.X != 0 || e.W != NotchWidth {
		t.Errorf("expanded %+v on a 300 pt wide screen, want x clamped to 0", e)
	}
}

func TestContentHeight(t *testing.T) {
	base := float64(ListPadTop + FooterHeight)
	if got := NotchContentHeight(nil, 0); got != base+EmptyRowHeight {
		t.Errorf("empty: %v", got)
	}
	for n := 1; n <= model.NotchMaxItemsMax; n++ {
		items := make([]NotchItem, n)
		if got, want := NotchContentHeight(items, 0), base+float64(n*RowHeight); got != want {
			t.Errorf("%d rows: %v, want %v", n, got, want)
		}
		items[0] = NotchItem{Preview: true}
		if got, want := NotchContentHeight(items, 2), base+float64(n*RowHeight+MoreRowHeight); got != want {
			t.Errorf("%d rows, 1 preview, +2: %v, want %v", n, got, want)
		}
	}
}

func denAt(name string, kind model.DenKind, state model.DenState, created time.Time, active *time.Time) NodeDen {
	return NodeDen{Den: model.Den{ID: name, Name: name, Kind: kind, State: state, CreatedAt: created, LastActiveAt: active}, NodeRef: "n1", NodeName: "mac"}
}

func TestNotchListOrderCapAndPreviews(t *testing.T) {
	t0 := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	at := func(m int) *time.Time { v := t0.Add(time.Duration(m) * time.Minute); return &v }
	var bs []NodeDen
	// 7 running (3 desktop), 2 stopped. Last use: b7 newest ... b1 oldest; b0 never used, created last.
	for i := 1; i <= 7; i++ {
		kind := model.KindShell
		if i%3 == 0 || i == 7 {
			kind = model.KindDesktop
		}
		bs = append(bs, denAt(fmt.Sprintf("b%d", i), kind, model.StateRunning, t0, at(i*10)))
	}
	bs = append(bs, denAt("stopped", model.KindDesktop, model.StateStopped, t0, at(500)))
	bs = append(bs, denAt("never-used", model.KindShell, model.StateCreating, t0.Add(time.Hour), nil))

	st := NotchList(bs, NotchConfig{Enabled: true, MaxItems: 5, Previews: true}, NotchJobs{Running: 2, Queued: 1})
	var names []string
	for _, it := range st.Items {
		names = append(names, it.Name)
	}
	if fmt.Sprint(names) != "[b7 b6 b5 b4 b3]" || st.More != 2 || st.Running != 7 || st.Jobs != (NotchJobs{Running: 2, Queued: 1}) {
		t.Fatalf("items %v more %d running %d jobs %+v", names, st.More, st.Running, st.Jobs)
	}
	previews := 0
	for _, it := range st.Items {
		if it.Preview != (it.Kind == "desktop") {
			t.Errorf("%s: preview %v for kind %s", it.Name, it.Preview, it.Kind)
		}
		if it.Preview {
			previews++
		}
	}
	if previews != 3 || st.Height != NotchContentHeight(st.Items, 2) {
		t.Errorf("previews %d, height %v", previews, st.Height)
	}

	// The cap comes from the settings; previews off means no preview rows.
	two := 2
	off := false
	cfg := NotchSettings(model.Settings{NotchMaxItems: &two, NotchPreviews: &off})
	st = NotchList(bs, cfg, NotchJobs{})
	if len(st.Items) != 2 || st.More != 5 {
		t.Fatalf("cap 2: %d items, more %d", len(st.Items), st.More)
	}
	for _, it := range st.Items {
		if it.Preview {
			t.Errorf("%s: preview with previews off", it.Name)
		}
	}

	// Without a last use the creation time counts: a new den comes first.
	fresh := denAt("fresh", model.KindShell, model.StateRunning, t0.Add(24*time.Hour), nil)
	if st = NotchList(append(bs, fresh), NotchConfig{MaxItems: 10}, NotchJobs{}); st.Items[0].Name != "fresh" || len(st.Items) != 8 || st.More != 0 {
		t.Errorf("first %s, %d items, more %d", st.Items[0].Name, len(st.Items), st.More)
	}
	if st = NotchList(nil, NotchConfig{MaxItems: 5}, NotchJobs{}); st.Items == nil || st.Height != NotchContentHeight(nil, 0) {
		t.Errorf("empty list: %+v", st)
	}
}

func TestNotchSettings(t *testing.T) {
	on := true
	zero, eleven := 0, 11
	if c := NotchSettings(model.Settings{}); c.Enabled || c.MaxItems != 5 || !c.Previews {
		t.Errorf("defaults %+v", c)
	}
	if c := NotchSettings(model.Settings{NotchView: &on, NotchMaxItems: &zero}); !c.Enabled || c.MaxItems != 1 {
		t.Errorf("0 items %+v", c)
	}
	if c := NotchSettings(model.Settings{NotchMaxItems: &eleven}); c.MaxItems != 10 {
		t.Errorf("11 items %+v", c)
	}
}

func TestRunningDens(t *testing.T) {
	nodes := []model.NodeSummary{
		{ID: "a", Dens: model.DenCounts{Running: 2, Total: 5}},
		{ID: "b", Dens: model.DenCounts{Running: 0, Total: 1}},
		{ID: "c", Dens: model.DenCounts{Running: 3, Total: 3}, Online: false},
	}
	if got := RunningDens(nodes); got != 5 {
		t.Errorf("RunningDens = %d, want 5", got)
	}
	if RunningDens(nil) != 0 {
		t.Error("no nodes should count 0")
	}
	// 8 Nov: 3 dens ran, the pill showed 4. This Mac counts once, with its
	// own (local) numbers, also when its relay view ("self") comes first.
	nodes = []model.NodeSummary{
		{ID: "mac", Via: "self", Dens: model.DenCounts{Running: 2}},
		{ID: "mac", Via: "local", Local: true, Dens: model.DenCounts{Running: 1}},
		{ID: "wsl", Via: "relay", Dens: model.DenCounts{Running: 2}},
		{ID: "wsl", Via: "relay", Dens: model.DenCounts{Running: 2}}, // a second profile
	}
	if got := RunningDens(nodes); got != 3 {
		t.Errorf("RunningDens of one node seen twice = %d, want 3", got)
	}
}

func TestHoverTiming(t *testing.T) {
	t0 := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	ms := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Millisecond) }
	h := NewHover()

	// A pass over the panel shorter than the enter delay does not expand it.
	h.Enter(ms(0))
	h.Leave(ms(50))
	if _, due := h.Due(); due || h.Tick(ms(100)) || h.Expanded() {
		t.Fatal("a short pass expanded the panel")
	}

	// Staying expands it once the enter delay passed, not before.
	h.Enter(ms(1000))
	if due, ok := h.Due(); !ok || !due.Equal(ms(1080)) {
		t.Fatalf("due %v %v, want 1080 ms", due, ok)
	}
	if h.Tick(ms(1079)) || h.Expanded() {
		t.Fatal("expanded before the enter delay")
	}
	if !h.Tick(ms(1080)) || !h.Expanded() {
		t.Fatal("not expanded after the enter delay")
	}

	// Leaving and coming back within the leave delay keeps it open.
	h.Leave(ms(2000))
	h.Enter(ms(2200))
	if h.Tick(ms(2400)) || !h.Expanded() {
		t.Fatal("collapsed although the pointer came back")
	}

	// Leaving collapses it after the leave delay.
	h.Leave(ms(3000))
	if h.Tick(ms(3299)) || !h.Expanded() {
		t.Fatal("collapsed before the leave delay")
	}
	if !h.Tick(ms(3300)) || h.Expanded() {
		t.Fatal("still expanded after the leave delay")
	}

	// A pinned panel (delete confirm open) waits the longer delay.
	h.Enter(ms(4000))
	h.Tick(ms(4080))
	h.Pin(true, ms(4100))
	h.Leave(ms(4200))
	if h.Tick(ms(4600)) || !h.Expanded() {
		t.Fatal("pinned panel collapsed after the normal leave delay")
	}
	if !h.Tick(ms(7200)) || h.Expanded() {
		t.Fatal("pinned panel did not collapse after the pinned delay")
	}

	// Unpinning while outside re-arms the normal delay.
	h.Enter(ms(8000))
	h.Tick(ms(8080))
	h.Pin(true, ms(8100))
	h.Leave(ms(8200))
	h.Pin(false, ms(8300))
	if !h.Tick(ms(8600)) || h.Expanded() {
		t.Fatal("unpinned panel did not collapse 300 ms after the unpin")
	}

	// Collapse closes at once and forgets the pointer.
	h.Enter(ms(9000))
	h.Tick(ms(9080))
	if !h.Collapse() || h.Expanded() || h.Tick(ms(9500)) {
		t.Fatal("Collapse did not close the panel")
	}
	if h.Collapse() {
		t.Fatal("Collapse of a closed panel reported a change")
	}
}
