//go:build desktop

package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/mburakdonmez/knoll/desktop/internal/autostart"
)

// launchFinished runs once macOS finished launching the app. A login item
// keeps its window hidden, like a start with autostart.BackgroundFlag.
func (d *desktop) launchFinished(loginItem bool) {
	if loginItem {
		slog.Info("started at login: the window stays hidden until you open it")
		return
	}
	// Show creates a missing window hidden, so wait until the toolkit made it.
	for range 250 {
		if application.InvokeSyncWithResult(func() bool { return d.window.NativeWindow() != nil }) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	d.showWindow()
}

// setupLogin prepares Settings.start_at_login. A hidden test run leaves the
// login items of the user who runs it alone, unless the test asks for it.
func (d *desktop) setupLogin() {
	if d.hidden && os.Getenv("KNOLL_DESKTOP_TEST_LOGIN") != "1" {
		slog.Info("test mode: start at login is not managed (set KNOLL_DESKTOP_TEST_LOGIN=1)")
		return
	}
	o, err := autostart.DetectOptions()
	if err != nil {
		slog.Warn("start at login: cannot find this app", "err", err)
		return
	}
	slog.Info("start at login", "exe", o.Exe, "login_items", o.LoginItem != nil)
	d.login.Store(autostart.NewManager(o))
}

// syncLogin applies Settings.start_at_login and logs every change of the result.
func (d *desktop) syncLogin(v *bool) autostart.Status {
	return d.applyLogin(v, (*autostart.Manager).Sync)
}

func (d *desktop) applyLogin(v *bool, apply func(*autostart.Manager, bool) autostart.Status) autostart.Status {
	m := d.login.Load()
	if m == nil {
		return autostart.Status{Enabled: autostart.Enabled(v), State: autostart.StatePending, Message: "Knoll is still starting."}
	}
	before := m.Status()
	st := apply(m, autostart.Enabled(v))
	if st != before {
		slog.Info("start at login", "enabled", st.Enabled, "state", st.State, "entry", st.Entry, "command", st.Command, "message", st.Message)
	}
	return st
}

// loginHandler serves GET /api/v1/desktop/start-at-login on the local
// listener. It applies start_at_login first, so the answer is current.
func (d *desktop) loginHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := autostart.Status{State: autostart.StatePending, Message: "Knoll is still starting."}
		if hub := d.hub.Load(); hub != nil {
			s, err := hub.Settings(r.Context())
			if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			st = d.applyLogin(s.StartAtLogin, (*autostart.Manager).Refresh)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(st)
	})
}

// openLoginItemsHandler serves POST /api/v1/desktop/start-at-login/open-settings:
// it opens System Settings → General → Login Items (macOS 13 and later).
func (d *desktop) openLoginItemsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		m := d.login.Load()
		if m == nil {
			http.Error(w, "Knoll is still starting", http.StatusServiceUnavailable)
			return
		}
		var err error
		application.InvokeSync(func() { err = m.OpenSettings() })
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// relaunchArgs are the arguments of the version an update starts: without
// autostart.BackgroundFlag, so that version shows its window.
func relaunchArgs() []string {
	_, args := autostart.TakeBackgroundFlag(os.Args[1:])
	return args
}
