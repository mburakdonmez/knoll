package server

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/tunnel"
)

const (
	proofKept   = 10 * time.Minute // then Knoll checks the URL again
	noProofKept = time.Minute
	proofWait   = 2 * time.Second // the longest time that lists wait for one check
)

// relayProofs remembers for a short time whether the relay of a link confirms another URL as its own.
type relayProofs struct {
	check func(ctx context.Context, relayURL, teamID, nodeID, token string) error // nil: tunnel.CheckRelayIdentity
	wait  time.Duration                                                           // 0: proofWait

	mu    sync.Mutex
	byURL map[proofKey]*relayProof
}

// proofKey has all that the answer depends on: a renewed link has another token.
type proofKey struct{ link, token, url string }

type relayProof struct {
	deadline time.Time     // of the wait for the check
	done     chan struct{} // closed after the check, which sets the fields below
	ok       bool
	until    time.Time
}

func (r *relayProof) expired() bool {
	select {
	case <-r.done:
		return time.Now().After(r.until)
	default:
		return false
	}
}

// confirmed reports whether the relay of l proved that rawURL is its URL too. The check goes on after
// the wait, so a later list has its answer.
func (p *relayProofs) confirmed(ctx context.Context, l StoredLink, rawURL string) bool {
	to, err := tunnel.NormalizeRelayURL(rawURL, true)
	if err != nil {
		return false
	}
	r := p.proof(l, to)
	wait := time.NewTimer(time.Until(r.deadline))
	defer wait.Stop()
	select {
	case <-r.done:
		return r.ok
	default:
	}
	select {
	case <-r.done:
		return r.ok
	case <-wait.C:
	case <-ctx.Done():
	}
	return false
}

// proof is the check of l at the normalized URL to: the one that is known or runs, else a new one.
func (p *relayProofs) proof(l StoredLink, to string) *relayProof {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := proofKey{l.ID, l.NodeToken, to}
	if r := p.byURL[key]; r != nil && !r.expired() {
		return r
	}
	maps.DeleteFunc(p.byURL, func(_ proofKey, r *relayProof) bool { return r.expired() })
	check, wait := p.check, p.wait
	if check == nil {
		check = tunnel.CheckRelayIdentity
	}
	if wait == 0 {
		wait = proofWait
	}
	r := &relayProof{deadline: time.Now().Add(wait), done: make(chan struct{})}
	if p.byURL == nil {
		p.byURL = map[proofKey]*relayProof{}
	}
	p.byURL[key] = r
	go func() {
		defer close(r.done)
		r.ok = check(context.Background(), to, l.TeamID, l.NodeID, l.NodeToken) == nil // it has a time limit
		r.until = time.Now().Add(noProofKept)
		if r.ok {
			r.until = time.Now().Add(proofKept)
		}
	}()
	return r
}
