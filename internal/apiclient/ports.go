package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Close codes of a port tunnel, next to 1000 (both sides done) and 1011 (error).
const (
	PortCloseDisabled = 4001 // the port was disabled
	PortCloseIdle     = 4002 // idle timeout
	PortCloseStopped  = 4003 // the den stopped
)

// maxPortFrame bounds the size of one binary frame a PortConn writes.
const maxPortFrame = 64 << 10

func portPath(node, id string, port int) string {
	return denPath(node, id) + "/ports/" + strconv.Itoa(port)
}

// Ports lists the forwarded ports of a den.
func (c *Client) Ports(ctx context.Context, node, id string) ([]model.Port, error) {
	return list[model.Port](ctx, c, denPath(node, id)+"/ports")
}

// SetPort adds or changes a forwarded port. protocol is tcp ("" too) or
// udp: udp needs the node feature udp. A nil field of req keeps the
// current value. A new port starts enabled, not HTTP.
func (c *Client) SetPort(ctx context.Context, node, id string, port int, protocol string, req model.PortRequest) (*model.Port, error) {
	path, err := c.protocolPath(ctx, node, portPath(node, id, port), protocol)
	if err != nil {
		return nil, err
	}
	var out model.Port
	if err := c.doJSON(ctx, http.MethodPut, path, nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeletePort removes a forwarded port and closes its connections.
func (c *Client) DeletePort(ctx context.Context, node, id string, port int, protocol string) error {
	path, err := c.protocolPath(ctx, node, portPath(node, id, port), protocol)
	if err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, path, nil, nil, nil)
}

// protocolPath adds ?protocol=udp to a port path. An old node ignores the
// query and would act on the TCP port, so udp needs the node feature.
func (c *Client) protocolPath(ctx context.Context, node, path, protocol string) (string, error) {
	switch protocol {
	case "", model.PortProtocolTCP:
		return path, nil
	case model.PortProtocolUDP:
		if err := c.requireUDP(ctx, node); err != nil {
			return "", err
		}
		return path + "?protocol=udp", nil
	}
	return "", &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf("protocol must be tcp or udp (got %q)", protocol)}
}

// requireUDP is a 409 needs_upgrade error when the node has no UDP ports.
func (c *Client) requireUDP(ctx context.Context, node string) error {
	info, err := c.NodeInfo(ctx, node)
	if err != nil {
		return err
	}
	if model.HasFeature(info.Version, info.APIFeatures, model.FeatureUDP) {
		return nil
	}
	return &Error{
		Status: http.StatusConflict, Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("node %s needs Knoll v%s for UDP (it runs %s). Upgrade it: %s",
			info.Name, model.NodeFeatureSince[model.FeatureUDP], displayVersion(info.Version), UpgradeAdvice(node, info.Version, info.APIFeatures)),
	}
}

// Listening lists the TCP ports with a listening socket in a running
// den; all adds the bound UDP ports (node feature udp).
func (c *Client) Listening(ctx context.Context, node, id string, all bool) ([]model.ListeningPort, error) {
	path := denPath(node, id) + "/listening"
	if all {
		if err := c.requireUDP(ctx, node); err != nil {
			return nil, err
		}
		path += "?protocol=all"
	}
	return list[model.ListeningPort](ctx, c, path)
}

// PortURL returns a link to the HTTP proxy of a port that needs no other
// credentials. req.Node is the node ref, not escaped.
func (c *Client) PortURL(ctx context.Context, req model.PortURLRequest) (*model.PortURL, error) {
	var out model.PortURL
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/port-urls", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Where OpenPortURL asks for a proxy URL.
const (
	ViaLocal = "local" // the local hub: a link through this machine
	ViaRelay = "relay" // the relay of the node: a link through the relay
)

// PortURLOptions of OpenPortURL.
type PortURLOptions struct {
	Via      string // "" (the hub or relay of c), ViaLocal or ViaRelay
	KeepPath bool   // a quick route keeps /f/<team>/<name> in the path of the app
	By       string // created_by of a quick route: cli or mcp
}

// ProxyLink is a proxy URL of a port. A link through a relay with a routes
// host is a quick route, as the Relay button of the UI makes: a secret link
// on the routes host that stops after a day without use.
type ProxyLink struct {
	model.PortURL
	Route *model.Entrance `json:"route,omitempty"` // the quick route
	// Note says why a relay link is a /p/ link on the relay address, not a quick route.
	Note string `json:"note,omitempty"`
}

// OpenPortURL enables the TCP port as HTTP when needed, as the UI does, then makes a proxy URL.
// ViaLocal needs a local hub; ViaRelay asks the relay of the node (through its profile on a local hub).
func (c *Client) OpenPortURL(ctx context.Context, n *model.NodeSummary, den string, port int, o PortURLOptions) (*ProxyLink, error) {
	if o.Via != "" && o.Via != ViaLocal && o.Via != ViaRelay {
		return nil, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf("via %q: want local or relay", o.Via)}
	}
	node := NodeRef(n)
	me, err := c.Me(ctx)
	if err != nil {
		return nil, err
	}
	local := me.Context == "local"
	if o.Via == ViaLocal && !local {
		return nil, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest,
			Message: "a link through this machine needs the local Knoll hub (the Knoll app or `knoll serve`); this client talks to a relay"}
	}
	// On a local hub, the relay of the node answers through the profile of the node.
	rc, relayPrefix, relayNode := c, "", node
	if o.Via == ViaRelay && local {
		profile, team, id, ok := relayRef(node)
		if !ok {
			return nil, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest,
				Message: fmt.Sprintf("node %s is not on a relay: it has no relay link. Use a link through this machine", nodeLabel(*n))}
		}
		rc, relayPrefix, relayNode = c.WithTeam(team), "/api/v1/profiles/"+url.PathEscape(profile)+"/relay", id
	}
	if err := c.ensureHTTPPort(ctx, node, den, port); err != nil {
		return nil, err
	}
	var note string
	if o.Via == ViaRelay || o.Via == "" && !local {
		var info model.RelayInfo
		if err := rc.doJSON(ctx, http.MethodGet, relayPrefix+"/api/v1/relay/info", nil, nil, &info); err != nil {
			return nil, err
		}
		if note = quickRouteWhy(info); note == "" {
			link, err := c.quickRoute(ctx, node, den, port, o)
			if err == nil {
				return link, nil
			}
			// The relay refuses the route (a permission, or a relay before quick routes): the /p/ link still works.
			if !IsForbidden(err) && !IsBadRequest(err) {
				return nil, err
			}
			note = err.Error()
		}
	}
	var u *model.PortURL
	if relayPrefix == "" {
		u, err = c.PortURL(ctx, model.PortURLRequest{Node: node, Den: den, Port: port})
	} else {
		u = &model.PortURL{}
		err = rc.doJSON(ctx, http.MethodPost, relayPrefix+"/api/v1/port-urls", nil, model.PortURLRequest{Node: relayNode, Den: den, Port: port}, u)
	}
	if err != nil {
		return nil, err
	}
	if u.BrowserURL == "" {
		u.BrowserURL = u.URL
	}
	return &ProxyLink{PortURL: *u, Note: note}, nil
}

// quickRouteWhy says why a relay makes no quick route; "" when it does.
func quickRouteWhy(info model.RelayInfo) string {
	switch {
	case info.Entrances != nil && !info.Entrances.Routes && info.Entrances.RoutesOff != "":
		return info.Entrances.RoutesOff
	case info.Entrances == nil || !info.Entrances.Routes:
		return "the relay has no routes host: ask the operator to set one"
	case !slices.Contains(info.Entrances.Modes, model.EntranceModeLink):
		return "the relay operator turned secret links off"
	}
	return ""
}

// quickRoute makes the one-click relay link of a port, or gives the quick route of an earlier call a new link.
func (c *Client) quickRoute(ctx context.Context, node, den string, port int, o PortURLOptions) (*ProxyLink, error) {
	e, err := c.CreateEntrance(ctx, model.EntranceRequest{Kind: model.EntranceRoute, Node: node, Den: den, RemotePort: port,
		Quick: true, Mode: model.ForwardPersistent, CreatedBy: o.By, Route: &model.RouteOptions{StripPrefix: new(!o.KeepPath)}})
	if err != nil {
		return nil, err
	}
	if e.Access == nil || e.Access.Link == "" {
		return nil, fmt.Errorf("the relay made route %s without a secret link", e.Ref)
	}
	link := &ProxyLink{PortURL: model.PortURL{URL: e.Access.Link, BrowserURL: e.Access.Link}, Route: e}
	if e.Access.ExpiresAt != nil {
		link.ExpiresAt = *e.Access.ExpiresAt
	}
	return link, nil
}

// ensureHTTPPort enables the TCP port and marks it HTTP when it is not both.
func (c *Client) ensureHTTPPort(ctx context.Context, node, den string, port int) error {
	ports, err := c.Ports(ctx, node, den)
	if err != nil {
		return err
	}
	for _, p := range ports {
		if p.Port == port && p.Protocol != model.PortProtocolUDP && p.Enabled && p.HTTP {
			return nil
		}
	}
	_, err = c.SetPort(ctx, node, den, port, model.PortProtocolTCP, model.PortRequest{Enabled: new(true), HTTP: new(true)})
	return err
}

// relayRef splits a node ref <profile>:<team id>:<node id> of a local hub.
// The profile can hold ':' (a relay port): it splits from the right.
func relayRef(ref string) (profile, team, node string, ok bool) {
	i := strings.LastIndexByte(ref, ':')
	if i <= 0 {
		return "", "", "", false
	}
	j := strings.LastIndexByte(ref[:i], ':')
	if j <= 0 {
		return "", "", "", false
	}
	profile, team, node = ref[:j], ref[j+1:i], ref[i+1:]
	return profile, team, node, team != "" && node != ""
}

// PortClosedError is the close code and reason of a tunnel that did not end
// with a normal close, for example PortCloseDisabled.
type PortClosedError struct {
	Code   int
	Reason string
}

func (e *PortClosedError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("tunnel closed (code %d)", e.Code)
	}
	return fmt.Sprintf("tunnel closed: %s (code %d)", e.Reason, e.Code)
}

// PortConn is a net.Conn to a den port through a WebSocket tunnel. Read
// returns io.EOF after a remote half-close or a normal end, else a *PortClosedError.
// A deadline that expires during a call closes the tunnel, as in websocket.NetConn.
type PortConn struct {
	conn   *websocket.Conn
	addr   portAddr
	closed atomic.Bool

	readMu      sync.Mutex
	readCtx     context.Context
	readCancel  context.CancelFunc
	readTimer   *time.Timer
	readExpired atomic.Bool
	reader      io.Reader
	readErr     error // sticky end of the read side

	writeMu      sync.Mutex
	writeCtx     context.Context
	writeCancel  context.CancelFunc
	writeTimer   *time.Timer
	writeExpired atomic.Bool
	writeClosed  bool
}

// DialPort opens a tunnel to an enabled port of a running den. ctx
// bounds the dial only: Close ends the connection. A port that is not
// enabled or a den that does not run is a conflict API error. A port
// without a listener is an unavailable API error.
func (c *Client) DialPort(ctx context.Context, node, id string, port int) (*PortConn, error) {
	conn, addr, err := c.dialWS(ctx, portPath(node, id, port)+"/tunnel", "tunnel", port)
	if err != nil {
		return nil, err
	}
	return newPortConn(conn, addr), nil
}

// dialWS opens a WebSocket on an API path; an HTTP error answer is an API error.
func (c *Client) dialWS(ctx context.Context, path, what string, port int) (*websocket.Conn, string, error) {
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, "", fmt.Errorf("%s url: %w", what, err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return nil, "", fmt.Errorf("%s url: unsupported scheme %q", what, u.Scheme)
	}
	h := http.Header{}
	c.setHeaders(h)
	return dialWSURL(ctx, c.HTTP, u.String(), h, fmt.Sprintf("%s to port %d", what, port))
}

// DialPortURL opens a port tunnel WebSocket at u (ws or wss) with hc and the
// headers h. The relay uses it to reach a node over its link. ctx bounds the
// dial only.
func DialPortURL(ctx context.Context, hc *http.Client, u string, h http.Header) (*PortConn, error) {
	conn, addr, err := dialWSURL(ctx, hc, u, h, "tunnel")
	if err != nil {
		return nil, err
	}
	return newPortConn(conn, addr), nil
}

// dialWSURL opens the WebSocket at u and returns it with the redacted URL.
func dialWSURL(ctx context.Context, hc *http.Client, u string, h http.Header, what string) (*websocket.Conn, string, error) {
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: hc, HTTPHeader: h})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			return nil, "", errorFromResponse(resp)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, "", ctxErr
		}
		return nil, "", fmt.Errorf("open %s: %w", what, err)
	}
	addr := u
	if pu, err := url.Parse(u); err == nil {
		addr = pu.Redacted()
	}
	return conn, addr, nil
}

func newPortConn(conn *websocket.Conn, addr string) *PortConn {
	conn.SetReadLimit(-1)
	p := &PortConn{conn: conn, addr: portAddr(addr)}
	p.readCtx, p.readCancel = context.WithCancel(context.Background())
	p.writeCtx, p.writeCancel = context.WithCancel(context.Background())
	p.readTimer = stoppedTimer(func() { expire(&p.readMu, &p.readExpired, p.readCancel) })
	p.writeTimer = stoppedTimer(func() { expire(&p.writeMu, &p.writeExpired, p.writeCancel) })
	return p
}

// MaxDatagram is the largest UDP payload of one flow message.
const MaxDatagram = 65507

// UDPConn is one UDP flow to a den port: each WebSocket message is one
// datagram. ReadDatagram returns io.EOF after a normal end, else a *PortClosedError.
type UDPConn struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	closed atomic.Bool
}

// DialUDP opens a UDP flow to an enabled UDP port of a running den
// (node feature udp). idleSec > 0 closes the flow after that many idle
// seconds on the node (0: the node default). ctx bounds the dial only.
func (c *Client) DialUDP(ctx context.Context, node, id string, port, idleSec int) (*UDPConn, error) {
	if err := c.requireUDP(ctx, node); err != nil {
		return nil, err
	}
	path := portPath(node, id, port) + "/udp"
	if idleSec > 0 {
		path += "?idle=" + strconv.Itoa(idleSec)
	}
	conn, _, err := c.dialWS(ctx, path, "UDP flow", port)
	if err != nil {
		return nil, err
	}
	return newUDPConn(conn), nil
}

// DialUDPURL opens a UDP flow WebSocket at u (ws or wss) with hc and the
// headers h. The relay uses it to reach a node over its link. ctx bounds
// the dial only.
func DialUDPURL(ctx context.Context, hc *http.Client, u string, h http.Header) (*UDPConn, error) {
	conn, _, err := dialWSURL(ctx, hc, u, h, "UDP flow")
	if err != nil {
		return nil, err
	}
	return newUDPConn(conn), nil
}

func newUDPConn(conn *websocket.Conn) *UDPConn {
	conn.SetReadLimit(MaxDatagram)
	u := &UDPConn{conn: conn}
	u.ctx, u.cancel = context.WithCancel(context.Background())
	return u
}

// ReadDatagram reads one datagram into p (MaxDatagram bytes hold every one).
func (u *UDPConn) ReadDatagram(p []byte) (int, error) {
	for {
		typ, r, err := u.conn.Reader(u.ctx)
		if err != nil {
			return 0, u.mapErr(err)
		}
		if typ != websocket.MessageBinary {
			_, _ = io.Copy(io.Discard, r)
			continue
		}
		n, err := io.ReadFull(r, p)
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, u.mapErr(err)
		}
		var extra [1]byte
		if m, _ := r.Read(extra[:]); m == 0 {
			return n, nil
		}
		return n, fmt.Errorf("datagram larger than %d bytes", len(p))
	}
}

// WriteDatagram sends one datagram. It is safe for concurrent use.
func (u *UDPConn) WriteDatagram(p []byte) error {
	if len(p) > MaxDatagram {
		return fmt.Errorf("datagram of %d bytes: the limit is %d", len(p), MaxDatagram)
	}
	return u.mapErr(u.conn.Write(u.ctx, websocket.MessageBinary, p))
}

// Close ends the flow.
func (u *UDPConn) Close() error {
	if u.closed.Swap(true) {
		return nil
	}
	_ = u.conn.Close(websocket.StatusNormalClosure, "")
	u.cancel()
	return nil
}

func (u *UDPConn) mapErr(err error) error {
	if err == nil {
		return nil
	}
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Code == websocket.StatusNormalClosure {
			return io.EOF
		}
		return &PortClosedError{Code: int(ce.Code), Reason: ce.Reason}
	}
	if u.closed.Load() {
		return net.ErrClosed
	}
	return err
}

func stoppedTimer(f func()) *time.Timer {
	t := time.AfterFunc(time.Hour, f)
	t.Stop()
	return t
}

// expire marks a deadline as passed. A call in progress is canceled, which
// closes the tunnel.
func expire(mu *sync.Mutex, expired *atomic.Bool, cancel context.CancelFunc) {
	expired.Store(true)
	if !mu.TryLock() {
		cancel()
		return
	}
	mu.Unlock()
}

// Read reads bytes the den port sent.
func (p *PortConn) Read(b []byte) (int, error) {
	p.readMu.Lock()
	defer p.readMu.Unlock()
	for {
		if p.readErr != nil {
			return 0, p.readErr
		}
		if p.readExpired.Load() {
			return 0, os.ErrDeadlineExceeded
		}
		if p.reader != nil {
			n, err := p.reader.Read(b)
			if errors.Is(err, io.EOF) {
				p.reader = nil
				err = nil
			}
			if err != nil {
				p.readErr = p.mapErr(err, &p.readExpired)
				return n, p.readErr
			}
			if n > 0 || len(b) == 0 {
				return n, nil
			}
			continue
		}
		typ, r, err := p.conn.Reader(p.readCtx)
		if err != nil {
			p.readErr = p.mapErr(err, &p.readExpired)
			return 0, p.readErr
		}
		if typ == websocket.MessageBinary {
			p.reader = r
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(r, 4096))
		if err != nil {
			p.readErr = p.mapErr(err, &p.readExpired)
			return 0, p.readErr
		}
		var msg struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &msg) == nil && msg.Type == "eof" {
			p.readErr = io.EOF
		}
	}
}

// Write sends b to the den port. It is safe to call from several
// goroutines: each call is sent whole, in order.
func (p *PortConn) Write(b []byte) (int, error) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.writeClosed {
		return 0, fmt.Errorf("write to port tunnel: %w", net.ErrClosed)
	}
	n := 0
	for n < len(b) {
		if p.writeExpired.Load() {
			return n, os.ErrDeadlineExceeded
		}
		chunk := b[n:min(len(b), n+maxPortFrame)]
		if err := p.conn.Write(p.writeCtx, websocket.MessageBinary, chunk); err != nil {
			return n, p.mapErr(err, &p.writeExpired)
		}
		n += len(chunk)
	}
	return n, nil
}

// CloseWrite tells the den port that no more bytes come (TCP
// half-close). Read still works.
func (p *PortConn) CloseWrite() error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.writeClosed {
		return nil
	}
	p.writeClosed = true
	return p.mapErr(p.conn.Write(p.writeCtx, websocket.MessageText, []byte(`{"type":"eof"}`)), &p.writeExpired)
}

// Close ends the tunnel in both directions.
func (p *PortConn) Close() error {
	if p.closed.Swap(true) {
		return nil
	}
	p.readTimer.Stop()
	p.writeTimer.Stop()
	// The peer may close first (4001, 4003): the handshake error says nothing new.
	_ = p.conn.Close(websocket.StatusNormalClosure, "")
	p.readCancel()
	p.writeCancel()
	return nil
}

func (p *PortConn) mapErr(err error, expired *atomic.Bool) error {
	if err == nil {
		return nil
	}
	if expired.Load() {
		return os.ErrDeadlineExceeded
	}
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Code == websocket.StatusNormalClosure {
			return io.EOF
		}
		return &PortClosedError{Code: int(ce.Code), Reason: ce.Reason}
	}
	if p.closed.Load() {
		return net.ErrClosed
	}
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// LocalAddr returns the tunnel URL: a tunnel has no local TCP address.
func (p *PortConn) LocalAddr() net.Addr { return p.addr }

// RemoteAddr returns the tunnel URL.
func (p *PortConn) RemoteAddr() net.Addr { return p.addr }

// SetDeadline sets the read and write deadlines.
func (p *PortConn) SetDeadline(t time.Time) error {
	_ = p.SetReadDeadline(t)
	return p.SetWriteDeadline(t)
}

// SetReadDeadline sets the read deadline. A zero t removes it.
func (p *PortConn) SetReadDeadline(t time.Time) error {
	setDeadline(p.readTimer, &p.readExpired, t)
	return nil
}

// SetWriteDeadline sets the write deadline. A zero t removes it.
func (p *PortConn) SetWriteDeadline(t time.Time) error {
	setDeadline(p.writeTimer, &p.writeExpired, t)
	return nil
}

func setDeadline(timer *time.Timer, expired *atomic.Bool, t time.Time) {
	timer.Stop()
	expired.Store(false)
	if t.IsZero() {
		return
	}
	timer.Reset(max(time.Until(t), 1))
}

type portAddr string

func (a portAddr) Network() string { return "websocket" }
func (a portAddr) String() string  { return string(a) }

var _ net.Conn = (*PortConn)(nil)
