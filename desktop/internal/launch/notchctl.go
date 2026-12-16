package launch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NotchSurface draws the notch view. The macOS implementation runs each
// call on the main thread.
type NotchSurface interface {
	Screen() (Screen, bool)
	Create(pageURL string)
	Apply(f NotchFrame, dim, animate bool)
	Hide()
	OnScreen() bool
	Eval(js string)
	SetKey(on bool)
}

// NotchFetch reads the dens of every node and the number of active jobs.
type NotchFetch func(ctx context.Context) ([]NodeDen, NotchJobs, error)

// NotchRefresh is how often the expanded list reloads.
const NotchRefresh = 3 * time.Second

// NotchController runs the notch view: settings, hover, the expanded list
// and the messages of the notch page.
type NotchController struct {
	surface NotchSurface
	fetch   NotchFetch
	open    func(path string) // "" shows the app window as it is
	pageURL string
	log     *slog.Logger

	mu       sync.Mutex
	cfg      NotchConfig
	running  int
	list     NotchState
	dens     []NodeDen
	jobs     NotchJobs
	hover    *Hover
	timer    *time.Timer
	created  bool
	shown    bool
	focus    bool
	stopList context.CancelFunc // the list refresh while expanded
	lastLog  string
}

// NotchURL is the notch page with the local token in the fragment.
func NotchURL(base, token string) string {
	return strings.TrimRight(base, "/") + "/notch.html#token=" + url.QueryEscape(token)
}

// NewNotchController returns a controller that shows nothing until Update enables it.
func NewNotchController(s NotchSurface, fetch NotchFetch, open func(path string), pageURL string, log *slog.Logger) *NotchController {
	c := &NotchController{surface: s, fetch: fetch, open: open, pageURL: pageURL, log: log, hover: NewHover()}
	c.list = NotchList(nil, NotchConfig{MaxItems: 1}, NotchJobs{})
	return c
}

// Update applies the settings and the running count at once: the panel shows
// or hides in this call, without waiting for a pointer event.
func (c *NotchController) Update(cfg NotchConfig, running int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	listChanged := cfg.MaxItems != c.cfg.MaxItems || cfg.Previews != c.cfg.Previews
	c.cfg = cfg
	if !c.hover.Expanded() {
		c.running = running
	}
	if !cfg.Enabled {
		if c.shown {
			c.hover.Collapse()
			c.collapsedLocked()
			c.surface.Hide()
			c.shown = false
			c.log.Info("notch view off", "onscreen", c.surface.OnScreen())
		}
		return
	}
	if !c.created {
		c.surface.Create(c.pageURL)
		c.created = true
	}
	if listChanged {
		c.relistLocked()
	}
	wasShown := c.shown
	c.applyLocked(wasShown)
	if !wasShown {
		c.log.Info("notch view on", "onscreen", c.surface.OnScreen())
	}
}

// Mouse is the pointer entering or leaving the panel.
func (c *NotchController) Mouse(inside bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.shown {
		return
	}
	now := time.Now()
	if inside {
		if !c.hover.Expanded() {
			go c.reload(context.Background()) // the list is ready when the enter delay ends
		}
		c.hover.Enter(now)
	} else {
		c.hover.Leave(now)
	}
	c.scheduleLocked()
}

// BandClicked is a click on the collapsed pill: show the app window.
func (c *NotchController) BandClicked() { c.open("") }

// notchMessage is a message of the notch page.
type notchMessage struct {
	Type string `json:"type"` // ready, open, focus, refresh
	Path string `json:"path"`
	On   bool   `json:"on"`
}

// Message handles a message of the notch page.
func (c *NotchController) Message(raw []byte) {
	var m notchMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		c.log.Warn("notch page: bad message", "err", err)
		return
	}
	switch m.Type {
	case "ready":
		c.mu.Lock()
		c.pushLocked()
		c.mu.Unlock()
	case "open":
		if !strings.HasPrefix(m.Path, "/") {
			c.log.Warn("notch page: open needs an app path", "path", m.Path)
			return
		}
		c.log.Info("notch open", "path", m.Path)
		c.mu.Lock()
		if c.hover.Collapse() {
			c.collapsedLocked()
			c.applyLocked(true)
		}
		c.mu.Unlock()
		c.open(m.Path)
	case "focus":
		c.mu.Lock()
		c.focus = m.On
		c.hover.Pin(m.On, time.Now())
		c.surface.SetKey(m.On)
		c.scheduleLocked()
		c.mu.Unlock()
	case "refresh":
		c.mu.Lock()
		expanded := c.hover.Expanded()
		c.mu.Unlock()
		if expanded {
			go c.reload(context.Background())
		}
	}
}

// scheduleLocked arms the timer for the next hover change.
func (c *NotchController) scheduleLocked() {
	due, ok := c.hover.Due()
	if c.timer != nil {
		c.timer.Stop()
	}
	if !ok {
		return
	}
	c.timer = time.AfterFunc(time.Until(due), c.tick)
}

func (c *NotchController) tick() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hover.Tick(time.Now()) {
		c.scheduleLocked()
		return
	}
	if c.hover.Expanded() {
		ctx, cancel := context.WithCancel(context.Background())
		c.stopList = cancel
		go c.refreshLoop(ctx)
	} else {
		c.collapsedLocked()
	}
	c.applyLocked(true)
}

// collapsedLocked stops the list refresh and gives the keyboard back.
func (c *NotchController) collapsedLocked() {
	if c.stopList != nil {
		c.stopList()
		c.stopList = nil
	}
	if c.focus {
		c.focus = false
		c.surface.SetKey(false)
	}
}

// refreshLoop reloads the list now and every NotchRefresh while expanded.
func (c *NotchController) refreshLoop(ctx context.Context) {
	t := time.NewTicker(NotchRefresh)
	defer t.Stop()
	for {
		c.reload(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (c *NotchController) reload(ctx context.Context) {
	fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	dens, jobs, err := c.fetch(fctx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			c.log.Warn("notch view: cannot read dens", "err", err)
		}
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || !c.shown {
		return
	}
	c.dens, c.jobs = dens, jobs
	c.relistLocked()
	c.applyLocked(true)
}

// relistLocked rebuilds the list from the last read and the settings.
func (c *NotchController) relistLocked() {
	c.list = NotchList(c.dens, c.cfg, c.jobs)
	if c.dens != nil {
		c.running = c.list.Running
	}
}

// applyLocked places the panel for the current state and sends the state to the page.
func (c *NotchController) applyLocked(animate bool) {
	s, ok := c.surface.Screen()
	if !ok {
		c.log.Warn("notch view: no display")
		return
	}
	l := LayoutNotch(s, c.running, c.list.Height)
	f, state := l.Collapsed, "collapsed"
	if c.hover.Expanded() {
		f, state = l.Expanded, "expanded"
	}
	c.surface.Apply(f, c.running == 0, animate && c.shown)
	c.shown = true
	c.pushLocked()
	names := make([]string, 0, len(c.list.Items))
	for _, it := range c.list.Items {
		names = append(names, it.Name)
	}
	key := fmt.Sprint(state, f.CountText, names, c.list.More, f.Panel)
	if key == c.lastLog {
		return
	}
	c.lastLog = key
	c.log.Info("notch view frame", "state", state, "frame", f.Panel, "notch", l.HasNotch, "band", l.Band,
		"count", f.CountText, "glyph", f.Glyph.W > 0, "items", names, "more", c.list.More, "jobs", c.list.Jobs)
}

// pushLocked sends the list and the expanded state to the notch page.
func (c *NotchController) pushLocked() {
	st := c.list
	st.Expanded = c.hover.Expanded()
	st.Running = c.running
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	c.surface.Eval("window.knollNotch&&window.knollNotch.set(" + string(b) + ")")
}
