// Package apiclient is a typed Go client of the Knoll hub API.
//
// A hub is the local listener of `knoll serve` or a relay listener. Both
// expose /api/v1/nodes and route /api/v1/nodes/{node}/api/v1/... to the Node
// API of one node, so every node-scoped call goes through that prefix.
package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

// DefaultListen is the default local listener of `knoll serve`.
const DefaultListen = "127.0.0.1:7777"

// maxErrorBody bounds how much of an error response is read.
const maxErrorBody = 1 << 20

// Client talks to one hub. It is safe for concurrent use.
type Client struct {
	baseURL string
	token   string
	team    string                        // X-Knoll-Team on a relay
	program string                        // X-Knoll-Client: cli, mcp, ...
	agent   string                        // X-Knoll-Agent: the MCP client name of an AI agent
	filter  func(model.NodeSummary) bool  // --profile and --team on a local hub; nil: every node
	missing func(model.MissingNodes) bool // the filter of what is not in a list; nil: filter decides
	// nodes is the node list of the lookup of --team, for the first use; profiles are its profiles.
	nodes    *atomic.Pointer[model.NodeList]
	profiles []model.Profile
	// HTTP is the client used for every request. New sets a client without a
	// global timeout: calls are bounded by their context.
	HTTP *http.Client
}

// New returns a client of the hub at baseURL (for example
// "http://127.0.0.1:7777" or "https://relay.example.com"). token is the local
// token or a relay session token; it may be empty.
func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		program: "cli",
		HTTP:    &http.Client{},
	}
}

// WithProgram returns a copy of c that reports program (X-Knoll-Client, for
// example "mcp") and agent (X-Knoll-Agent, may be empty) on every call. The
// node shows them in the actor of activity entries.
func (c *Client) WithProgram(program, agent string) *Client {
	cp := *c
	cp.program, cp.agent = program, agent
	return &cp
}

// WithTeam returns a copy of c that selects team (id or slug) on a relay
// with the X-Knoll-Team header. An empty team selects the relay default.
func (c *Client) WithTeam(team string) *Client {
	cp := *c
	cp.team = team
	return &cp
}

// Team returns the team the client selects, or "".
func (c *Client) Team() string { return c.team }

// BaseURL returns the hub base URL without a trailing slash.
func (c *Client) BaseURL() string { return c.baseURL }

// Token returns the bearer token the client sends.
func (c *Client) Token() string { return c.token }

// DefaultHome returns $KNOLL_HOME, else ~/.knoll.
func DefaultHome() (string, error) {
	if h := os.Getenv("KNOLL_HOME"); h != "" {
		return h, nil
	}
	u, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find home directory: %w", err)
	}
	return filepath.Join(u, ".knoll"), nil
}

// FromHome returns a client of the local listener of the `knoll serve` that
// uses home as $KNOLL_HOME. An empty home means DefaultHome. The listen
// address comes from $KNOLL_LISTEN, else the "listen" key of
// home/config.json, else DefaultListen. The token is home/local-token.
func FromHome(home string) (*Client, error) {
	if home == "" {
		h, err := DefaultHome()
		if err != nil {
			return nil, err
		}
		home = h
	}
	listen := os.Getenv("KNOLL_LISTEN")
	if listen == "" {
		l, err := listenFromConfig(filepath.Join(home, "config.json"))
		if err != nil {
			return nil, err
		}
		listen = l
	}
	if listen == "" {
		listen = DefaultListen
	}
	raw, err := os.ReadFile(filepath.Join(home, "local-token"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no local token in %s: start `knoll serve` first, or pass --url and --token", home)
		}
		return nil, fmt.Errorf("read local token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, fmt.Errorf("local token file %s is empty", filepath.Join(home, "local-token"))
	}
	base, err := listenURL(listen)
	if err != nil {
		return nil, err
	}
	return New(base, token), nil
}

func listenFromConfig(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("read config: %w", err)
	}
	var cfg struct {
		Listen string `json:"listen"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	return cfg.Listen, nil
}

// listenURL turns a listen address into a URL a client can dial. A wildcard
// host (0.0.0.0, ::, empty) becomes the loopback address.
func listenURL(listen string) (string, error) {
	if strings.HasPrefix(listen, "http://") || strings.HasPrefix(listen, "https://") {
		return strings.TrimRight(listen, "/"), nil
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen address %q: %w", listen, err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::", "[::]":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// request is one HTTP call to the hub.
type request struct {
	method      string
	path        string // starts with /api/v1
	query       url.Values
	body        io.Reader
	contentType string
	length      int64       // content length of body; 0 = unknown unless body is a *bytes.Reader
	header      http.Header // extra request headers
}

func (c *Client) newRequest(ctx context.Context, r request) (*http.Request, error) {
	u := c.baseURL + r.path
	if len(r.query) > 0 {
		u += "?" + r.query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u, r.body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if r.length > 0 {
		req.ContentLength = r.length
	}
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	c.setHeaders(req.Header)
	return req, nil
}

func (c *Client) setHeaders(h http.Header) {
	if c.token != "" {
		h.Set("Authorization", "Bearer "+c.token)
	}
	if c.team != "" {
		h.Set("X-Knoll-Team", c.team)
	}
	h.Set("User-Agent", "knoll/"+buildinfo.Version)
	if c.program != "" {
		h.Set(model.HeaderClient, c.program)
	}
	if c.agent != "" {
		h.Set(model.HeaderAgent, c.agent)
	}
}

// send performs r and returns the response when the status is 2xx. Other
// statuses become an *Error and the body is closed.
func (c *Client) send(ctx context.Context, r request) (*http.Response, error) {
	req, err := c.newRequest(ctx, r)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("%s %s: %w", r.method, r.path, err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	err = errorFromResponse(resp)
	if e, ok := err.(*Error); ok {
		return nil, c.needsUpgrade(ctx, r.method, r.path, e)
	}
	return nil, err
}

// doJSON sends in as JSON (when not nil) and decodes the response into out
// (when not nil).
func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, in, out any) error {
	r := request{method: method, path: path, query: query}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		r.body = bytes.NewReader(b)
		r.contentType = "application/json"
	}
	resp, err := c.send(ctx, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s response: %w", method, path, err)
	}
	return nil
}

// doBytes sends r and returns the whole response body.
func (c *Client) doBytes(ctx context.Context, r request) ([]byte, error) {
	resp, err := c.send(ctx, r)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s %s response: %w", r.method, r.path, err)
	}
	return b, nil
}
