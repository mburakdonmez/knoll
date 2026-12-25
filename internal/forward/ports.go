package forward

import (
	"context"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The rule for den ports: a port belongs to the user, unless a forward of this
// hub added it. The hub removes only a port that a forward added, that no user
// changed since, and that no entrance of any kind uses.

const (
	// defaultPortRetry is how often the hub looks again at a port that it could not remove.
	defaultPortRetry = 45 * time.Second
	// defaultPortWait is how long a port waits for a command that makes its forward again. It is
	// longer than `knoll den forward` tries: 2 minutes, after calls of at most 75 seconds.
	defaultPortWait = 4 * time.Minute
	// endLimit is how long the call that ends a forward waits for the removal of its port. The CLI
	// waits 5 s for all its forwards.
	endLimit = time.Second
	// releaseTime is how long the poll loop looks at each poll after the end of an entrance: its
	// node can still list it, or close its connections.
	releaseTime = 15 * time.Second
	// removeLimit bounds the removal of one port: a create on it waits.
	removeLimit = 5 * time.Second
)

// DenPort is a port of a den on a node ref.
type DenPort struct {
	Node, Den string
	Port      int
	Protocol  string
}

// portKey is a den port without its node: one den can have two node refs (this
// machine directly, and through a relay).
type portKey struct {
	den      string
	port     int
	protocol string
}

func (f *fwd) key() portKey { return portKey{f.Den, f.RemotePort, f.Protocol} }

// addedPort is a den port that a forward of this hub added to its node, as
// forwards.json keeps it. The fields change under Manager.mu.
type addedPort struct {
	Node     string `json:"node"`
	Den      string `json:"den"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	// CreatedAt is the created_at of the port on the node: another value is another port.
	// Zero is not known (a file of 0.3.2).
	CreatedAt time.Time `json:"created_at,omitzero"`
	// PIDs are the commands that can make a forward or an entrance of the port again after a
	// restart or a cut: 0 is a command that did not tell its id. The file also has the owners
	// of the forwards that run.
	PIDs []int `json:"pids,omitempty"`

	held    map[string]int // the den entrances of PIDs by their listen address
	until   time.Time      // end of the wait for PIDs; zero: not started
	next    time.Time      // the next look of the poll loop
	soon    time.Time      // until then, the poll loop looks at each poll
	looking bool           // a look runs: the poll loop starts no other one
	failed  bool           // a removal failed, and the log has it
	uses    int            // creates that ended: a list from before one can miss its entrance
}

func (a *addedPort) key() portKey { return portKey{a.Den, a.Port, a.Protocol} }

// portGate orders the creates on one den port and its removal.
type portGate struct {
	users    int           // creates and user changes that run
	taken    bool          // a user changed the port meanwhile
	removing chan struct{} // closes at the end of the removal; nil: no removal
}

// UsePort keeps the hub from the removal of a den port until done: a create
// that finds the port enabled can then use it. It waits for a removal that runs.
func (m *Manager) UsePort(ctx context.Context, den string, port int, protocol string) (done func(), err error) {
	return m.enter(ctx, portKey{den, port, protocol}, false)
}

// TakePort gives a den port to the user, who changes it until done: the hub
// does not remove it any more.
func (m *Manager) TakePort(ctx context.Context, den string, port int, protocol string) (done func(), err error) {
	return m.enter(ctx, portKey{den, port, protocol}, true)
}

func (m *Manager) enter(ctx context.Context, k portKey, take bool) (done func(), err error) {
	m.mu.Lock()
	for m.gates[k] != nil && m.gates[k].removing != nil {
		end := m.gates[k].removing
		m.mu.Unlock()
		select {
		case <-end:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		m.mu.Lock()
	}
	defer m.mu.Unlock()
	g := m.gates[k]
	if g == nil {
		g = &portGate{}
		m.gates[k] = g
	}
	g.users++
	if take {
		g.taken = true
		m.forgetLocked(func(a *addedPort) bool { return a.key() == k })
	}
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if g.users--; g.users == 0 {
			delete(m.gates, k)
		}
		for a := range m.addedLocked(k) {
			a.uses++
		}
	}, nil
}

// HoldPort tells that the command pid (0: not known) holds the den entrance that listens on addr
// and uses a den port, and makes it again after a cut.
func (m *Manager) HoldPort(den string, port int, protocol, addr string, pid int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.addedLocked(portKey{den, port, protocol}) {
		a.PIDs = slices.DeleteFunc(a.PIDs, func(p int) bool { return p == pid || !m.canReturn(p) })
		a.PIDs, a.until = append(a.PIDs, pid), time.Time{}
		if a.held == nil {
			a.held = map[string]int{}
		}
		a.held[addr] = pid
		m.save()
	}
}

// UnholdPort tells that a user removed the den entrance that listens on addr: its command does not
// make it again, so the port does not wait for the command, unless it holds another entrance.
func (m *Manager) UnholdPort(den string, port int, protocol, addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.addedLocked(portKey{den, port, protocol}) {
		pid, ok := a.held[addr]
		delete(a.held, addr)
		if ok && !slices.Contains(slices.Collect(maps.Values(a.held)), pid) {
			a.PIDs = slices.DeleteFunc(a.PIDs, func(p int) bool { return p == pid })
			m.save()
		}
	}
}

// PortReleased tells that an entrance of some den port ended: the poll loop looks at the added
// ports at once.
func (m *Manager) PortReleased() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.added {
		a.next, a.soon = time.Time{}, time.Now().Add(releaseTime)
	}
}

func (m *Manager) canReturn(pid int) bool { return pid <= 0 || m.alive(pid) }

// addedLocked yields the records of a den port: one for each node ref that added it.
func (m *Manager) addedLocked(k portKey) iter.Seq[*addedPort] {
	return func(yield func(*addedPort) bool) {
		for _, a := range m.added {
			if a.key() == k && !yield(a) {
				return
			}
		}
	}
}

// forgetLocked drops the records that match, and saves the rest.
func (m *Manager) forgetLocked(match func(*addedPort) bool) {
	n := len(m.added)
	if m.added = slices.DeleteFunc(m.added, match); len(m.added) != n {
		m.save()
	}
}

// recordLocked keeps that f added its port to the node, unless a user changed the port meanwhile.
func (m *Manager) recordLocked(f *fwd, createdAt time.Time) {
	k := f.key()
	if g := m.gates[k]; g != nil && g.taken {
		return
	}
	// A time that JSON cannot hold would stop each save of the file. Without it, the hub cannot tell
	// this port from a later one of the user. So the port counts as not added, and it stays.
	createdAt = createdAt.UTC()
	if _, err := createdAt.MarshalJSON(); err != nil {
		m.log.Warn("the node gave a port a time that cannot be saved: the port stays", "node", f.Node, "den", f.Den, "port", f.RemotePort)
		return
	}
	m.added = slices.DeleteFunc(m.added, func(a *addedPort) bool { return a.Node == f.Node && a.key() == k })
	m.added = append(m.added, &addedPort{Node: f.Node, Den: f.Den, Port: f.RemotePort, Protocol: f.Protocol, CreatedAt: createdAt})
}

// savedPortsLocked is the ports of forwards.json.
func (m *Manager) savedPortsLocked() []*addedPort {
	out := make([]*addedPort, 0, len(m.added))
	for _, a := range m.added {
		c := *a
		c.PIDs = slices.Clone(a.PIDs)
		for _, f := range m.list {
			if f.OwnerPID > 0 && f.key() == a.key() && !slices.Contains(c.PIDs, f.OwnerPID) {
				c.PIDs = append(c.PIDs, f.OwnerPID)
			}
		}
		out = append(out, &c)
	}
	return out
}

// idleLocked reports whether no forward of this hub uses the port of a, and it
// does not wait for a command that runs.
func (m *Manager) idleLocked(a *addedPort, now time.Time) bool {
	k := a.key()
	return !slices.ContainsFunc(m.list, func(f *fwd) bool { return f.key() == k }) &&
		!(now.Before(a.until) && slices.ContainsFunc(a.PIDs, m.canReturn))
}

// sweepPort removes the port of a forward that ended, when nothing else uses it. The removal
// goes on after endLimit, and after the end of ctx.
func (m *Manager) sweepPort(ctx context.Context, f *fwd) {
	k := f.key()
	m.mu.Lock()
	done := m.sweepLocked(ctx, func(a *addedPort) bool { return a.key() == k }, false)
	m.mu.Unlock()
	select {
	case <-done:
	case <-time.After(endLimit):
	case <-ctx.Done():
	}
}

// look is one look at an added port, with its uses from before the look.
type look struct {
	*addedPort
	uses int
}

// sweepLocked starts the removal of the added ports that match and that nothing uses. A port that
// is in use, or whose users are not known, stays for the poll loop. late keeps a port with open
// connections: at the end of a forward they can be its own. The removal ends with the manager.
func (m *Manager) sweepLocked(ctx context.Context, match func(*addedPort) bool, late bool) (done <-chan struct{}) {
	end := make(chan struct{})
	var looks []look
	var ports []DenPort
	now := time.Now()
	for _, a := range m.added {
		if m.closed || !match(a) || !m.idleLocked(a, now) {
			continue
		}
		a.looking, a.next = true, now.Add(m.portRetry)
		if now.Before(a.soon) {
			a.next = time.Time{}
		}
		looks = append(looks, look{a, a.uses})
		ports = append(ports, DenPort{Node: a.Node, Den: a.Den, Port: a.Port, Protocol: a.Protocol})
	}
	if len(looks) == 0 {
		close(end)
		return end
	}
	m.wg.Go(func() {
		defer close(end)
		ctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) // it keeps the client for the activity log
		defer cancel()
		defer context.AfterFunc(m.ctx, cancel)()
		m.node.Unused(ctx, ports, func(i int, unused bool) {
			l := looks[i]
			if m.startRemoval(ctx, l, unused) {
				gone, err := m.removePort(ctx, ports[i], l.CreatedAt, late)
				m.endRemoval(l.addedPort, gone, err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			l.looking = false
		})
	})
	return end
}

// startRemoval reports whether the port of l can go now, and then stops the
// creates on it until endRemoval.
func (m *Manager) startRemoval(ctx context.Context, l look, unused bool) bool {
	a, k := l.addedPort, l.key()
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.gates[k] != nil && m.gates[k].removing != nil {
		end := m.gates[k].removing
		m.mu.Unlock()
		select {
		case <-end:
		case <-ctx.Done():
		}
		m.mu.Lock()
		if ctx.Err() != nil {
			return false
		}
	}
	now := time.Now()
	switch {
	case !unused:
		a.until = time.Time{}
		return false
	case m.gates[k] != nil || a.uses != l.uses || !slices.Contains(m.added, a) || !m.idleLocked(a, now):
		return false
	case a.until.IsZero() && slices.ContainsFunc(a.PIDs, m.canReturn):
		a.until, a.next = now.Add(m.portWait), time.Time{} // look at once when the wait ends
		return false
	}
	m.gates[k] = &portGate{removing: make(chan struct{})}
	return true
}

// endRemoval forgets a when its port is gone, or belongs to a user. The log gets the first error of a.
func (m *Manager) endRemoval(a *addedPort, gone bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case gone:
		m.forgetLocked(func(o *addedPort) bool { return o == a })
	case err != nil && !m.closed:
		level := slog.LevelWarn
		if a.failed {
			level = slog.LevelDebug
		}
		a.failed = true
		m.log.Log(m.ctx, level, "cannot remove the port of a forward now", "node", a.Node, "den", a.Den, "port", a.Port, "err", Short(err))
	}
	close(m.gates[a.key()].removing)
	delete(m.gates, a.key())
}

// removePort deletes p from its den when it is still the port that a forward added. gone is false
// after an error, and for a late removal of a port with open connections.
func (m *Manager) removePort(ctx context.Context, p DenPort, createdAt time.Time, late bool) (gone bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, removeLimit)
	defer cancel()
	ports, err := m.node.Ports(ctx, p.Node, p.Den)
	if statusOf(err) == http.StatusNotFound {
		return true, nil // the den is gone
	}
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(ports, func(o model.Port) bool { return isPort(o, p.Port, p.Protocol) })
	switch {
	case i < 0 || !createdAt.IsZero() && !createdAt.Equal(ports[i].CreatedAt) || ports[i].Name != "" || ports[i].HTTP:
		return true, nil // it is gone, or it belongs to a user now
	case late && ports[i].Connections > 0:
		return false, nil // for example of a forward on another machine
	}
	err = m.node.DeletePort(ctx, p.Node, p.Den, p.Port, p.Protocol)
	if statusOf(err) == http.StatusNotFound {
		err = nil
	}
	return err == nil, err
}

// Short is the text of err for the log. A node chooses the text, so it has at most 300 bytes.
func Short(err error) string {
	s := err.Error()
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "..."
	}
	return s
}

// isPort reports whether p is port with protocol. A node before UDP ports sends no protocol.
func isPort(p model.Port, port int, protocol string) bool {
	return p.Port == port && (p.Protocol == protocol || p.Protocol == "" && protocol == model.PortProtocolTCP)
}
