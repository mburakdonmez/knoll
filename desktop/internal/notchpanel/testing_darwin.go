//go:build darwin && cgo

package notchpanel

// Helpers for panel_test.go: a test file cannot use cgo.

/*
#include <stdlib.h>
#include "panel_darwin.h"
*/
import "C"

import (
	"runtime/cgo"
	"unsafe"
)

// Pointer event kinds of testPointer.
const (
	pointerMove = iota
	pointerDown
	pointerUp
)

func testHasSession() bool { return bool(C.knollNotchTestHasSession()) }

// testRunApp runs the AppKit event loop. It must run on the main thread and does not return.
func testRunApp() { C.knollNotchTestRunApp() }

//export knollNotchTestMain
func knollNotchTestMain(h C.uintptr_t) {
	handle := cgo.Handle(h)
	f := handle.Value().(func())
	handle.Delete()
	f()
}

// onMain runs f on the main thread and waits for it.
func onMain(f func()) {
	done := make(chan struct{})
	C.knollNotchTestOnMain(C.uintptr_t(cgo.NewHandle(func() { f(); close(done) })))
	<-done
}

// testPointer sends an AppKit mouse event to the hidden panel at page point (x, y).
func testPointer(kind int, x, y float64) {
	C.knollNotchTestPointer(C.int(kind), C.double(x), C.double(y))
}

// testEval runs js in the hidden panel and returns its result as text.
func testEval(js string) string {
	c := C.CString(js)
	defer C.free(unsafe.Pointer(c))
	out := C.knollNotchTestEval(c)
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out)
}

func testSnapshot(path string) bool {
	c := C.CString(path)
	defer C.free(unsafe.Pointer(c))
	return bool(C.knollNotchTestSnapshot(c))
}

func testHandCursor() bool  { return bool(C.knollNotchTestHandCursor()) }
func testKeyOrActive() bool { return bool(C.knollNotchTestKeyOrActive()) }
func testTracksMoves() bool { return bool(C.knollNotchTestTracksMoves()) }

// Appearances of testAppearance.
const (
	appearanceSystem = iota
	appearanceLight
	appearanceDark
)

func testAppearance(mode int) { C.knollNotchTestAppearance(C.int(mode)) }
