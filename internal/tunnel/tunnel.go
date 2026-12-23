// Package tunnel is the node side of a relay connection: it dials
// wss://<relay>/api/v1/tunnel, runs a yamux server on it and serves the
// local Node API on every stream the relay opens. It reconnects with
// jittered backoff until stopped.
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
)

// YamuxConfig is the session config both tunnel ends use.
func YamuxConfig(log *slog.Logger) *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 15 * time.Second
	cfg.ConnectionWriteTimeout = 20 * time.Second
	cfg.MaxStreamWindowSize = 1 << 20
	cfg.AcceptBacklog = 512
	cfg.LogOutput = nil
	cfg.Logger = slogYamux{log}
	return cfg
}

type slogYamux struct{ log *slog.Logger }

func (l slogYamux) Print(v ...any) {
	l.log.Debug(strings.TrimSpace(fmt.Sprint(v...)), "component", "yamux")
}
func (l slogYamux) Printf(format string, v ...any) {
	l.log.Debug(fmt.Sprintf(format, v...), "component", "yamux")
}
func (l slogYamux) Println(v ...any) {
	l.log.Debug(strings.TrimSpace(fmt.Sprint(v...)), "component", "yamux")
}

// ErrTokenRejected means the relay refused the node token (node deleted or
// re-registered elsewhere). The client stops; the node must register again.
var ErrTokenRejected = errors.New("relay rejected the node token")

// CheckRelayURL parses a relay base URL and drops its query and trailing
// slashes. http:// is allowed only for loopback hosts or with insecure set.
func CheckRelayURL(raw string, insecure bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("relay URL is empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("relay URL: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("relay URL %q has no host", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !insecure && !isLoopback(u.Hostname()) {
			return nil, fmt.Errorf("relay URL %q: use https, or allow http with --insecure-relay", raw)
		}
	default:
		return nil, fmt.Errorf("relay URL %q: scheme must be https or http", raw)
	}
	// Trim the escaped path: "%2F" at its end is not a trailing slash.
	path := strings.TrimRight(u.EscapedPath(), "/")
	if u.Path, err = url.PathUnescape(path); err != nil {
		return nil, fmt.Errorf("relay URL: %w", err)
	}
	u.RawPath = path
	u.RawQuery, u.ForceQuery = "", false
	u.Fragment, u.RawFragment = "", ""
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Config of a tunnel client.
type Config struct {
	RelayURL  string
	Insecure  bool // allow http:// to a non-loopback relay
	NodeToken string
	Handler   http.Handler // the local Node API, rooted at "/"
	// Scope sets the request context of every proxied request (the link
	// scope); it never reads request headers. Nil keeps the context.
	Scope  func(context.Context) context.Context
	Logger *slog.Logger
	// OnChange is called after every connect and disconnect.
	OnChange func(Status)
	// Backoff bounds; zero means 1 s and 30 s.
	MinBackoff, MaxBackoff time.Duration
}

// Status of a tunnel client.
type Status struct {
	Connected bool
	LastError string
	Since     time.Time
}

// Client keeps a node connected to its relay.
type Client struct {
	cfg    Config
	wsURL  string
	log    *slog.Logger
	mu     sync.Mutex
	status Status
}

// New validates cfg and returns a client; call Run to connect.
func New(cfg Config) (*Client, error) {
	u, err := CheckRelayURL(cfg.RelayURL, cfg.Insecure)
	if err != nil {
		return nil, err
	}
	if cfg.NodeToken == "" {
		return nil, errors.New("tunnel: node token is empty")
	}
	if cfg.Handler == nil {
		return nil, errors.New("tunnel: handler is nil")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = time.Second
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 30 * time.Second
	}
	// http becomes ws, and https becomes wss.
	wsURL := "ws" + strings.TrimPrefix(u.String(), "http") + "/api/v1/tunnel"
	return &Client{cfg: cfg, wsURL: wsURL, log: cfg.Logger.With("component", "tunnel")}, nil
}

// Status reports whether the tunnel is up.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *Client) setStatus(connected bool, err error) {
	c.mu.Lock()
	c.status.Connected = connected
	c.status.Since = time.Now()
	if err != nil {
		c.status.LastError = err.Error()
	} else if connected {
		c.status.LastError = ""
	}
	st := c.status
	c.mu.Unlock()
	if c.cfg.OnChange != nil {
		c.cfg.OnChange(st)
	}
}

// Run connects and serves until ctx ends (returns nil) or the relay
// rejects the node token (returns ErrTokenRejected).
func (c *Client) Run(ctx context.Context) error {
	backoff := c.cfg.MinBackoff
	for {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			c.setStatus(false, nil)
			return nil
		}
		if errors.Is(err, ErrTokenRejected) {
			c.log.Error("relay rejected this node; sign in or join again", "relay", c.cfg.RelayURL)
			c.setStatus(false, err)
			return err
		}
		c.setStatus(false, err)
		if time.Since(start) > 30*time.Second {
			backoff = c.cfg.MinBackoff
		}
		// Full jitter in [backoff/2, backoff) spreads reconnects after a relay restart.
		wait := backoff/2 + time.Duration(rand.Int64N(int64(backoff/2)+1))
		c.log.Warn("tunnel down, reconnecting", "relay", c.cfg.RelayURL, "err", err, "in", wait.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		backoff = min(backoff*2, c.cfg.MaxBackoff)
	}
}

// session runs one tunnel connection until it breaks.
func (c *Client) session(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	conn, resp, err := websocket.Dial(dialCtx, c.wsURL, &websocket.DialOptions{
		HTTPHeader:      http.Header{"Authorization": {"Bearer " + c.cfg.NodeToken}},
		CompressionMode: websocket.CompressionDisabled,
	})
	cancel()
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return ErrTokenRejected
		}
		return fmt.Errorf("dial relay: %w", err)
	}
	// NetConn's ctx bounds the connection's whole life.
	connCtx, stop := context.WithCancel(ctx)
	defer stop()
	nc := websocket.NetConn(connCtx, conn, websocket.MessageBinary)
	sess, err := yamux.Server(nc, YamuxConfig(c.log))
	if err != nil {
		nc.Close()
		return fmt.Errorf("start yamux: %w", err)
	}
	defer sess.Close()

	c.log.Info("tunnel connected", "relay", c.cfg.RelayURL)
	c.setStatus(true, nil)

	srv := &http.Server{
		Handler:           c.cfg.Handler,
		ReadHeaderTimeout: 30 * time.Second,
		ErrorLog:          slog.NewLogLogger(c.log.Handler(), slog.LevelDebug),
		BaseContext: func(net.Listener) context.Context {
			if c.cfg.Scope != nil {
				return c.cfg.Scope(connCtx)
			}
			return connCtx
		},
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(sess) }()
	select {
	case <-ctx.Done():
	case <-sess.CloseChan():
	case err = <-served:
	}
	srv.Close()
	sess.Close()
	if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, io.EOF) {
		return err
	}
	return errors.New("tunnel closed")
}
