package launch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
)

// attached starts a real Knoll server without the window endpoints, as `knoll serve` of this and of each older
// version is, and attaches to it.
func attached(t *testing.T) (*server.Server, *Hub) {
	t.Helper()
	home, err := os.MkdirTemp("", "knoll-front-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home) // never the agents of the user who runs the test
	t.Setenv("USERPROFILE", home)
	cfg := server.Defaults(home)
	cfg.Listen, cfg.NodeName, cfg.NoRunner = "127.0.0.1:0", "studio", true
	cfg.Relay.SecretsStore = "file:plain" // never a real keychain
	srv, err := server.Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	running, err := Attach(context.Background(), home, strings.TrimPrefix(srv.LocalURL(), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return srv, running
}

// fakeWindows fills every field of WindowHandlers with a handler that answers the name of the field, and counts the calls.
func fakeWindows() (WindowHandlers, *atomic.Int32) {
	var windows WindowHandlers
	calls := new(atomic.Int32)
	v := reflect.ValueOf(&windows).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Name
		v.Field(i).Set(reflect.ValueOf(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			io.WriteString(w, name)
		})))
	}
	return windows, calls
}

// frontOf starts a front that ends with the test, or with the returned function.
func frontOf(t *testing.T, running *Hub, windows WindowHandlers) (*Hub, context.CancelFunc) {
	t.Helper()
	ctx, quit := context.WithCancel(context.Background())
	t.Cleanup(quit)
	front, err := ServeFront(ctx, running, windows)
	if err != nil {
		t.Fatal(err)
	}
	return front, quit
}

// call sends a request with these headers. "Host" sets the host of the request.
func call(t *testing.T, method, url string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	req.Host = headers["Host"]
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func TestFrontServesEveryWindowRoute(t *testing.T) {
	_, running := attached(t)
	windows, calls := fakeWindows()
	front, _ := frontOf(t, running, windows)
	token := running.Token()
	_, _, refusal := call(t, "GET", running.Base()+"/api/v1/settings", nil)

	served := map[string]bool{}
	for pattern := range windows.Routes() {
		method, path, _ := strings.Cut(pattern, " ")

		// The reason for the front: the running server does not have the endpoint.
		if code, _, body := call(t, method, running.Base()+path, bearer(token)); code != http.StatusNotFound || !strings.Contains(body, "no such endpoint") {
			t.Errorf("%s on the running server = %d %s", pattern, code, body)
		}

		refused := []struct {
			name, query string
			headers     map[string]string
		}{
			{"no token", "", nil},
			{"wrong token", "", bearer("wrong")},
			{"empty token", "", bearer("")},
			{"token only in the query", "?token=" + token, nil},
			{"token only in the query of a WebSocket request", "?token=" + token, map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
		}
		for _, c := range refused {
			if code, _, body := call(t, method, front.Base()+path+c.query, c.headers); code != http.StatusUnauthorized || body != refusal {
				t.Errorf("%s with %s = %d %s, want 401 %s", pattern, c.name, code, body, refusal)
			}
		}
		if n := calls.Swap(0); n != 0 {
			t.Errorf("%s ran %d times without the token", pattern, n)
		}

		code, _, body := call(t, method, front.Base()+path, bearer(token))
		if n := calls.Swap(0); code != http.StatusOK || n != 1 {
			t.Errorf("%s with the token = %d %s, %d calls", pattern, code, body, n)
		}
		served[body] = true
	}
	fields := reflect.TypeFor[WindowHandlers]()
	for i := range fields.NumField() {
		if name := fields.Field(i).Name; !served[name] {
			t.Errorf("the handler %s has no route", name)
		}
	}
}

func TestFrontPassesTheRestToTheRunningServer(t *testing.T) {
	_, running := attached(t)
	windows, calls := fakeWindows()
	front, _ := frontOf(t, running, windows)
	token := running.Token()
	addr := strings.TrimPrefix(front.Base(), "http://")

	s, err := front.Settings(context.Background())
	if err != nil || s.NodeName != "studio" {
		t.Fatalf("settings = %+v %v", s, err)
	}
	// The front adds no token.
	if code, _, body := call(t, "GET", front.Base()+"/api/v1/settings", nil); code != http.StatusUnauthorized {
		t.Errorf("settings without a token = %d %s", code, body)
	}
	for _, c := range [][2]string{{"GET", "/api/v1/desktop/unknown"}, {"DELETE", "/api/v1/desktop/cli"}} {
		if code, _, body := call(t, c[0], front.Base()+c[1], bearer(token)); code != http.StatusNotFound || !strings.Contains(body, "no such endpoint") {
			t.Errorf("%s %s = %d %s", c[0], c[1], code, body)
		}
	}

	// The UI page. A test binary without a built UI answers 503 for it.
	want, _, page := call(t, "GET", running.Base()+"/", nil)
	code, hdr, body := call(t, "GET", front.Base()+"/", nil)
	if code != want || body != page {
		t.Errorf("UI page = %d, want the answer %d of the running server", code, want)
	}
	if csp := hdr.Get("Content-Security-Policy"); code == http.StatusOK && !strings.Contains(csp, "ws://"+addr+" ") {
		t.Errorf("the CSP does not permit WebSockets to the front: %s", csp)
	}

	// Settings opens the license files in the browser, at the address of the window.
	_, _, license := call(t, "GET", running.Base()+"/licenses/LICENSE", nil)
	if code, _, body := call(t, "GET", front.Base()+"/licenses/LICENSE", nil); code != http.StatusOK || body != license {
		t.Errorf("license = %d", code)
	}

	// The running server owns the port links and outlives the front, so they name the server.
	req, err := http.NewRequest("POST", front.Base()+"/api/v1/port-urls", strings.NewReader(`{"node":"me:team:node","den":"dev","port":3000}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var link model.PortURL
	if err := json.NewDecoder(resp.Body).Decode(&link); err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(running.Base(), "http://"))
	if !strings.HasPrefix(link.URL, running.Base()+"/p/") || !strings.HasSuffix(link.BrowserURL, ".localhost:"+port+"/") {
		t.Errorf("port link = %+v, want the address %s", link, running.Base())
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("a window handler ran %d times", n)
	}
}

func TestFrontRefusesOtherHosts(t *testing.T) {
	var passed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed.Add(1) }))
	defer upstream.Close()
	windows, calls := fakeWindows()
	front, _ := frontOf(t, NewHub(upstream.URL, "good"), windows)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(front.Base(), "http://"))

	for _, host := range []string{"p3000-abc.localhost:" + port, "localhost:" + port, "127.0.0.1", "relay.example.com"} {
		for _, path := range []string{"/", "/p/abc/", "/api/v1/settings", "/api/v1/desktop/clipboard"} {
			h := bearer("good")
			h["Host"] = host
			if code, _, body := call(t, "GET", front.Base()+path, h); code != http.StatusMisdirectedRequest {
				t.Errorf("%s on the host %s = %d %s, want 421", path, host, code, body)
			}
		}
	}
	if passed.Load() != 0 || calls.Load() != 0 {
		t.Errorf("%d requests went to the running server and %d to a window handler", passed.Load(), calls.Load())
	}
	if code, _, _ := call(t, "GET", front.Base()+"/", nil); code != http.StatusOK || passed.Load() != 1 {
		t.Errorf("the own host = %d, %d requests passed", code, passed.Load())
	}
}

// The running server of this test tells what it got: the server of a node without a runtime has no WebSocket.
func TestFrontPassesWebSocketsAndEndsWithTheApp(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		c, err := websocket.Accept(w, r, nil) // refuses an Origin that is not the Host
		if err != nil {
			return
		}
		defer c.CloseNow()
		var forwarded []string
		for k := range r.Header {
			if strings.Contains(k, "Forwarded") {
				forwarded = append(forwarded, k)
			}
		}
		ctx := context.Background()
		c.Write(ctx, websocket.MessageText, fmt.Appendf(nil, "%s %s auth=%q forwarded=%q", r.Host, r.RequestURI, r.Header.Get("Authorization"), forwarded))
		for {
			typ, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			c.Write(ctx, typ, b)
		}
	}))
	defer upstream.Close()
	windows, _ := fakeWindows()
	front, quit := frontOf(t, NewHub(upstream.URL, "good"), windows)
	addr := strings.TrimPrefix(front.Base(), "http://")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	const path = "/api/v1/nodes/n1/api/v1/dens/d1/vnc?token=good&x=a;b"
	c, _, err := websocket.Dial(ctx, "ws://"+addr+path, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {front.Base()}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_, got, err := c.Read(ctx)
	if want := addr + " " + path + ` auth="" forwarded=[]`; err != nil || string(got) != want {
		t.Fatalf("the running server got %s %v, want %s", got, err, want)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("RFB")); err != nil {
		t.Fatal(err)
	}
	if typ, got, err := c.Read(ctx); err != nil || typ != websocket.MessageBinary || string(got) != "RFB" {
		t.Fatalf("echo = %v %q %v", typ, got, err)
	}

	quit()
	if _, _, err := c.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("the WebSocket did not end with the app: %v", err)
	}
	for {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			break
		}
		conn.Close()
		if ctx.Err() != nil {
			t.Fatal("the front still listens after the end of the app")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _, _ := call(t, "GET", upstream.URL+"/healthz", nil); code != http.StatusOK {
		t.Fatalf("the running server = %d after the end of the app", code)
	}
}

func TestFrontPassesAStreamAtOnce(t *testing.T) {
	next := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "one\n")
		w.(http.Flusher).Flush()
		select {
		case <-next:
			io.WriteString(w, "two\n")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	windows, _ := fakeWindows()
	front, _ := frontOf(t, NewHub(upstream.URL, "good"), windows)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", front.Base()+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || line != "one\n" {
		t.Fatalf("first line = %q %v", line, err)
	}
	close(next)
	if line, err := r.ReadString('\n'); err != nil || line != "two\n" {
		t.Fatalf("second line = %q %v", line, err)
	}
}

func TestFrontOfAStoppedServer(t *testing.T) {
	srv, running := attached(t)
	windows, _ := fakeWindows()
	front, _ := frontOf(t, running, windows)
	if _, err := front.Settings(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := front.Settings(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway || apiErr.Code != model.ErrUnavailable || apiErr.Message == "" {
		t.Fatalf("settings of a stopped server: %v", err)
	}

	page := map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"}
	code, hdr, body := call(t, "GET", front.Base()+"/?shell=desktop&os=darwin", page)
	if code != http.StatusBadGateway || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") ||
		!strings.Contains(body, "The Knoll server does not answer. This page tries again.") {
		t.Errorf("page load = %d %s %s", code, hdr.Get("Content-Type"), body)
	}
	// Not a page load: JSON.
	for _, c := range []struct {
		method  string
		headers map[string]string
	}{{"POST", page}, {"GET", nil}, {"GET", map[string]string{"Accept": "application/json"}}} {
		code, hdr, body := call(t, c.method, front.Base()+"/api/v1/settings", c.headers)
		if code != http.StatusBadGateway || hdr.Get("Content-Type") != "application/json" || !strings.Contains(body, model.ErrUnavailable) {
			t.Errorf("%s with %v = %d %s", c.method, c.headers, code, body)
		}
	}
}

func TestFrontPort(t *testing.T) {
	// On macOS, a listener on 127.0.0.1 can hide one on all interfaces.
	for _, bind := range []string{"127.0.0.1", "0.0.0.0"} {
		t.Run(bind, func(t *testing.T) { testFrontPort(t, bind) })
	}
}

func testFrontPort(t *testing.T, bind string) {
	windows, _ := fakeWindows()
	// Another program can take the port between the two parts. Then the test tries another port.
	for range 5 {
		ln, err := net.Listen("tcp", bind+":0")
		if err != nil {
			t.Fatal(err)
		}
		next := ln.Addr().(*net.TCPAddr).Port
		running := NewHub("http://127.0.0.1:"+strconv.Itoa(next-1), "good")

		front, _ := frontOf(t, running, windows)
		if u, err := url.Parse(front.Base()); err != nil || u.Hostname() != "127.0.0.1" || u.Port() == strconv.Itoa(next) {
			t.Fatalf("front = %s while another program has the port %d", front.Base(), next)
		}

		ln.Close()
		front, _ = frontOf(t, running, windows)
		if front.Base() == "http://127.0.0.1:"+strconv.Itoa(next) {
			return
		}
	}
	t.Fatal("the front does not use the port after the port of the running server")
}

// No port comes after the last one.
func TestFrontPortAfterTheLastOne(t *testing.T) {
	windows, _ := fakeWindows()
	front, _ := frontOf(t, NewHub("http://127.0.0.1:65535", "good"), windows)
	if !strings.HasPrefix(front.Base(), "http://127.0.0.1:") {
		t.Fatalf("front = %s", front.Base())
	}
}
