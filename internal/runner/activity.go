package runner

import (
	"errors"
	"net"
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
	touch func()
}

func (p activePTY) Write(b []byte) (int, error) {
	p.touch()
	return p.PTY.Write(b)
}
