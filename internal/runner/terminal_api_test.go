package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// dialTerminal opens the terminal of a new den of r with the User-Agent agent.
func dialTerminal(t *testing.T, r *runner.Runner, agent string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	h := nodeapi.New(r)
	b := (&actHarness{t: t, r: r, h: h}).create(model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, resp, err := websocket.Dial(t.Context(), srv.URL+"/api/v1/dens/"+b.ID+"/terminal", &websocket.DialOptions{HTTPHeader: http.Header{"User-Agent": {agent}}})
	if err == nil {
		t.Cleanup(func() { c.CloseNow() })
	}
	return c, resp, err
}

// The CLI gets a refused terminal as an HTTP error. A page cannot read that, so a browser gets the reason as output.
func TestRefusedTerminal(t *testing.T) {
	refused := fmt.Errorf("%w: install util-linux", backend.ErrNoTerminal)
	open := func() (backend.PTY, error) { return nil, refused }

	_, resp, err := dialTerminal(t, runner.NewTerminalRunner(t, open), "knoll/v0.3.3")
	if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("CLI: %+v, %v", resp, err)
	}
	var body model.ErrorBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error.Message != refused.Error() {
		t.Fatalf("CLI: %+v, %v", body, err)
	}

	c, _, err := dialTerminal(t, runner.NewTerminalRunner(t, open), "Mozilla/5.0")
	if err != nil {
		t.Fatal(err)
	}
	typ, data, err := c.Read(t.Context())
	if err != nil || typ != websocket.MessageBinary || string(data) != refused.Error()+"\r\n" {
		t.Fatalf("browser: %v %q, %v", typ, data, err)
	}
	if _, _, err = c.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("browser: close %v", err)
	}
}

// stuckPTY is a terminal whose program does not read: Write waits until Close. Read waits until end closes.
type stuckPTY struct {
	writes, end, closed chan struct{}
	once                sync.Once
}

func (p *stuckPTY) Read([]byte) (int, error) { <-p.end; return 0, io.EOF }
func (p *stuckPTY) Write([]byte) (int, error) {
	close(p.writes)
	<-p.closed
	return 0, io.ErrClosedPipe
}
func (p *stuckPTY) Resize(context.Context, int, int) error { return nil }
func (p *stuckPTY) Close() error                           { p.once.Do(func() { close(p.closed) }); return nil }

// The end of the output closes the terminal, also while an input waits for the program.
func TestTerminalEndsWhileAWriteWaits(t *testing.T) {
	p := &stuckPTY{writes: make(chan struct{}), end: make(chan struct{}), closed: make(chan struct{})}
	c, _, err := dialTerminal(t, runner.NewTerminalRunner(t, func() (backend.PTY, error) { return p, nil }), "knoll/v0.3.3")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Write(t.Context(), websocket.MessageBinary, []byte("input")); err != nil {
		t.Fatal(err)
	}
	<-p.writes
	close(p.end)
	if _, _, err := c.Read(t.Context()); websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Errorf("close: %v", err)
	}
	select {
	case <-p.closed:
	case <-time.After(10 * time.Second):
		_ = p.Close() // else the server of the test waits
		t.Fatal("the terminal stays open")
	}
}
