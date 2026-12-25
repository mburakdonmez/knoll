package forward

import (
	"context"
	"iter"
	"net/http"
	"slices"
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
	// endLimit bounds the removal of a port in the call that ends its forward. The CLI waits 5 s.
	endLimit = 3 * time.Second
	// sweepLimit bounds one later pass over the ports.
	sweepLimit = 30 * time.Second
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

	until time.Time // end of the wait for PIDs; zero: not started
	next  time.Time // the next look of the poll loop
	uses  int       // creates that ended: a list from before one can miss its entrance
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

// HoldPort tells that the command pid (0: not known) holds a den entrance on a
// den port, and makes it again after a cut.
func (m *Manager) HoldPort(den string, port int, protocol string, pid int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.addedLocked(portKey{den, port, protocol}) {
		a.PIDs = slices.DeleteFunc(a.PIDs, func(p int) bool { return p == pid || !m.canReturn(p) })
		a.PIDs, a.until = append(a.PIDs, pid), time.Time{}
		m.save()
	}
}

// ReleasePort tells that a user ended an entrance of a den port: the poll loop
// looks at once if the port is still in use.
func (m *Manager) ReleasePort(den string, port int, protocol string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for a := range m.addedLocked(portKey{den, port, protocol}) {
		a.next = time.Time{}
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

// dueLocked reports whether the poll loop must look at the ports now.
func (m *Manager) dueLocked(now time.Time) bool {
	return slices.ContainsFunc(m.added, func(a *addedPort) bool { return !now.Before(a.next) && m.idleLocked(a, now) })
}

// sweepPort removes the port of a forward that ended, when nothing else uses it.
func (m *Manager) sweepPort(ctx context.Context, f *fwd) {
	ctx, cancel := context.WithTimeout(ctx, endLimit)
	defer cancel()
	k := f.key()
	m.sweep(ctx, func(a *addedPort) bool { return a.key() == k })
}

// sweep removes the added ports that match and that nothing uses. A port that
// is in use, or whose users are not known, stays for the poll loop.
func (m *Manager) sweep(ctx context.Context, match func(*addedPort) bool) {
	var idle []*addedPort
	var ports []DenPort
	var uses []int
	m.mu.Lock()
	now := time.Now()
	for _, a := range m.added {
		if match(a) && m.idleLocked(a, now) {
			a.next = now.Add(m.portRetry)
			idle, uses = append(idle, a), append(uses, a.uses)
			ports = append(ports, DenPort{Node: a.Node, Den: a.Den, Port: a.Port, Protocol: a.Protocol})
		}
	}
	m.mu.Unlock()
	if len(idle) == 0 {
		return
	}
	for i, unused := range m.node.Unused(ctx, ports) {
		if a := idle[i]; m.startRemoval(ctx, a, unused, uses[i]) {
			m.endRemoval(a, m.removePort(ctx, ports[i], a.CreatedAt))
		}
	}
}

// startRemoval reports whether the port of a can go now, and then stops the
// creates on it until endRemoval. unused and uses are from the same moment.
func (m *Manager) startRemoval(ctx context.Context, a *addedPort, unused bool, uses int) bool {
	k := a.key()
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
	case m.gates[k] != nil || a.uses != uses || !slices.Contains(m.added, a) || !m.idleLocked(a, now):
		return false
	case a.until.IsZero() && slices.ContainsFunc(a.PIDs, m.canReturn):
		a.until, a.next = now.Add(m.portWait), time.Time{} // look at once when the wait ends
		return false
	}
	m.gates[k] = &portGate{removing: make(chan struct{})}
	return true
}

func (m *Manager) endRemoval(a *addedPort, done bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if done {
		m.forgetLocked(func(o *addedPort) bool { return o == a })
	}
	close(m.gates[a.key()].removing)
	delete(m.gates, a.key())
}

// removePort deletes p from its den when it is still the port that a forward
// added. done is false when the node did not answer.
func (m *Manager) removePort(ctx context.Context, p DenPort, createdAt time.Time) (done bool) {
	ctx, cancel := context.WithTimeout(ctx, removeLimit)
	defer cancel()
	ports, err := m.node.Ports(ctx, p.Node, p.Den)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return true // the den is gone
		}
		m.log.Debug("read the ports of a den", "node", p.Node, "den", p.Den, "err", err)
		return false
	}
	i := slices.IndexFunc(ports, func(o model.Port) bool { return isPort(o, p.Port, p.Protocol) })
	if i < 0 || !createdAt.IsZero() && !createdAt.Equal(ports[i].CreatedAt) || ports[i].Name != "" || ports[i].HTTP {
		return true // it is gone, or it belongs to a user now
	}
	if err := m.node.DeletePort(ctx, p.Node, p.Den, p.Port, p.Protocol); err != nil && statusOf(err) != http.StatusNotFound {
		m.log.Warn("remove the port of a forward", "node", p.Node, "den", p.Den, "port", p.Port, "err", err)
		return false
	}
	return true
}

// isPort reports whether p is port with protocol. A node before UDP ports sends no protocol.
func isPort(p model.Port, port int, protocol string) bool {
	return p.Port == port && (p.Protocol == protocol || p.Protocol == "" && protocol == model.PortProtocolTCP)
}
