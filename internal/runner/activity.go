package runner

import (
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strings"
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

// sessions are the open terminals and VNC connections of each den.
type sessions map[string]map[io.Closer]bool

// addSession keeps c until end runs.
func (r *Runner) addSession(id string, c io.Closer) (end func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions[id] == nil {
		r.sessions[id] = map[io.Closer]bool{}
	}
	r.sessions[id][c] = true
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if delete(r.sessions[id], c); len(r.sessions[id]) == 0 {
			delete(r.sessions, id)
		}
	}
}

// closeSessions closes the terminals, the VNC connections and the video streams of a den whose container stays.
func (r *Runner) closeSessions(id string) {
	r.mu.Lock()
	open := slices.Collect(maps.Keys(r.sessions[id]))
	r.mu.Unlock()
	for _, c := range open {
		_ = c.Close()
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
	p.end()
	return p.PTY.Close()
}

func (p activePTY) Write(b []byte) (int, error) {
	p.touch()
	return p.PTY.Write(b)
}
