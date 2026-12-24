package runner

import "sync"

// LinkGate refuses new dens of the links that Knoll removes. The server owns it, so it survives a restart of the
// runner. Every path that stores a new den record goes through Insert (docs/ARCHITECTURE.md, "Removed links and
// lost links"). A nil gate is open for every link.
type LinkGate struct {
	mu     sync.RWMutex // inserts hold it shared, so Close waits for them
	closed map[string]bool
}

// Close refuses new dens of these links from now on. It first waits for the inserts that run, so a den that
// passed the gate is in the store when Close returns. It returns the links whose gate was open.
func (g *LinkGate) Close(links ...string) (opened []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed == nil {
		g.closed = map[string]bool{}
	}
	for _, l := range links {
		if !g.closed[l] {
			g.closed[l] = true
			opened = append(opened, l)
		}
	}
	return opened
}

// Open permits new dens of these links again.
func (g *LinkGate) Open(links ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, l := range links {
		delete(g.closed, l)
	}
}

// Insert runs insert, which stores the record of a new den of link ("": a local den), or refuses it. insert
// must only write to the store: a call to an engine or to the network would block a removal.
func (g *LinkGate) Insert(link string, insert func() error) error {
	if g != nil && link != "" {
		g.mu.RLock()
		defer g.mu.RUnlock()
		if g.closed[link] {
			return conflict("this link is being removed")
		}
	}
	return insert()
}
