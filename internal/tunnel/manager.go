package tunnel

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Link is one tunnel a Manager keeps up: this node in one team of one relay.
type Link struct {
	ID        string
	RelayURL  string
	NodeToken string
	Insecure  bool
}

// ManagerConfig is shared by every tunnel of a Manager.
type ManagerConfig struct {
	Handler http.Handler // the local Node API, rooted at "/"
	// Scope returns the request context for a request through link linkID.
	Scope  func(ctx context.Context, linkID string) context.Context
	Logger *slog.Logger
	// OnChange is called after every connect and disconnect of a link.
	OnChange               func(linkID string, st Status)
	MinBackoff, MaxBackoff time.Duration
}

// Manager runs one reconnecting tunnel client per link.
type Manager struct {
	cfg    ManagerConfig
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	runs   map[string]*linkRun
	closed bool
}

type linkRun struct {
	link   Link
	client *Client
	err    error // config error: the client never started
	cancel context.CancelFunc
	done   chan struct{}
}

// NewManager returns a Manager without links.
func NewManager(cfg ManagerConfig) *Manager {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{cfg: cfg, ctx: ctx, cancel: cancel, runs: map[string]*linkRun{}}
}

// Set makes links the running set: new or changed links (re)connect,
// missing ones disconnect. Unchanged links keep their connection.
func (m *Manager) Set(links []Link) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	want := map[string]Link{}
	for _, l := range links {
		want[l.ID] = l
	}
	var stop []*linkRun
	for id, r := range m.runs {
		if l, ok := want[id]; !ok || l != r.link {
			stop = append(stop, r)
			delete(m.runs, id)
		}
	}
	for _, l := range links {
		if _, ok := m.runs[l.ID]; !ok {
			m.runs[l.ID] = m.start(l)
		}
	}
	m.mu.Unlock()
	for _, r := range stop {
		r.stop()
	}
}

func (m *Manager) start(l Link) *linkRun {
	r := &linkRun{link: l, done: make(chan struct{})}
	id := l.ID
	cfg := Config{
		RelayURL: l.RelayURL, Insecure: l.Insecure, NodeToken: l.NodeToken,
		Handler: m.cfg.Handler, Logger: m.cfg.Logger.With("link", id),
		MinBackoff: m.cfg.MinBackoff, MaxBackoff: m.cfg.MaxBackoff,
	}
	if m.cfg.Scope != nil {
		cfg.Scope = func(ctx context.Context) context.Context { return m.cfg.Scope(ctx, id) }
	}
	if m.cfg.OnChange != nil {
		cfg.OnChange = func(st Status) { m.cfg.OnChange(id, st) }
	}
	c, err := New(cfg)
	if err != nil {
		r.err = err
		close(r.done)
		m.cfg.Logger.Error("tunnel config", "link", id, "err", err)
		return r
	}
	r.client = c
	ctx, cancel := context.WithCancel(m.ctx)
	r.cancel = cancel
	go func() {
		defer close(r.done)
		_ = c.Run(ctx)
	}()
	return r
}

func (r *linkRun) stop() {
	if r.cancel != nil {
		r.cancel()
	}
	<-r.done
}

// Status of one link; ok is false when the Manager does not run it.
func (m *Manager) Status(linkID string) (st Status, ok bool) {
	m.mu.Lock()
	r := m.runs[linkID]
	m.mu.Unlock()
	if r == nil {
		return Status{}, false
	}
	if r.err != nil {
		return Status{LastError: r.err.Error()}, true
	}
	return r.client.Status(), true
}

// Close disconnects every link and waits for them.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	runs := m.runs
	m.runs = map[string]*linkRun{}
	m.mu.Unlock()
	m.cancel()
	for _, r := range runs {
		r.stop()
	}
}
