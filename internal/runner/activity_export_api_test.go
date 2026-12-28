package runner_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// exportLimit ends a call without an answer, and a read without a new byte.
const exportLimit = 30 * time.Second

// exportAPI is the Node API behind a real socket: direct, or through a relay and its tunnel.
type exportAPI struct {
	a       *actHarness
	exports atomic.Int32 // exports in progress on the node
	addr    string       // host:port
	base    string       // path before /api/v1/... of the node
	token   string
}

// ServeHTTP is the Node API. It counts the exports in progress.
func (x *exportAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/activity/export") {
		x.exports.Add(1)
		defer x.exports.Add(-1)
	}
	x.a.h.ServeHTTP(w, r)
}

// smallSends serves h with small send buffers: a large answer stays in progress until its client reads it.
func smallSends(t *testing.T, h http.Handler) *httptest.Server {
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		_ = c.(*net.TCPConn).SetWriteBuffer(16 << 10)
		return ctx
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func directAPI(t *testing.T) *exportAPI {
	x := &exportAPI{a: newActHarness(t)}
	x.addr = smallSends(t, x).Listener.Addr().String()
	return x
}

func relayAPI(t *testing.T) *exportAPI {
	x := &exportAPI{a: newActHarness(t), base: "/api/v1/nodes/studio"}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	rl, err := relay.New(relay.Config{Home: t.TempDir(), Version: "test", SecretsStore: "file:plain", Logger: quiet,
		ClockSource: func(context.Context) (string, time.Time, error) {
			return "test", time.Time{}, errors.New("no clock source in tests")
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rl.Close() })
	srv := smallSends(t, rl.Handler())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	api := &tunnel.API{BaseURL: srv.URL}
	sess, err := api.Signup(ctx, model.Credentials{Email: "owner@example.com", Password: "password123", SetupCode: rl.SetupCode()})
	if err != nil {
		t.Fatal(err)
	}
	api.Token = sess.Token
	me, err := api.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := api.Register(ctx, model.RegisterNodeRequest{NodeID: "studio", Name: "studio", TeamID: me.Team.ID})
	if err != nil {
		t.Fatal(err)
	}
	node, err := tunnel.New(tunnel.Config{RelayURL: srv.URL, NodeToken: reg.NodeToken, Handler: x, Logger: quiet,
		Scope: func(ctx context.Context) context.Context { return runner.WithLink(ctx, "link-1") }})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = node.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	x.addr, x.token = srv.Listener.Addr().String(), sess.Token
	for deadline := time.Now().Add(exportLimit); x.call(t, "GET", "/api/v1/node", nil, nil) != 200; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the node does not connect to the relay")
		}
	}
	return x
}

// call gives the status, 0 without an answer in time.
func (x *exportAPI) call(t *testing.T, method, path string, in, out any) int {
	t.Helper()
	raw, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(context.Background(), exportLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+x.addr+x.base+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	req.Close = true
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Logf("%s %s: %v", method, path, err)
		return 0
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func (x *exportAPI) create(t *testing.T) string {
	t.Helper()
	var b model.Den
	if code := x.call(t, "POST", "/api/v1/dens", model.CreateDenRequest{Kind: model.KindShell}, &b); code != 201 {
		t.Fatalf("create of a den = %d, want 201", code)
	}
	runner.WaitState(t, x.a.r, b.ID, model.StateRunning)
	return b.ID
}

// fill writes a log of about 4 MB. The buffers of both paths together hold less than 2 MB of it: a tunnel stream has
// a window of 1 MB, and the sockets of the client and of the server have fixed sizes.
func (x *exportAPI) fill(id string) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 256 {
		var sb strings.Builder
		for sb.Len() < 16<<10 {
			fmt.Fprintf(&sb, "%016x", rnd.Uint64())
		}
		e := activity.NodeCaller().Event(id, model.ActivityGroupCommands, "exec.run")
		e.Text = sb.String()
		x.a.r.Activity().Add(e)
	}
	x.a.r.Activity().Flush()
}

// want is the export of the log as it is now.
func (x *exportAPI) want(t *testing.T, id string) string {
	t.Helper()
	var out strings.Builder
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	evs := x.a.events(id, "")
	for i := range evs {
		if err := enc.Encode(evs[len(evs)-1-i]); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

// exportClient asks for one export and reads the answer when the test says so.
type exportClient struct{ net.Conn }

// Read has a time limit of its own, so a client on a slow machine can take longer for all of the answer.
func (c exportClient) Read(p []byte) (int, error) {
	_ = c.SetReadDeadline(time.Now().Add(exportLimit))
	return c.Conn.Read(p)
}

// export starts an export of den id and reads the head of the answer.
func (x *exportAPI) export(t *testing.T, id, query string) *http.Response {
	t.Helper()
	c, err := net.Dial("tcp", x.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.(*net.TCPConn).SetReadBuffer(256 << 10) // a fixed size: the system does not make it larger
	req, err := http.NewRequest("GET", "http://"+x.addr+x.base+"/api/v1/dens/"+id+"/activity/export"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+x.token)
	if err := req.Write(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(exportClient{c}), req)
	if err != nil {
		t.Fatalf("no answer to the export: %v", err)
	}
	return resp
}

func onBothPaths(t *testing.T, test func(t *testing.T, x *exportAPI)) {
	t.Run("node", func(t *testing.T) { test(t, directAPI(t)) })
	t.Run("relay", func(t *testing.T) { test(t, relayAPI(t)) })
}

// While exports are in progress, dens come and go. Each export has the full log of its start.
func TestExportsDuringOtherCalls(t *testing.T) {
	onBothPaths(t, func(t *testing.T, x *exportAPI) {
		id := x.create(t)
		x.fill(id)
		want := x.want(t, id)

		answers := make([]*http.Response, 6)
		for i := range answers {
			answers[i] = x.export(t, id, "")
			if answers[i].StatusCode != 200 {
				t.Fatalf("export %d = %d", i+1, answers[i].StatusCode)
			}
			other := x.create(t)
			if code := x.call(t, "DELETE", "/api/v1/dens/"+other, nil, nil); code != 204 {
				t.Fatalf("delete of a den = %d, want 204", code)
			}
		}
		if n := int(x.exports.Load()); n != len(answers) {
			t.Fatalf("%d exports are in progress, want %d: the log is too small for this test", n, len(answers))
		}
		var wg sync.WaitGroup
		for i, resp := range answers {
			wg.Go(func() {
				got, err := io.ReadAll(resp.Body)
				if err != nil || string(got) != want {
					t.Errorf("export %d: %d bytes, want %d, err %v", i+1, len(got), len(want), err)
				}
			})
		}
		wg.Wait()
	})
}

// An export whose entries go before it reads them ends with a cut connection, never as a complete file.
func TestExportCutByADeleteOfTheLog(t *testing.T) {
	onBothPaths(t, func(t *testing.T, x *exportAPI) {
		id := x.create(t)
		x.fill(id)
		var b model.Den
		if code := x.call(t, "GET", "/api/v1/dens/"+id, nil, &b); code != 200 {
			t.Fatalf("den = %d", code)
		}
		resp := x.export(t, id, "")
		if resp.StatusCode != 200 {
			t.Fatalf("export = %d", resp.StatusCode)
		}
		if code := x.call(t, "POST", "/api/v1/dens/"+id+"/activity/delete", model.ActivityDeleteRequest{Confirm: b.Name}, nil); code != 200 {
			t.Fatalf("delete of the log = %d", code)
		}
		if got, err := io.ReadAll(resp.Body); err == nil {
			t.Fatalf("the cut export looks complete (%d bytes)", len(got))
		}
	})
}

// An error before the first byte is a normal API error, not a file.
func TestExportErrorBeforeTheFirstByte(t *testing.T) {
	onBothPaths(t, func(t *testing.T, x *exportAPI) {
		id := x.create(t)
		x.a.r.Activity().Flush()
		runner.DamageLog(t, x.a.r, id)
		for _, format := range []string{"jsonl", "csv"} {
			resp := x.export(t, id, "?format="+format)
			var body model.ErrorBody
			err := json.NewDecoder(resp.Body).Decode(&body)
			if resp.StatusCode != 500 || err != nil || !strings.Contains(body.Error.Message, "activity entry 1") {
				t.Errorf("%s: %d %+v, %v", format, resp.StatusCode, body, err)
			}
			if cd := resp.Header.Get("Content-Disposition"); cd != "" || resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("%s: the error has the headers of a file: %v", format, resp.Header)
			}
		}
	})
}
