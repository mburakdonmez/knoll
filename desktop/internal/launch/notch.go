package launch

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Rect is a rectangle in AppKit coordinates: origin at the bottom left, y grows upward.
type Rect struct{ X, Y, W, H float64 }

// Screen describes the display the notch view goes on, in global AppKit coordinates.
type Screen struct {
	Frame      Rect    // whole screen
	VisibleTop float64 // top of the area below the menu bar (NSScreen.visibleFrame max y)
	SafeTop    float64 // safeAreaInsets.top; > 0 on a display with a camera notch
	LeftAux    Rect    // auxiliaryTopLeftArea: the menu bar part left of the notch
	RightAux   Rect    // auxiliaryTopRightArea: the menu bar part right of the notch
}

// Box is a rectangle inside the panel, from its top left corner (y grows
// downward), as a flipped AppKit view places its subviews.
type Box struct{ X, Y, W, H float64 }

// NotchFrame is one state of the notch view panel: its frame on the screen
// and where its parts go inside it.
type NotchFrame struct {
	Panel     Rect
	Count     Box // the running count, right of the glyph
	Glyph     Box // the den glyph; zero when there is no room
	Web       Box // the list (a web view of NotchWidth x content height); clipped while collapsed
	Radius    float64
	RoundTop  bool // without a notch the pill has four round corners
	FontSize  float64
	CountText string
}

// NotchLayout is the collapsed and the expanded state of the notch view.
type NotchLayout struct {
	HasNotch  bool
	Band      float64 // height of the collapsed pill: the notch, or the menu bar without a notch
	Collapsed NotchFrame
	Expanded  NotchFrame
}

// Geometry of the notch view, in points.
const (
	NotchWidth       = 400 // width of the expanded panel and of its list
	pillPad          = 10  // space before the glyph and after the count
	glyphGap         = 4   // between glyph and count
	maxPillExtension = 64  // the glyph shows only when the pill stays this narrow
	notchRadius      = 9   // bottom corners next to the hardware notch
	expandedRadius   = 16
	minBand          = 22
	maxBand          = 40
	digitEm          = 0.62 // advance of a monospaced bold digit, in em
)

// Heights of the list rows in the expanded panel, in points. The notch page (ui/src/notch/notch.css)
// uses the same values: TestRealPageHeight in internal/notchpanel measures the real page.
const (
	ListPadTop     = 6
	RowHeight      = 64 // every row has a thumbnail slot: a preview or a placeholder
	MoreRowHeight  = 28
	EmptyRowHeight = 40
	FooterHeight   = 40
)

// CountText is the collapsed label: the count, or "99+".
func CountText(n int) string {
	if n > 99 {
		return "99+"
	}
	return strconv.Itoa(max(n, 0))
}

// LayoutNotch places the panel: collapsed, notch high and extended right just enough for the count;
// expanded, NotchWidth wide and contentHeight deeper. Without a notch: a menu bar high pill, top-center.
func LayoutNotch(s Screen, count int, contentHeight float64) NotchLayout {
	hasNotch := s.SafeTop > 0 && s.LeftAux.W > 0 && s.RightAux.W > 0
	var band, top, notchMin, notchMax float64
	if hasNotch {
		band, top = s.SafeTop, s.Frame.Y+s.Frame.H
		notchMin, notchMax = s.LeftAux.X+s.LeftAux.W, s.RightAux.X
	} else {
		band = min(max(s.Frame.Y+s.Frame.H-s.VisibleTop, minBand), maxBand)
		top = s.VisibleTop
		notchMin = s.Frame.X + s.Frame.W/2
		notchMax = notchMin
	}
	text := CountText(count)
	font := math.Round(band * 0.47)
	textW := math.Ceil(float64(len(text)) * font * digitEm)
	glyphW := math.Round(band * 0.44)
	ext := pillPad + glyphW + glyphGap + textW + pillPad
	if ext > maxPillExtension {
		glyphW, ext = 0, pillPad+textW+pillPad
	}

	// Pill parts in screen x, so they stay put while the panel grows.
	var pillX, pillW float64
	if hasNotch {
		pillX, pillW = notchMin, notchMax-notchMin+ext
	} else {
		pillX, pillW = notchMin-ext/2, ext
	}
	pillEnd := pillX + pillW
	countX := pillEnd - pillPad - textW
	glyphX := countX - glyphGap - glyphW

	l := NotchLayout{HasNotch: hasNotch, Band: band}
	collapsed := Rect{X: pillX, Y: top - band, W: pillW, H: band}

	center := (notchMin + notchMax) / 2
	w := max(NotchWidth, pillW)
	x := max(min(center-w/2, s.Frame.X+s.Frame.W-w), s.Frame.X)
	h := band + max(contentHeight, 0)
	expanded := Rect{X: x, Y: top - h, W: w, H: h}

	glyphH := glyphW
	frame := func(p Rect, radius float64) NotchFrame {
		f := NotchFrame{
			Panel:     p,
			Count:     Box{X: countX - p.X, Y: 0, W: textW, H: band},
			Web:       Box{X: expanded.X + (w-NotchWidth)/2 - p.X, Y: band, W: NotchWidth, H: max(contentHeight, 0)},
			Radius:    radius,
			RoundTop:  !hasNotch,
			FontSize:  font,
			CountText: text,
		}
		if glyphW > 0 {
			f.Glyph = Box{X: glyphX - p.X, Y: (band - glyphH) / 2, W: glyphW, H: glyphH}
		}
		return f
	}
	if hasNotch {
		l.Collapsed = frame(collapsed, notchRadius)
	} else {
		l.Collapsed = frame(collapsed, band/2)
	}
	l.Expanded = frame(expanded, expandedRadius)
	return l
}

// NotchItem is one row of the expanded notch view. The notch page renders it.
type NotchItem struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	NodeRef      string     `json:"node_ref"`
	NodeName     string     `json:"node_name"`
	Kind         string     `json:"kind"`
	State        string     `json:"state"`
	LastActiveAt *time.Time `json:"last_active_at,omitempty"`
	Preview      bool       `json:"preview"`             // a desktop den and previews are on
	Recording    bool       `json:"recording,omitempty"` // a node recording runs
	// DeleteOnStop: a stop deletes the den; the page asks first and restarts with one call.
	DeleteOnStop bool `json:"delete_on_stop,omitempty"`
}

// NotchState is what the notch page shows (window.knollNotch.set).
// NotchJobs counts the active jobs on all nodes.
type NotchJobs struct {
	Running int `json:"running"`
	Queued  int `json:"queued"`
}

type NotchState struct {
	Expanded bool        `json:"expanded"`
	Running  int         `json:"running"`
	Items    []NotchItem `json:"items"`
	More     int         `json:"more"` // running dens not in Items
	Jobs     NotchJobs   `json:"jobs"`
	Previews bool        `json:"previews"`
	Width    float64     `json:"width"`
	Height   float64     `json:"height"` // of the list area, see NotchContentHeight
}

// NodeDen is a den and the node it runs on.
type NodeDen struct {
	model.Den
	NodeRef  string
	NodeName string
}

// NotchConfig is the part of the settings the notch view uses.
type NotchConfig struct {
	Enabled  bool
	MaxItems int
	Previews bool
}

// NotchSettings reads notch_view (default off), notch_max_items (default 5,
// kept in 1..10) and notch_previews (default on).
func NotchSettings(s model.Settings) NotchConfig {
	c := NotchConfig{Enabled: s.NotchView != nil && *s.NotchView, MaxItems: model.NotchMaxItemsDefault, Previews: true}
	if s.NotchMaxItems != nil {
		c.MaxItems = min(max(*s.NotchMaxItems, model.NotchMaxItemsMin), model.NotchMaxItemsMax)
	}
	if s.NotchPreviews != nil {
		c.Previews = *s.NotchPreviews
	}
	return c
}

// lastUse orders dens: the last use, else the creation time.
func lastUse(b model.Den) time.Time {
	if b.LastActiveAt != nil {
		return *b.LastActiveAt
	}
	return b.CreatedAt
}

// NotchList is the state of the expanded view: the running dens, last
// used first, at most cfg.MaxItems of them, and how many more run.
func NotchList(dens []NodeDen, cfg NotchConfig, jobs NotchJobs) NotchState {
	var running []NodeDen
	for _, b := range dens {
		if b.State == model.StateRunning {
			running = append(running, b)
		}
	}
	slices.SortStableFunc(running, func(a, b NodeDen) int {
		if c := lastUse(b.Den).Compare(lastUse(a.Den)); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	shown := running[:min(len(running), max(cfg.MaxItems, 1))]
	st := NotchState{Running: len(running), More: len(running) - len(shown), Jobs: jobs, Previews: cfg.Previews, Width: NotchWidth, Items: []NotchItem{}}
	for _, b := range shown {
		st.Items = append(st.Items, NotchItem{
			ID: b.ID, Name: b.Name, NodeRef: b.NodeRef, NodeName: b.NodeName, Kind: string(b.Kind), State: string(b.State),
			LastActiveAt: b.LastActiveAt, Preview: cfg.Previews && b.Kind == model.KindDesktop, Recording: b.Recording,
			DeleteOnStop: b.DeleteOnStop,
		})
	}
	st.Height = NotchContentHeight(st.Items, st.More)
	return st
}

// NotchContentHeight is the height of the list area: the rows, a "+N" row
// when more dens run, and the footer.
func NotchContentHeight(items []NotchItem, more int) float64 {
	h := float64(ListPadTop + FooterHeight)
	if len(items) == 0 {
		h += EmptyRowHeight
	}
	h += float64(len(items) * RowHeight)
	if more > 0 {
		h += MoreRowHeight
	}
	return h
}

// RunningDens is the collapsed count: running dens over all listed nodes.
// A node listed twice ("local" and "self", two profiles) counts once, with its local numbers.
func RunningDens(nodes []model.NodeSummary) int {
	n := 0
	seen := map[string]bool{}
	for _, node := range localFirst(nodes) {
		if !seen[node.ID] {
			seen[node.ID] = true
			n += node.Dens.Running
		}
	}
	return n
}

// localFirst is a copy of nodes with the local node first, the others in their order.
func localFirst(nodes []model.NodeSummary) []model.NodeSummary {
	out := make([]model.NodeSummary, 0, len(nodes))
	for _, n := range nodes {
		if n.Via == "local" {
			out = append(out, n)
		}
	}
	for _, n := range nodes {
		if n.Via != "local" {
			out = append(out, n)
		}
	}
	return out
}

// Hover is the expand/collapse state machine: enter and leave take effect after a delay; call Tick at Due.
type Hover struct {
	EnterDelay, LeaveDelay, PinnedLeaveDelay time.Duration

	inside, expanded, pinned bool
	due                      time.Time // zero: nothing pending
}

// NewHover returns the delays the notch view uses.
func NewHover() *Hover {
	return &Hover{EnterDelay: 80 * time.Millisecond, LeaveDelay: 300 * time.Millisecond, PinnedLeaveDelay: 3 * time.Second}
}

// Expanded reports the current state.
func (h *Hover) Expanded() bool { return h.expanded }

// Due is the time of the next pending change.
func (h *Hover) Due() (time.Time, bool) { return h.due, !h.due.IsZero() }

// Enter is the pointer entering the panel.
func (h *Hover) Enter(now time.Time) {
	h.inside = true
	h.due = time.Time{}
	if !h.expanded {
		h.due = now.Add(h.EnterDelay)
	}
}

// Leave is the pointer leaving the panel.
func (h *Hover) Leave(now time.Time) {
	h.inside = false
	h.due = time.Time{}
	if h.expanded {
		h.due = now.Add(h.leaveDelay())
	}
}

// Pin keeps the panel open longer after a leave (a delete confirm is open).
func (h *Hover) Pin(on bool, now time.Time) {
	h.pinned = on
	if h.expanded && !h.inside {
		h.due = now.Add(h.leaveDelay())
	}
}

// Collapse closes the panel at once (after an action that opens the app window).
func (h *Hover) Collapse() bool {
	changed := h.expanded
	h.inside, h.expanded, h.pinned, h.due = false, false, false, time.Time{}
	return changed
}

// Tick applies a pending change that is due. It reports whether the panel
// expanded or collapsed.
func (h *Hover) Tick(now time.Time) bool {
	if h.due.IsZero() || now.Before(h.due) {
		return false
	}
	h.due = time.Time{}
	switch {
	case h.inside && !h.expanded:
		h.expanded = true
		return true
	case !h.inside && h.expanded:
		h.expanded, h.pinned = false, false
		return true
	}
	return false
}

func (h *Hover) leaveDelay() time.Duration {
	if h.pinned {
		return h.PinnedLeaveDelay
	}
	return h.LeaveDelay
}
