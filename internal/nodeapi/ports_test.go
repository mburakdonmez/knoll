package nodeapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// fakePorts is a runner with ports served by local TCP and UDP listeners.
type fakePorts struct {
	mu         sync.Mutex
	ports      map[int]*model.Port
	udpPorts   map[int]*model.Port
	apps       map[int]string // port -> local address of the app
	udpApps    map[int]string // UDP port -> local UDP address of the app
	conns      map[*fakeConn]int
	flows      map[*fakeFlow]int
	noUDPRelay bool
	lastIdle   time.Duration
}

type fakeConn struct {
	*net.TCPConn
	done   chan struct{}
	once   sync.Once
	reason string
	f      *fakePorts
}

func (c *fakeConn) Done() <-chan struct{} { return c.done }
func (c *fakeConn) Reason() string        { return c.reason }
func (c *fakeConn) Close() error          { c.shut(""); return nil }

func (c *fakeConn) shut(reason string) {
	c.once.Do(func() {
		c.reason = reason
		c.f.mu.Lock()
		delete(c.f.conns, c)
		c.f.mu.Unlock()
		c.TCPConn.Close()
		close(c.done)
	})
}

func newFakePorts() *fakePorts {
	return &fakePorts{ports: map[int]*model.Port{}, udpPorts: map[int]*model.Port{}, apps: map[int]string{}, udpApps: map[int]string{},
		conns: map[*fakeConn]int{}, flows: map[*fakeFlow]int{}}
}

// fakeFlow is a UDP flow of fakePorts: a connected UDP socket.
type fakeFlow struct {
	*net.UDPConn
	done   chan struct{}
	once   sync.Once
	reason string
	f      *fakePorts
}

func (c *fakeFlow) Done() <-chan struct{} { return c.done }
func (c *fakeFlow) Reason() string        { return c.reason }
func (c *fakeFlow) Close() error          { c.shut(""); return nil }

func (c *fakeFlow) ReadDatagram(p []byte) (int, error) { return c.Read(p) }
func (c *fakeFlow) WriteDatagram(p []byte) error {
	_, err := c.Write(p)
	return err
}

func (c *fakeFlow) shut(reason string) {
	c.once.Do(func() {
		c.reason = reason
		c.f.mu.Lock()
		delete(c.f.flows, c)
		c.f.mu.Unlock()
		c.UDPConn.Close()
		close(c.done)
	})
}

func (f *fakePorts) OpenUDP(ctx context.Context, id string, port int, idle time.Duration) (runner.UDPConn, error) {
	if err := f.CheckPort(ctx, id, port, model.PortProtocolUDP, runner.PortUDP); err != nil {
		return nil, err
	}
	f.mu.Lock()
	addr, noRelay := f.udpApps[port], f.noUDPRelay
	f.lastIdle = idle
	f.mu.Unlock()
	if noRelay {
		return nil, &runner.Error{Code: model.ErrConflict, Detail: model.DetailNoUDPRelay, Message: "den b has no perl or python3: UDP needs one of them"}
	}
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	uc, err := net.DialUDP("udp", nil, ua)
	if err != nil {
		return nil, err
	}
	c := &fakeFlow{UDPConn: uc, done: make(chan struct{}), f: f}
	f.mu.Lock()
	f.flows[c] = port
	f.mu.Unlock()
	return c, nil
}

// shutFlows closes every flow with reason, as a stop of the den does.
func (f *fakePorts) shutFlows(reason string) {
	f.mu.Lock()
	var all []*fakeFlow
	for c := range f.flows {
		all = append(all, c)
	}
	f.mu.Unlock()
	for _, c := range all {
		c.shut(reason)
	}
}

func (f *fakePorts) Ports(context.Context, string) ([]model.Port, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []model.Port{}
	for _, p := range f.ports {
		out = append(out, *p)
	}
	return out, nil
}

func (f *fakePorts) SetPort(_ context.Context, _ string, port int, proto string, req model.PortRequest, by string) (model.Port, error) {
	f.mu.Lock()
	table := f.ports
	if proto == model.PortProtocolUDP {
		table = f.udpPorts
	}
	p := table[port]
	if p == nil {
		p = &model.Port{Port: port, Protocol: proto, Enabled: true, CreatedBy: by}
		table[port] = p
	}
	if req.HTTP != nil {
		p.HTTP = *req.HTTP
	}
	if req.Enabled != nil {
		p.Enabled = *req.Enabled
	}
	var cut []interface{ shut(string) }
	if proto == model.PortProtocolUDP {
		for c, cp := range f.flows {
			if cp == port && !p.Enabled {
				cut = append(cut, c)
			}
		}
	} else {
		for c, cp := range f.conns {
			if cp == port && !p.Enabled {
				cut = append(cut, c)
			}
		}
	}
	out := *p
	f.mu.Unlock()
	for _, c := range cut {
		c.shut(runner.ReasonDisabled)
	}
	return out, nil
}

func (f *fakePorts) DeletePort(context.Context, string, int, string) error { return nil }

func (f *fakePorts) Listening(_ context.Context, _ string, all bool) ([]model.ListeningPort, error) {
	out := []model.ListeningPort{{Port: 8000, Protocol: "tcp", Address: "0.0.0.0", Process: "python3"}}
	if all {
		out = append(out, model.ListeningPort{Port: 53, Protocol: "udp", Address: "0.0.0.0", Process: "dnsmasq"})
	}
	return out, nil
}

func (f *fakePorts) CheckPort(_ context.Context, _ string, port int, proto, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.ports[port]
	if proto == model.PortProtocolUDP {
		p = f.udpPorts[port]
	}
	if p == nil || !p.Enabled {
		return &runner.Error{Code: model.ErrConflict, Message: fmt.Sprintf("port %d is not enabled", port)}
	}
	if kind == runner.PortHTTP && !p.HTTP {
		return &runner.Error{Code: model.ErrConflict, Message: fmt.Sprintf("port %d is not marked HTTP", port)}
	}
	return nil
}

func (f *fakePorts) OpenPort(ctx context.Context, id string, port int, kind string, idle time.Duration) (runner.PortConn, error) {
	if err := f.CheckPort(ctx, id, port, model.PortProtocolTCP, kind); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.lastIdle = idle
	addr, ok := f.apps[port]
	f.mu.Unlock()
	if !ok {
		return nil, &runner.Error{Code: model.ErrUnavailable, Message: fmt.Sprintf("nothing listens on port %d", port)}
	}
	var d net.Dialer
	nc, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &fakeConn{TCPConn: nc.(*net.TCPConn), done: make(chan struct{}), f: f}
	f.mu.Lock()
	f.conns[c] = port
	f.mu.Unlock()
	return c, nil
}

func (f *fakePorts) open() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

// echoApp echoes each connection and half-closes after the client's EOF.
func echoApp(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
				c.(*net.TCPConn).CloseWrite()
			}()
		}
	}()
	return ln.Addr().String()
}

func portsServer(t *testing.T, f *fakePorts) *httptest.Server {
	t.Helper()
	a := &api{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	newPorts(f, a.fail).mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// tunnelRoundTrip sends data through a tunnel, half-closes and returns what came back.
func tunnelRoundTrip(ctx context.Context, url string, data []byte) ([]byte, error) {
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	defer c.CloseNow()
	c.SetReadLimit(-1)
	werr := make(chan error, 1)
	go func() {
		for rest := data; len(rest) > 0; {
			n := min(len(rest), 64<<10)
			if err := c.Write(ctx, websocket.MessageBinary, rest[:n]); err != nil {
				werr <- err
				return
			}
			rest = rest[n:]
		}
		werr <- c.Write(ctx, websocket.MessageText, []byte(`{"type":"eof"}`))
	}()
	var got bytes.Buffer
	for {
		typ, msg, err := c.Read(ctx)
		if err != nil {
			return got.Bytes(), err
		}
		if typ == websocket.MessageText {
			if string(msg) != `{"type":"eof"}` {
				return got.Bytes(), fmt.Errorf("text frame %q", msg)
			}
			break
		}
		got.Write(msg)
	}
	if err := <-werr; err != nil {
		return got.Bytes(), err
	}
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		return got.Bytes(), fmt.Errorf("close: %v", err)
	}
	return got.Bytes(), nil
}

func TestTunnelByteExactAndConcurrent(t *testing.T) {
	f := newFakePorts()
	f.apps[5432] = echoApp(t)
	srv := portsServer(t, f)
	ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/dens/0123456789ab/ports/5432/tunnel"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	if _, err := tunnelRoundTrip(ctx, ws, []byte("x")); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("tunnel to a port that is not enabled: %v", err)
	}
	f.SetPort(ctx, "", 5432, "tcp", model.PortRequest{}, "local")

	big := make([]byte, 64<<20)
	rand.Read(big)
	start := time.Now()
	got, err := tunnelRoundTrip(ctx, ws, big)
	if err != nil || sha256.Sum256(got) != sha256.Sum256(big) {
		t.Fatalf("64 MiB echo: %d bytes, %v", len(got), err)
	}
	t.Logf("64 MiB echo through the node tunnel in %s", time.Since(start))

	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data := make([]byte, 256<<10+i)
			rand.Read(data)
			got, err := tunnelRoundTrip(ctx, ws, data)
			if err == nil && !bytes.Equal(got, data) {
				err = fmt.Errorf("conn %d: %d bytes differ", i, len(got))
			}
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	waitOpen(t, f, 0)
}

func waitOpen(t *testing.T, f *fakePorts, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for f.open() != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d open connections, want %d", f.open(), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTunnelDisableClosesConnection(t *testing.T) {
	f := newFakePorts()
	f.apps[6379] = echoApp(t)
	f.SetPort(context.Background(), "", 6379, "tcp", model.PortRequest{}, "local")
	srv := portsServer(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tunnel := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/dens/0123456789ab/ports/6379/tunnel"
	if _, _, err := websocket.Dial(ctx, tunnel+"?idle=0", nil); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("idle=0: %v", err)
	}
	c, _, err := websocket.Dial(ctx, tunnel+"?idle=45", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	c.Write(ctx, websocket.MessageBinary, []byte("ping"))
	if _, msg, err := c.Read(ctx); err != nil || string(msg) != "ping" {
		t.Fatalf("echo %q %v", msg, err)
	}
	waitOpen(t, f, 1)
	f.mu.Lock()
	idle := f.lastIdle
	f.mu.Unlock()
	if idle != 45*time.Second {
		t.Fatalf("idle = %v, want 45s", idle)
	}
	f.SetPort(ctx, "", 6379, "tcp", model.PortRequest{Enabled: new(false)}, "local")
	_, _, err = c.Read(ctx)
	if code := websocket.CloseStatus(err); code != closePortDisabled {
		t.Fatalf("after disable: %v (code %d), want %d", err, code, closePortDisabled)
	}
	waitOpen(t, f, 0)
	if _, _, err := websocket.Dial(ctx, tunnel, nil); err == nil {
		t.Fatal("a disabled port still accepts tunnels")
	}
}

func TestPortHTTPProxy(t *testing.T) {
	app := http.NewServeMux()
	app.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, msg, err := c.Read(r.Context())
			if err != nil {
				return
			}
			c.Write(r.Context(), typ, append([]byte("echo:"), msg...))
		}
	})
	app.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "1"})
		json.NewEncoder(w).Encode(map[string]string{
			"host": r.Host, "uri": r.RequestURI, "prefix": r.Header.Get("X-Forwarded-Prefix"),
			"cookie": r.Header.Get("Cookie"), "knoll": r.Header.Get("X-Knoll-User"),
		})
	})
	appSrv := httptest.NewServer(app)
	t.Cleanup(appSrv.Close)
	f := newFakePorts()
	f.apps[3000] = strings.TrimPrefix(appSrv.URL, "http://")
	srv := portsServer(t, f)
	base := srv.URL + "/api/v1/dens/0123456789ab/ports/3000/http"
	ctx := context.Background()

	get := func(path string) (*http.Response, map[string]string) {
		t.Helper()
		r, _ := http.NewRequest("GET", base+path, nil)
		r.Header.Set("Cookie", "sid=7")
		r.Header.Set("X-Forwarded-Prefix", "/p/tok")
		r.Header.Set("X-Knoll-User", "u1")
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]string
		json.NewDecoder(resp.Body).Decode(&m)
		return resp, m
	}
	if resp, _ := get("/"); resp.StatusCode != 409 {
		t.Fatalf("not enabled: %d", resp.StatusCode)
	}
	f.SetPort(ctx, "", 3000, "tcp", model.PortRequest{}, "local")
	if resp, _ := get("/"); resp.StatusCode != 409 {
		t.Fatalf("not HTTP: %d", resp.StatusCode)
	}
	f.SetPort(ctx, "", 3000, "tcp", model.PortRequest{HTTP: new(true)}, "local")
	resp, m := get("/a/b%2Fc?x=1")
	if resp.StatusCode != 200 || m["host"] != "localhost:3000" || m["uri"] != "/a/b%2Fc?x=1" || m["prefix"] != "/p/tok" ||
		m["cookie"] != "sid=7" || m["knoll"] != "" || resp.Header.Get("Set-Cookie") == "" {
		t.Fatalf("app saw %d %v (headers %v)", resp.StatusCode, m, resp.Header)
	}
	resp, _ = get("")
	if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != "http/" {
		t.Fatalf("no slash: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// WebSockets inside the app pass through the proxy.
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(wctx, "ws"+strings.TrimPrefix(base, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "bb", strings.Repeat("c", 20000)} {
		c.Write(wctx, websocket.MessageText, []byte(s))
		if _, msg, err := c.Read(wctx); err != nil || string(msg) != "echo:"+s {
			t.Fatalf("ws echo %d bytes: %v", len(msg), err)
		}
	}
	// Disabling HTTP cuts the open app WebSocket too.
	f.SetPort(ctx, "", 3000, "tcp", model.PortRequest{Enabled: new(false)}, "local")
	if _, _, err := c.Read(wctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("app websocket after disable: %v", err)
	}
	// Nothing listening: 503 from the dial.
	delete(f.apps, 3000)
	f.SetPort(ctx, "", 3000, "tcp", model.PortRequest{Enabled: new(true)}, "local")
	if resp, _ := get("/"); resp.StatusCode != 503 {
		t.Fatalf("nothing listening: %d", resp.StatusCode)
	}
}

func TestPortEndpoints(t *testing.T) {
	f := newFakePorts()
	srv := portsServer(t, f)
	do := func(method, path, body string) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(method, srv.URL+"/api/v1/dens/0123456789ab"+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := do("PUT", "/ports/8000", `{"http":true}`); code != 200 || !strings.Contains(body, `"created_by":"local"`) || !strings.Contains(body, `"http":true`) {
		t.Fatalf("put = %d %s", code, body)
	}
	for _, bad := range []string{"/ports/0", "/ports/65536", "/ports/x"} {
		if code, _ := do("PUT", bad, `{}`); code != 400 {
			t.Errorf("PUT %s = %d", bad, code)
		}
	}
	if code, body := do("GET", "/ports", ""); code != 200 || !strings.Contains(body, `"port":8000`) {
		t.Fatalf("list = %d %s", code, body)
	}
	if code, body := do("GET", "/listening", ""); code != 200 || !strings.Contains(body, `"process":"python3"`) {
		t.Fatalf("listening = %d %s", code, body)
	}
	if code, _ := do("DELETE", "/ports/8000", ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := do("POST", "/ports/8000/tunnel", ""); code != 405 {
		t.Fatalf("POST tunnel = %d", code)
	}
}

// echoUDP echoes each datagram to its sender.
func echoUDP(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 65536)
		for {
			n, src, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(buf[:n], src)
		}
	}()
	return pc.LocalAddr().String()
}

func TestUDPFlowEndpoint(t *testing.T) {
	f := newFakePorts()
	f.udpApps[5353] = echoUDP(t)
	srv := portsServer(t, f)
	base := srv.URL + "/api/v1/dens/0123456789ab/ports/5353"
	wsURL := "ws" + strings.TrimPrefix(base, "http") + "/udp"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	status := func(url string) (int, string) {
		t.Helper()
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := status(base + "/udp"); code != http.StatusConflict {
		t.Fatalf("flow before enable = %d %s", code, body)
	}
	r, _ := http.NewRequest(http.MethodPut, base+"?protocol=udp", strings.NewReader(`{}`))
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"protocol":"udp"`) || f.ports[5353] != nil {
		t.Fatalf("enable udp = %d %s", resp.StatusCode, body)
	}
	if code, _ := status(base + "/udp?idle=0"); code != http.StatusBadRequest {
		t.Fatalf("idle=0 = %d", code)
	}

	open := func() *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, wsURL+"?idle=30", nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := open()
	if f.lastIdle != 30*time.Second {
		t.Fatalf("idle = %v", f.lastIdle)
	}
	// One message is one datagram: sizes stay apart, also back to back.
	sizes := []int{1, 0, 1400, 3, 9000}
	for _, n := range sizes {
		msg := bytes.Repeat([]byte{byte(n)}, n)
		if err := c.Write(ctx, websocket.MessageBinary, msg); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range sizes {
		typ, got, err := c.Read(ctx)
		if err != nil || typ != websocket.MessageBinary || !bytes.Equal(got, bytes.Repeat([]byte{byte(n)}, n)) {
			t.Fatalf("datagram of %d: %v %d bytes %v", n, typ, len(got), err)
		}
	}
	// Disable closes the flow with 4001.
	if _, err := f.SetPort(ctx, "", 5353, model.PortProtocolUDP, model.PortRequest{Enabled: new(false)}, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != closePortDisabled {
		t.Fatalf("after disable: %v", err)
	}
	f.SetPort(ctx, "", 5353, model.PortProtocolUDP, model.PortRequest{Enabled: new(true)}, "")
	c = open()
	f.shutFlows(runner.ReasonStopped)
	if _, _, err := c.Read(ctx); websocket.CloseStatus(err) != closePortStopped {
		t.Fatalf("after stop: %v", err)
	}
	// An image without perl and python3 answers 409 no_udp_relay before the upgrade.
	f.mu.Lock()
	f.noUDPRelay = true
	f.mu.Unlock()
	if code, body := status(base + "/udp"); code != http.StatusConflict || !strings.Contains(body, `"detail":"no_udp_relay"`) {
		t.Fatalf("no relay = %d %s", code, body)
	}
}
