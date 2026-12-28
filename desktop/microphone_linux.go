//go:build desktop && linux && cgo && gtk3

package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/mburakdonmez/knoll/desktop/internal/hubmic"
)

func allowMicrophone(hub string) bool { return hubmic.Allow(hub) }

func watchMicrophone(w *application.WebviewWindow) {
	w.OnWindowEvent(events.Linux.WindowLoadFinished, func(*application.WindowEvent) {
		application.InvokeSync(func() { hubmic.Attach(w.NativeWindow()) })
	})
}
