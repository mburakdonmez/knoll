//go:build darwin && cgo

// Package notchpanel draws the macOS notch view: a non-activating AppKit
// panel with a web view for the expanded list. Call every function on the
// main thread.
package notchpanel

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework QuartzCore -framework WebKit
#include <stdlib.h>
#include "panel_darwin.h"
*/
import "C"

import (
	"sync/atomic"
	"unsafe"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
)

// Handlers receive the AppKit events of the panel. Each call runs on a new
// goroutine, so a handler can call back into the main thread.
type Handlers struct {
	Mouse       func(inside bool) // the pointer entered or left the panel
	BandClicked func()            // a click on the panel outside the list
	Message     func(json []byte) // the page posted a message
}

var handlers atomic.Pointer[Handlers]

// SetHandlers sets the receivers of the panel events.
func SetHandlers(h Handlers) { handlers.Store(&h) }

//export knollNotchMouse
func knollNotchMouse(inside C.bool) {
	if h := handlers.Load(); h != nil && h.Mouse != nil {
		go h.Mouse(bool(inside))
	}
}

//export knollNotchBandClicked
func knollNotchBandClicked() {
	if h := handlers.Load(); h != nil && h.BandClicked != nil {
		go h.BandClicked()
	}
}

//export knollNotchMessage
func knollNotchMessage(msg *C.char) {
	b := []byte(C.GoString(msg))
	if h := handlers.Load(); h != nil && h.Message != nil {
		go h.Message(b)
	}
}

// Screen describes the built-in display (it has the notch), else the display with the menu bar.
func Screen() (launch.Screen, bool) {
	r := C.knollNotchScreen()
	if !r.found {
		return launch.Screen{}, false
	}
	return launch.Screen{
		Frame:      launch.Rect{X: float64(r.fx), Y: float64(r.fy), W: float64(r.fw), H: float64(r.fh)},
		VisibleTop: float64(r.visibleTop),
		SafeTop:    float64(r.safeTop),
		LeftAux:    launch.Rect{X: float64(r.lx), Y: float64(r.ly), W: float64(r.lw), H: float64(r.lh)},
		RightAux:   launch.Rect{X: float64(r.rx), Y: float64(r.ry), W: float64(r.rw), H: float64(r.rh)},
	}, true
}

// Create makes the panel and loads pageURL in its web view. A hidden panel
// is transparent and far off the screen (for test runs).
func Create(pageURL string, hidden bool) {
	u := C.CString(pageURL)
	defer C.free(unsafe.Pointer(u))
	C.knollNotchCreate(u, C.bool(hidden))
}

func box(b launch.Box) C.KnollBox {
	return C.KnollBox{x: C.double(b.X), y: C.double(b.Y), w: C.double(b.W), h: C.double(b.H)}
}

// Apply shows the panel in state f.
func Apply(f launch.NotchFrame, dim, animate bool) {
	cf := C.KnollNotchFrame{
		panel:    C.KnollBox{x: C.double(f.Panel.X), y: C.double(f.Panel.Y), w: C.double(f.Panel.W), h: C.double(f.Panel.H)},
		count:    box(f.Count),
		glyph:    box(f.Glyph),
		web:      box(f.Web),
		radius:   C.double(f.Radius),
		fontSize: C.double(f.FontSize),
		roundTop: C.bool(f.RoundTop),
	}
	text := C.CString(f.CountText)
	defer C.free(unsafe.Pointer(text))
	C.knollNotchApply(cf, text, C.bool(dim), C.bool(animate))
}

// Hide orders the panel out.
func Hide() { C.knollNotchHide() }

// OnScreen tells what the window server shows: the panel is ordered in (on
// the screen, or off it when hidden).
func OnScreen() bool { return bool(C.knollNotchOnScreen()) }

// Eval runs js in the web view.
func Eval(js string) {
	c := C.CString(js)
	defer C.free(unsafe.Pointer(c))
	C.knollNotchEval(c)
}

// SetKey lets the panel take the keyboard (without activating the app), or
// gives the keyboard back to the app that had it.
func SetKey(on bool) { C.knollNotchSetKey(C.bool(on)) }
