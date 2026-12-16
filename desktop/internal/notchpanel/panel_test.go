//go:build darwin && cgo

package notchpanel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
	"github.com/mburakdonmez/knoll/internal/model"
)

// AppKit runs on the main thread: TestMain keeps it for the event loop.
func init() { runtime.LockOSThread() }

var noSession bool

func TestMain(m *testing.M) {
	if !testHasSession() {
		noSession = true
		os.Exit(m.Run())
	}
	go func() { os.Exit(m.Run()) }()
	testRunApp()
}

// The page side of the contract, as ui/src/notch/pointer.ts has it (without ancestors).
const testPage = `<!doctype html>
<style>
  body { margin: 0; cursor: default }
  #btn { position: absolute; left: 10px; top: 10px; width: 100px; height: 40px; border: 0; background: rgb(0, 0, 0); cursor: pointer }
  #btn[data-hover] { background: rgb(255, 0, 0) }
  #btn:active { background: rgb(0, 0, 255) }
  #plain { position: absolute; left: 150px; top: 10px; width: 100px; height: 40px }
</style>
<button id="btn"></button><div id="plain"></div>
<script>
  let marked = null
  window.__notchPointer = (x, y) => {
    marked?.removeAttribute('data-hover')
    marked = x === null ? null : document.elementFromPoint(x, y)
    marked?.setAttribute('data-hover', '')
    return marked ? getComputedStyle(marked).cursor : ''
  }
</script>`

var panelOnce sync.Once

// hiddenPanel shows a hidden panel: 300 x 130 pt, the web view below a 30 pt band.
func hiddenPanel(t *testing.T) {
	t.Helper()
	if noSession {
		t.Skip("no window server session")
	}
	panelOnce.Do(func() {
		onMain(func() {
			Create("about:blank", true)
			Apply(launch.NotchFrame{
				Panel:     launch.Rect{X: 0, Y: 0, W: 300, H: 130},
				Web:       launch.Box{X: 0, Y: 30, W: 300, H: 100},
				Radius:    10,
				FontSize:  12,
				CountText: "1",
			}, false, false)
		})
	})
}

// load opens url in the panel and waits until the page is complete.
func load(t *testing.T, url string) {
	t.Helper()
	onMain(func() { Eval(fmt.Sprintf("location.replace(%q)", url)) })
	waitEval(t, "location.href === "+fmt.Sprintf("%q", url)+" && document.readyState", "complete")
}

func eval(js string) string {
	var out string
	onMain(func() { out = testEval(js) })
	return out
}

// waitEval waits until js gives want.
func waitEval(t *testing.T, js, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = eval(js); got == want {
			return
		}
	}
	t.Fatalf("%s = %q, want %q", js, got, want)
}

func pointer(kind int, x, y float64) { onMain(func() { testPointer(kind, x, y) }) }

func handCursor() bool {
	var on bool
	onMain(func() { on = testHandCursor() })
	return on
}

// waitHand waits until the panel shows the pointing hand (or the arrow).
func waitHand(t *testing.T, want bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if handCursor() == want {
			return
		}
	}
	t.Fatalf("pointing hand = %v, want %v", !want, want)
}

// The panel never becomes key, so WebKit drops the mouse moves; the pointer
// must still mark the element under it and choose the cursor.
func TestPointerHoverWhileNotKey(t *testing.T) {
	hiddenPanel(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, testPage)
	}))
	defer srv.Close()
	load(t, srv.URL+"/")

	var tracks bool
	onMain(func() { tracks = testTracksMoves() })
	if !tracks {
		t.Error("no mouse-moved tracking area that is active while the panel is not key")
	}

	const bg = "getComputedStyle(document.getElementById('btn')).backgroundColor"
	pointer(pointerMove, 60, 30)
	waitEval(t, bg, "rgb(255, 0, 0)")
	waitEval(t, "document.getElementById('btn').hasAttribute('data-hover')", "1")
	waitHand(t, true)

	pointer(pointerMove, 200, 30)
	waitEval(t, bg, "rgb(0, 0, 0)")
	waitHand(t, false)

	pointer(pointerMove, 60, 30)
	waitHand(t, true)
	pointer(pointerDown, 60, 30)
	waitEval(t, bg, "rgb(0, 0, 255)")
	pointer(pointerUp, 60, 30)
	waitEval(t, bg, "rgb(255, 0, 0)")

	// Into the band above the list.
	pointer(pointerMove, 60, -10)
	waitEval(t, bg, "rgb(0, 0, 0)")
	waitEval(t, "document.querySelectorAll('[data-hover]').length", "0")
	waitHand(t, false)

	var keyOrActive bool
	onMain(func() { keyOrActive = testKeyOrActive() })
	if keyOrActive {
		t.Error("the panel became key or the app became active")
	}
}

// realPage loads the real notch page (internal/web/dist, from `make ui`) with
// two rows, laid out as the app does: 6 + 2 x 64 + 40 pt below a 30 pt band.
// Every den screenshot is screenPNG.
func realPage(t *testing.T) {
	t.Helper()
	dist, err := filepath.Abs("../../../internal/web/dist")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dist, "notch.html")); err != nil {
		t.Skip("no UI build: run make ui")
	}
	hiddenPanel(t)
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir(dist)))
	mux.HandleFunc("GET /api/v1/nodes/{ref}/api/v1/dens/{id}/screenshot", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(screenPNG())
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	load(t, srv.URL+"/notch.html")

	state := `{"expanded":true,"running":2,"more":0,"previews":false,"width":400,"height":174,
		"jobs":{"running":1,"queued":0},
		"items":[{"id":"b1","name":"web-dev","node_ref":"local","node_name":"This Mac","kind":"shell","state":"running","preview":false},
		         {"id":"b2","name":"design","node_ref":"local","node_name":"This Mac","kind":"desktop","state":"running","preview":false}]}`
	onMain(func() {
		Apply(launch.NotchFrame{
			Panel:  launch.Rect{X: 0, Y: 0, W: launch.NotchWidth, H: 30 + 174},
			Web:    launch.Box{X: 0, Y: 30, W: launch.NotchWidth, H: 174},
			Radius: 14, FontSize: 12, CountText: "2",
		}, false, false)
		// A hidden page runs no CSS transitions: show their end state.
		Eval("document.head.insertAdjacentHTML('beforeend', '<style>* { transition: none !important }</style>')")
		Eval("window.knollNotch.set(" + state + ")")
	})
	waitEval(t, "document.querySelectorAll('.notch-row').length", "2")
}

// center gives the page point at the middle of the element that selector finds.
func center(t *testing.T, selector string) (x, y float64) {
	t.Helper()
	js := fmt.Sprintf("(r => r.x + r.width / 2 + ' ' + (r.y + r.height / 2))(document.querySelector(%q).getBoundingClientRect())", selector)
	if _, err := fmt.Sscan(eval(js), &x, &y); err != nil {
		t.Fatal(err)
	}
	return x, y
}

// shot writes a PNG of the web view to $KNOLL_NOTCH_SHOTS/name, when the variable is set.
func shot(t *testing.T, name string) {
	t.Helper()
	dir := os.Getenv("KNOLL_NOTCH_SHOTS")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	var ok bool
	onMain(func() { ok = testSnapshot(path) })
	if !ok {
		t.Fatalf("no snapshot at %s", path)
	}
	t.Logf("wrote %s", path)
}

// A real pointer over the real page: Delete turns red, a footer button gets its background.
func TestRealPageHover(t *testing.T) {
	realPage(t)
	for _, c := range []struct{ target, check, want, file string }{
		{".notch-row .notch-icon.danger", "color", "rgb(255, 69, 58)", "notch-hover-delete.png"},
		{".notch-link[aria-label=Settings]", "backgroundColor", "rgba(255, 255, 255, 0.14)", "notch-hover-footer.png"},
	} {
		x, y := center(t, c.target)
		pointer(pointerMove, x, y)
		waitHand(t, true)
		waitEval(t, fmt.Sprintf("getComputedStyle(document.querySelector(%q)).%s", c.target, c.check), c.want)
		shot(t, c.file)
	}
}

const shownTip = "(t => t && t.hasAttribute('data-show') ? t.textContent : '')(document.querySelector('.notch-tip'))"

// The tooltip shows after the pointer rests 500 ms, inside the page, and a click or a move away hides it.
func TestTooltipWhileResting(t *testing.T) {
	realPage(t)
	for _, c := range []struct{ target, want, file string }{
		{".notch-row .notch-icon.danger", "Delete", "notch-tip-delete.png"},
		{".notch-jobs", "Jobs: 1 running · 0 queued", "notch-tip-jobs.png"},
	} {
		x, y := center(t, c.target)
		start := time.Now()
		pointer(pointerMove, x, y)
		if got := eval(shownTip); got != "" {
			t.Fatalf("tooltip %q at once, want it after the rest", got)
		}
		waitEval(t, shownTip, c.want)
		if rested := time.Since(start); rested < 450*time.Millisecond {
			t.Errorf("tooltip after %v, want 500 ms", rested)
		}
		inside := "(r => r.left >= 4 && r.top >= 4 && r.right <= innerWidth - 4 && r.bottom <= innerHeight - 4)(document.querySelector('.notch-tip').getBoundingClientRect())"
		if got := eval(inside); got != "1" {
			t.Errorf("tooltip of %s leaves the page: %s", c.target, eval("JSON.stringify(document.querySelector('.notch-tip').getBoundingClientRect())"))
		}
		shot(t, c.file)
	}

	// The Jobs button: a click hides the tooltip (its message goes nowhere in a test).
	x, y := center(t, ".notch-jobs")
	pointer(pointerDown, x, y)
	waitEval(t, shownTip, "")
	pointer(pointerUp, x, y)
	pointer(pointerMove, x+1, y)
	time.Sleep(700 * time.Millisecond)
	if got := eval(shownTip); got != "" {
		t.Errorf("tooltip %q again after the click", got)
	}

	// Off every label (the top padding of the list): hidden at once.
	x, y = center(t, ".notch-link[aria-label=Settings]")
	pointer(pointerMove, x, y)
	waitEval(t, shownTip, "Settings")
	pointer(pointerMove, 2, 2)
	if got := eval(shownTip); got != "" {
		t.Errorf("tooltip %q after the pointer left the button", got)
	}

	var keyOrActive bool
	onMain(func() { keyOrActive = testKeyOrActive() })
	if keyOrActive {
		t.Error("the panel became key or the app became active")
	}
}

// screenPNG is a den desktop of 320 x 180: a window on a blue background, a dark dock.
var screenPNG = sync.OnceValue(func() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := range 180 {
		for x := range 320 {
			c := color.RGBA{R: uint8(40 + x/8), G: uint8(90 + y/4), B: 200, A: 255}
			switch {
			case y >= 160:
				c = color.RGBA{R: 30, G: 30, B: 34, A: 255}
			case x >= 30 && x < 170 && y >= 30 && y < 120:
				c = color.RGBA{R: 236, G: 236, B: 240, A: 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
})

// notchScreen is the display of a 14-inch MacBook Pro: a 32 pt notch from x 656 to 856.
var notchScreen = launch.Screen{
	Frame: launch.Rect{W: 1512, H: 982}, VisibleTop: 950, SafeTop: 32,
	LeftAux: launch.Rect{Y: 950, W: 656, H: 32}, RightAux: launch.Rect{X: 856, Y: 950, W: 656, H: 32},
}

// show puts st on the page as NotchController does: the expanded frame of LayoutNotch for st.Height, then the state.
func show(t *testing.T, st launch.NotchState) {
	t.Helper()
	st.Expanded = true
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	f := launch.LayoutNotch(notchScreen, st.Running, st.Height).Expanded
	onMain(func() {
		Apply(f, false, false)
		Eval("window.knollNotch.set(" + string(b) + ")")
	})
}

// fits waits until the page shows the rows of st in exactly st.Height: the
// last row ends where the footer starts, and the footer ends at the bottom.
func fits(t *testing.T, label string, st launch.NotchState) {
	t.Helper()
	const measure = `(() => {
		const parts = document.querySelectorAll('.notch-row, .notch-more, .notch-empty')
		const last = parts[parts.length - 1].getBoundingClientRect()
		const foot = document.querySelector('.notch-footer').getBoundingClientRect()
		return [innerHeight, document.querySelectorAll('.notch-row').length, last.bottom, foot.top, foot.bottom].join(' ')
	})()`
	h, footTop := st.Height, st.Height-launch.FooterHeight
	want := fmt.Sprintf("%g %d %g %g %g", h, len(st.Items), footTop, footTop, h)
	var got string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = eval(measure); got == want {
			return
		}
	}
	t.Fatalf("%s: [view height, rows, last row bottom, footer top, footer bottom] = %s, want %s", label, got, want)
}

// running gives n running dens, newest first: desktops and shells, one
// with a recording and a name too long for its row.
func running(n int) []launch.NodeDen {
	t0 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	var bs []launch.NodeDen
	for i := range n {
		at := t0.Add(-time.Duration(i) * time.Minute)
		b := model.Den{ID: fmt.Sprintf("b%02d", i), Name: fmt.Sprintf("den-%d", i+1), Kind: model.KindShell, State: model.StateRunning, LastActiveAt: &at}
		if i%2 == 0 {
			b.Kind = model.KindDesktop
		}
		if i == 1 {
			b.Name, b.Recording = "a-den-name-that-is-far-too-long-for-one-row-of-the-notch-view", true
		}
		bs = append(bs, launch.NodeDen{Den: b, NodeRef: "local", NodeName: "This Mac"})
	}
	return bs
}

func click(t *testing.T, selector string) {
	t.Helper()
	x, y := center(t, selector)
	pointer(pointerMove, x, y)
	pointer(pointerDown, x, y)
	pointer(pointerUp, x, y)
}

// The page fills exactly the height that Go gives it: 0 to 10 rows, with and
// without the "+N more" row and previews, a delete confirm and an error in a row.
// In a view that is too short, the rows scroll and the footer stays.
func TestRealPageHeight(t *testing.T) {
	realPage(t)
	for _, previews := range []bool{false, true} {
		for n := 0; n <= model.NotchMaxItemsMax; n++ {
			for _, more := range []int{0, 3} {
				if n == 0 && more > 0 {
					continue // more dens than rows: at least one row
				}
				st := launch.NotchList(running(n+more), launch.NotchConfig{MaxItems: max(n, 1), Previews: previews}, launch.NotchJobs{})
				show(t, st)
				fits(t, fmt.Sprintf("%d rows, %d more, previews %v", n, more, previews), st)
			}
		}
	}

	st := launch.NotchList(running(4), launch.NotchConfig{MaxItems: 5, Previews: true}, launch.NotchJobs{})
	show(t, st)
	fits(t, "4 rows", st)
	click(t, ".notch-row:nth-child(2) .notch-icon[aria-label=Delete]")
	waitEval(t, "document.querySelectorAll('.notch-row.confirm').length", "1")
	fits(t, "4 rows, one asks to delete", st)
	click(t, ".notch-row.confirm .notch-btn:not(.danger)")
	waitEval(t, "document.querySelectorAll('.notch-row.confirm').length", "0")
	// The test server has no stop: the row shows the error.
	click(t, ".notch-row:nth-child(3) .notch-icon[aria-label=Stop]")
	waitEval(t, "document.querySelectorAll('.notch-error').length", "1")
	fits(t, "4 rows, one with an error", st)

	short := st
	short.Height -= launch.RowHeight
	show(t, short)
	waitEval(t, `(l => [innerHeight, document.querySelector('.notch-footer').getBoundingClientRect().bottom, l.scrollHeight - l.clientHeight].join(' '))(document.querySelector('.notch-list'))`,
		fmt.Sprintf("%g %g %d", short.Height, short.Height, launch.RowHeight))
}

// 8 Nov: ui-check came twice (this Mac and its relay view), then went away.
// The page kept a row for it: 4 rows in the height of 3, the footer cut off.
func TestRealPageDropsAStaleRow(t *testing.T) {
	realPage(t)
	t0 := time.Date(2026, 11, 8, 20, 0, 0, 0, time.UTC)
	den := func(id, name, ref, node string, kind model.DenKind, minute int) launch.NodeDen {
		at := t0.Add(-time.Duration(minute) * time.Minute)
		return launch.NodeDen{Den: model.Den{ID: id, Name: name, Kind: kind, State: model.StateRunning, LastActiveAt: &at}, NodeRef: ref, NodeName: node}
	}
	e6 := den("9227d048ad83", "ui-check", "local", "studio", model.KindDesktop, 0)
	e6self := e6
	e6self.NodeRef = "p:t1:local"
	vpn := den("5d1c0e2a9b7f", "vpn", "p:t1:wsl", "linux-box", model.KindShell, 1)
	acct := den("0b6f3c8e2d41", "accounting", "p:t1:wsl", "linux-box", model.KindShell, 2)
	dev := den("7e2a91c4f0d3", "dev-box", "p:t1:wsl", "linux-box", model.KindDesktop, 3)
	cfg := launch.NotchConfig{MaxItems: 5, Previews: true}
	for _, c := range []struct {
		label string
		bs    []launch.NodeDen
	}{
		{"one den twice", []launch.NodeDen{vpn, e6, e6self, dev}},
		{"after its delete", []launch.NodeDen{vpn, dev}},
		{"a new den", []launch.NodeDen{vpn, acct, dev}},
	} {
		st := launch.NotchList(c.bs, cfg, launch.NotchJobs{})
		show(t, st)
		fits(t, c.label, st)
	}
	if got := eval("document.body.textContent.includes('ui-check')"); got != "0" {
		t.Fatalf("the page still shows ui-check")
	}

	// 4 rows and the footer, in a dark and a light system appearance: the panel stays dark.
	st := launch.NotchList([]launch.NodeDen{e6, vpn, acct, dev}, cfg, launch.NotchJobs{Running: 1})
	show(t, st)
	fits(t, "4 rows", st)
	waitEval(t, "(imgs => imgs.length + ' ' + imgs.every(i => i.complete && i.naturalWidth > 0))([...document.querySelectorAll('.notch-thumb img')])", "2 true")
	t.Cleanup(func() { onMain(func() { testAppearance(appearanceSystem) }) })
	for _, a := range []struct {
		mode       int
		dark, file string
	}{{appearanceDark, "1", "notch-4-rows-dark.png"}, {appearanceLight, "0", "notch-4-rows-light.png"}} {
		onMain(func() { testAppearance(a.mode) })
		waitEval(t, "matchMedia('(prefers-color-scheme: dark)').matches", a.dark)
		if got := eval("getComputedStyle(document.querySelector('.notch')).backgroundColor"); got != "rgb(0, 0, 0)" {
			t.Errorf("%s: background %s", a.file, got)
		}
		fits(t, a.file, st)
		shot(t, a.file)
	}
}
