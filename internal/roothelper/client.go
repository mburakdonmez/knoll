package roothelper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// Client calls a helper.
type Client struct {
	Path string // the socket (pipe)
	// Wait is how long a call waits for the socket to appear: the helper restarts after helper.update.
	Wait time.Duration
}

// Default is the client of the helper of this machine (SocketEnv, else the default socket).
func Default() *Client {
	if p := os.Getenv(SocketEnv); p != "" {
		return &Client{Path: p, Wait: 10 * time.Second}
	}
	return &Client{Path: DefaultPaths().Socket, Wait: 10 * time.Second}
}

// ErrMissing means no helper answers on the socket.
var ErrMissing = errors.New("the Knoll root helper is not set up on this machine")

// Ping asks the helper for its version and operations. A missing helper is ErrMissing.
func (c *Client) Ping(ctx context.Context) (PingResult, error) {
	var p PingResult
	err := c.call(ctx, OpPing, nil, &p, nil, false)
	return p, err
}

// Call runs op with args. result (a pointer, or nil) gets the result; line gets each output line.
func (c *Client) Call(ctx context.Context, op string, args, result any, line func(string)) error {
	return c.call(ctx, op, args, result, line, true)
}

func (c *Client) call(ctx context.Context, op string, args, result any, line func(string), wait bool) error {
	if c == nil {
		return ErrMissing
	}
	conn, err := dial(ctx, c.Path)
	for deadline := time.Now().Add(c.Wait); err != nil && wait && isMissing(err) && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		conn, err = dial(ctx, c.Path)
	}
	if err != nil {
		if isMissing(err) {
			return ErrMissing
		}
		return fmt.Errorf("connect to the Knoll root helper: %w", err)
	}
	return exchange(ctx, conn, op, args, result, line)
}

// exchange sends one request on conn, reads the answer and closes conn.
func exchange(ctx context.Context, conn net.Conn, op string, args, result any, line func(string)) error {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := Request{V: ProtocolVersion, Op: op}
	if args != nil {
		raw, err := json.Marshal(args)
		if err != nil {
			return err
		}
		req.Args = raw
	}
	b, _ := json.Marshal(req)
	// The helper refuses a caller before it reads the request: it answers and closes the connection. So the client reads
	// the answer also after a failed write. The read does not wait for the write: the Windows pipe has no buffer, so the
	// two sides would wait for each other.
	sent := make(chan error, 1)
	go func() {
		_, err := conn.Write(append(b, '\n'))
		sent <- err
	}()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var f Frame
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			return fmt.Errorf("the Knoll root helper answered %q: %w", sc.Text(), err)
		}
		if !f.Done {
			if line != nil {
				line(f.Line)
			}
			continue
		}
		if f.Err != nil {
			return f.Err
		}
		if result != nil && len(f.Result) > 0 {
			return json.Unmarshal(f.Result, result)
		}
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := <-sent; err != nil {
		return fmt.Errorf("send to the Knoll root helper: %w", err)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read from the Knoll root helper: %w", err)
	}
	return errors.New("the Knoll root helper closed the connection without an answer")
}
