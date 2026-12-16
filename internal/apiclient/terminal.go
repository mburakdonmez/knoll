package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// Terminal is an interactive PTY session in a den. Read and Write carry
// raw PTY bytes. Read returns io.EOF when the shell ends.
type Terminal struct {
	conn *websocket.Conn
	ctx  context.Context

	readMu sync.Mutex
	reader io.Reader
}

// Terminal opens a PTY session (/bin/bash -l as user knoll) in a den.
// The session ends when ctx ends or Close is called.
func (c *Client) Terminal(ctx context.Context, node, id string, cols, rows int) (*Terminal, error) {
	u, err := url.Parse(c.baseURL + denPath(node, id) + "/terminal")
	if err != nil {
		return nil, fmt.Errorf("terminal url: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return nil, fmt.Errorf("terminal url: unsupported scheme %q", u.Scheme)
	}
	q := url.Values{}
	if cols > 0 && rows > 0 {
		q.Set("cols", strconv.Itoa(cols))
		q.Set("rows", strconv.Itoa(rows))
	}
	u.RawQuery = q.Encode()
	h := http.Header{}
	c.setHeaders(h)
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: c.HTTP, HTTPHeader: h})
	if err != nil {
		if resp != nil && resp.StatusCode >= 300 {
			return nil, errorFromResponse(resp)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("open terminal: %w", err)
	}
	conn.SetReadLimit(-1)
	return &Terminal{conn: conn, ctx: ctx}, nil
}

// Read reads PTY output. Text frames (control messages) are skipped.
func (t *Terminal) Read(p []byte) (int, error) {
	t.readMu.Lock()
	defer t.readMu.Unlock()
	for {
		if t.reader != nil {
			n, err := t.reader.Read(p)
			if errors.Is(err, io.EOF) {
				t.reader = nil
				if n > 0 {
					return n, nil
				}
				continue
			}
			return n, t.mapErr(err)
		}
		typ, r, err := t.conn.Reader(t.ctx)
		if err != nil {
			return 0, t.mapErr(err)
		}
		if typ != websocket.MessageBinary {
			if _, err := io.Copy(io.Discard, r); err != nil {
				return 0, t.mapErr(err)
			}
			continue
		}
		t.reader = r
	}
}

func (t *Terminal) mapErr(err error) error {
	if err == nil {
		return nil
	}
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway:
		return io.EOF
	}
	if errors.Is(err, io.EOF) || strings.Contains(err.Error(), "use of closed network connection") {
		return io.EOF
	}
	return err
}

// Write sends keyboard input to the PTY.
func (t *Terminal) Write(p []byte) (int, error) {
	if err := t.conn.Write(t.ctx, websocket.MessageBinary, p); err != nil {
		return 0, t.mapErr(err)
	}
	return len(p), nil
}

// Resize changes the PTY size.
func (t *Terminal) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}
	msg, err := json.Marshal(struct {
		Type string `json:"type"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}{"resize", cols, rows})
	if err != nil {
		return err
	}
	return t.mapErr(t.conn.Write(t.ctx, websocket.MessageText, msg))
}

// Close ends the session.
func (t *Terminal) Close() error {
	err := t.conn.Close(websocket.StatusNormalClosure, "")
	if err != nil && websocket.CloseStatus(err) != -1 {
		return nil
	}
	if err != nil && strings.Contains(err.Error(), "already wrote close") {
		return nil
	}
	return err
}
