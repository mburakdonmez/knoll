//go:build desktop && darwin

package main

import (
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/mburakdonmez/knoll/desktop/internal/launch"
	"github.com/mburakdonmez/knoll/desktop/internal/notchpanel"
)

// macSurface draws the notch view with AppKit, on the main thread.
type macSurface struct {
	hidden  bool
	noNotch bool // KNOLL_DESKTOP_TEST_NO_NOTCH=1 in a hidden run: lay out as on a display without a notch
}

func (s macSurface) Screen() (launch.Screen, bool) {
	var scr launch.Screen
	found := false
	application.InvokeSync(func() { scr, found = notchpanel.Screen() })
	if s.noNotch {
		scr.SafeTop, scr.LeftAux, scr.RightAux = 0, launch.Rect{}, launch.Rect{}
	}
	return scr, found
}

func (s macSurface) Create(pageURL string) {
	application.InvokeSync(func() { notchpanel.Create(pageURL, s.hidden) })
}

func (s macSurface) Apply(f launch.NotchFrame, dim, animate bool) {
	application.InvokeSync(func() { notchpanel.Apply(f, dim, animate) })
}

func (s macSurface) Hide() { application.InvokeSync(notchpanel.Hide) }

func (s macSurface) OnScreen() bool {
	var on bool
	application.InvokeSync(func() { on = notchpanel.OnScreen() })
	return on
}

func (s macSurface) Eval(js string) { application.InvokeAsync(func() { notchpanel.Eval(js) }) }

func (s macSurface) SetKey(on bool) {
	application.InvokeSync(func() { notchpanel.SetKey(on) })
}

// newNotchView starts the notch view of hub. It shows nothing until the settings turn it on.
func newNotchView(d *desktop, hub *launch.Hub) *launch.NotchController {
	surface := macSurface{hidden: d.hidden, noNotch: d.hidden && os.Getenv("KNOLL_DESKTOP_TEST_NO_NOTCH") == "1"}
	c := launch.NewNotchController(surface, hub.NotchData, d.openFromNotch,
		launch.NotchURL(hub.Base(), hub.Token()), slog.Default().With("component", "notch"))
	notchpanel.SetHandlers(notchpanel.Handlers{Mouse: c.Mouse, BandClicked: c.BandClicked, Message: c.Message})
	if d.hidden {
		testHover(c)
	}
	return c
}

// testHover plays KNOLL_DESKTOP_TEST_HOVER=<enter after>/<leave after> (for example 4s/14s) in a hidden test run.
func testHover(c *launch.NotchController) {
	v := os.Getenv("KNOLL_DESKTOP_TEST_HOVER")
	if v == "" {
		return
	}
	enter, leave, ok := strings.Cut(v, "/")
	in, err1 := time.ParseDuration(enter)
	out, err2 := time.ParseDuration(leave)
	if !ok || err1 != nil || err2 != nil || out <= in {
		slog.Warn("ignoring KNOLL_DESKTOP_TEST_HOVER", "value", v)
		return
	}
	time.AfterFunc(in, func() { slog.Info("test hover: pointer enters the notch view"); c.Mouse(true) })
	time.AfterFunc(out, func() { slog.Info("test hover: pointer leaves the notch view"); c.Mouse(false) })
}
