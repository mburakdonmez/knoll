package runner

import (
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/store"
)

// activityEvery is the resolution of Den.LastActiveAt: a den in
// use writes its last use at most this often.
const activityEvery = 10 * time.Second

// touch records a use of den id (display input, VNC, terminal, exec,
// files, create, start). The first use after activityEvery writes the
// store; the others in between only cost a map lookup.
func (r *Runner) touch(id string) {
	now := r.now()
	r.mu.Lock()
	if last, ok := r.touched[id]; ok && now.Sub(last) < activityEvery {
		r.mu.Unlock()
		return
	}
	r.touched[id] = now
	r.mu.Unlock()
	if err := r.store.Touch(r.ctx, id, now); err != nil && !errors.Is(err, store.ErrNotFound) {
		r.log.Warn("cannot record den activity", "den", id, "err", err)
	}
}

// forget drops the activity state of a deleted den.
func (r *Runner) forget(id string) {
	r.mu.Lock()
	delete(r.touched, id)
	r.mu.Unlock()
}

// Sessions are the open terminals and VNC connections of each den. The zero value is ready.
type Sessions struct {
	mu     sync.Mutex
	open   map[string]map[io.Closer]bool
	closed bool
}

// Add keeps c until end runs. It returns false after Close: the caller closes c.
func (s *Sessions) Add(id string, c io.Closer) (end func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return func() {}, false
	}
	if s.open == nil {
		s.open = map[string]map[io.Closer]bool{}
	}
	if s.open[id] == nil {
		s.open[id] = map[io.Closer]bool{}
	}
	s.open[id][c] = true
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if delete(s.open[id], c); len(s.open[id]) == 0 {
			delete(s.open, id)
		}
	}, true
}

// Close closes all sessions and waits: a terminal closes when its shell ended, see backend.PTY.
func (s *Sessions) Close() {
	s.mu.Lock()
	s.closed = true
	var open []io.Closer
	for _, den := range s.open {
		open = slices.AppendSeq(open, maps.Keys(den))
	}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range open {
		wg.Go(func() { _ = c.Close() })
	}
	wg.Wait()
}

// closeSessions closes the terminals, the VNC connections and the video streams of a den whose container stays. It does
// not wait.
func (r *Runner) closeSessions(id string) {
	r.sessions.mu.Lock()
	open := slices.Collect(maps.Keys(r.sessions.open[id]))
	r.sessions.mu.Unlock()
	for _, c := range open {
		go func() { _ = c.Close() }()
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	for key, stop := range r.streams {
		if strings.HasPrefix(key, id+"/") {
			delete(r.streams, key)
			close(stop)
		}
	}
}

// activeConn records a use on each write from the client (VNC input and
// update requests: someone uses or watches the display).
type activeConn struct {
	net.Conn
	touch func()
}

func (c activeConn) Write(p []byte) (int, error) {
	c.touch()
	return c.Conn.Write(p)
}

// activePTY records a use on each keystroke written to a terminal.
type activePTY struct {
	backend.PTY
	touch, end func()
}

func (p activePTY) Close() error {
	defer p.end() // last: Sessions.Close waits for the hangup of the shell
	return p.PTY.Close()
}

func (p activePTY) Write(b []byte) (int, error) {
	p.touch()
	return p.PTY.Write(b)
}
