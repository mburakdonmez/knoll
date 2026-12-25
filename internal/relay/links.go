package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// nodeKey names a registration: a node in a team. Node ids are scoped to
// their team, so teams never collide on (or take over) each other's nodes.
type nodeKey struct {
	team string
	node string
}

// link is the live connection of one registration: a yamux session from
// /api/v1/tunnel, or an in-process pipe for the host's own node. Every
// proxied HTTP connection is one stream opened with open.
type link struct {
	key       nodeKey
	open      func(ctx context.Context) (net.Conn, error)
	closeFn   func() error
	done      <-chan struct{}
	transport *http.Transport
	local     bool

	mu       sync.Mutex
	info     *model.NodeInfo
	polledAt time.Time
}

func newLink(key nodeKey, open func(ctx context.Context) (net.Conn, error), closeFn func() error, done <-chan struct{}) *link {
	l := &link{key: key, open: open, closeFn: closeFn, done: done}
	l.transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return l.open(ctx)
		},
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}
	return l
}

func (l *link) close() {
	l.transport.CloseIdleConnections()
	_ = l.closeFn()
}

func (l *link) snapshot() (*model.NodeInfo, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.info == nil {
		return nil, l.polledAt
	}
	cp := *l.info
	return &cp, l.polledAt
}

// poll fetches GET /api/v1/node over the link.
func (l *link) poll(ctx context.Context, now func() time.Time) (*model.NodeInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/v1/node", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Knoll-Team", l.key.team)
	resp, err := l.transport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("poll node %s: %w", l.key.node, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("poll node %s: status %d", l.key.node, resp.StatusCode)
	}
	var info model.NodeInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return nil, fmt.Errorf("poll node %s: decode: %w", l.key.node, err)
	}
	l.mu.Lock()
	l.info = &info
	l.polledAt = now()
	l.mu.Unlock()
	return &info, nil
}

// denIDs fetches GET /api/v1/dens over the link (the node answers
// with the dens of this link only).
func (l *link) denIDs(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/v1/dens", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Knoll-Team", l.key.team)
	resp, err := l.transport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("list dens on %s: %w", l.key.node, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("list dens on %s: status %d", l.key.node, resp.StatusCode)
	}
	var bs []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&bs); err != nil {
		return nil, fmt.Errorf("list dens on %s: decode: %w", l.key.node, err)
	}
	ids := make([]string, 0, len(bs))
	for _, b := range bs {
		if model.ValidDenID(b.ID) && model.ValidDenName(b.Name) {
			ids = append(ids, b.ID)
		}
	}
	return ids, nil
}

// pipeListener is a net.Listener fed by in-process connections. It lets an
// http.Server serve the host's own node over net.Pipe, so the in-process
// path is the same HTTP/1.1-over-a-stream path as a real tunnel.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (p *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case p.conns <- server:
		return client, nil
	case <-p.closed:
		client.Close()
		server.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

func (p *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipeListener) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipeListener) Addr() net.Addr { return pipeAddr{} }

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "in-process" }
