//go:build desktop

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
)

// screenRequest is POST /api/v1/desktop/screen-window: open (or focus) a
// window with the screen of one den.
type screenRequest struct {
	Path   string `json:"path"`
	Title  string `json:"title"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

func screenWindowName(path string) string { return "screen:" + path }

// screenWindowHandler opens a native window on the screen route: the webview ignores window.open.
func (d *desktop) screenWindowHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req screenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || !launch.ScreenPath(req.Path) {
			http.Error(w, "bad request: path must be /dens/<node>/<id>/screen", http.StatusBadRequest)
			return
		}
		hub := d.hub.Load()
		if hub == nil {
			http.Error(w, "Knoll is still starting", http.StatusServiceUnavailable)
			return
		}
		name := screenWindowName(req.Path)
		if win, ok := d.app.Window.GetByName(name); ok {
			win.Show()
			win.Focus()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		banner := ""
		if d.label != "" {
			banner = launch.BannerJS(d.label)
		}
		width, height := launch.WindowSize(req.Width, 1280), launch.WindowSize(req.Height, 800)
		win := d.app.Window.NewWithOptions(application.WebviewWindowOptions{
			Name:             name,
			Title:            req.Title,
			Width:            width,
			Height:           height,
			MinWidth:         320,
			MinHeight:        200,
			URL:              launch.WindowURL(hub.Base(), hub.Token(), runtime.GOOS, req.Path),
			JS:               banner,
			BackgroundColour: application.NewRGB(0x0b, 0x09, 0x07),
			Permissions:      windowPermissions(),
		})
		watchMicrophone(win)
		win.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) { launch.TellClosed(win) })
		win.Show()
		w.WriteHeader(http.StatusNoContent)
	})
}

// closeScreenWindowHandler closes the screen window of a path: POST /api/v1/desktop/screen-window/close.
func (d *desktop) closeScreenWindowHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req screenRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || !launch.ScreenPath(req.Path) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if win, ok := d.app.Window.GetByName(screenWindowName(req.Path)); ok {
			win.Close()
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// clipboardHandler is GET and PUT /api/v1/desktop/clipboard: the native
// clipboard as text, for webviews that block navigator.clipboard.
func (d *desktop) clipboardHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			text, _ := d.app.Clipboard.Text()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(map[string]string{"text": text})
		case http.MethodPut:
			var req struct {
				Text string `json:"text"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			if !d.app.Clipboard.SetText(req.Text) {
				http.Error(w, "cannot write the clipboard", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Allow", "GET, PUT")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}
