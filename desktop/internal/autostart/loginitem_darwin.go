//go:build darwin && cgo

package autostart

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit -framework Foundation -framework ServiceManagement
#include <stdlib.h>
#include "loginitem_darwin.h"
*/
import "C"

import (
	"errors"
	"sync/atomic"
	"unsafe"
)

// macLoginItem is SMAppService.mainApp.
type macLoginItem struct{}

// newLoginItem is nil before macOS 13.
func newLoginItem() LoginItem {
	if C.knollLoginItemStatus() < 0 {
		return nil
	}
	return macLoginItem{}
}

func (macLoginItem) Status() (LoginItemStatus, error) {
	return LoginItemStatus(C.knollLoginItemStatus()), nil
}

func (macLoginItem) Register() error   { return cError(C.knollLoginItemRegister()) }
func (macLoginItem) Unregister() error { return cError(C.knollLoginItemUnregister()) }

func (macLoginItem) OpenSettings() error {
	C.knollLoginItemOpenSettings()
	return nil
}

func cError(msg *C.char) error {
	if msg == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(msg))
	return errors.New(C.GoString(msg))
}

var launched atomic.Pointer[func(bool)]

//export knollLaunchFinished
func knollLaunchFinished(loginItem C.bool) {
	if f := launched.Load(); f != nil {
		go (*f)(bool(loginItem))
	}
}

// WatchLaunch calls f, on a new goroutine, when the app finished launching,
// with whether macOS started it as a login item. Call it before the app runs.
func WatchLaunch(f func(loginItem bool)) bool {
	launched.Store(&f)
	C.knollWatchLaunch()
	return true
}
