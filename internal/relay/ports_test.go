package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
)

// portRoutes are the port endpoints of the fake node. The HTTP proxy
// answers with what the app would see; tunnels echo.
func (f *fakeNode) portRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/dens/{id}/ports", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]model.Port{{Port: 8000, Protocol: "tcp", Enabled: true}})
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/listening", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]model.ListeningPort{{Port: 8000, Protocol: "tcp", Address: "0.0.0.0"}})
	})
	mux.HandleFunc("PUT /api/v1/dens/{id}/ports/{port}", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(model.Port{Port: 8000, Protocol: "tcp", Enabled: true, CreatedBy: r.Header.Get("X-Knoll-User")})
	})
	mux.HandleFunc("DELETE /api/v1/dens/{id}/ports/{port}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	echoWS := func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(-1)
		for {
			typ, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if c.Write(r.Context(), typ, data) != nil {
				return
			}
		}
	}
	mux.HandleFunc("GET /api/v1/dens/{id}/ports/{port}/tunnel", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		app := f.app
		f.tunnels = append(f.tunnels, r.URL.RequestURI()+" user="+r.Header.Get("X-Knoll-User"))
		f.mu.Unlock()
		if app == "" {
			echoWS(w, r)
			return
		}
		pipeToApp(w, r, app)
	})
	mux.HandleFunc("GET /api/v1/dens/{id}/ports/{port}/udp", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.tunnels = append(f.tunnels, r.URL.RequestURI()+" user="+r.Header.Get("X-Knoll-User"))
		f.mu.Unlock()
		echoWS(w, r)
	})
	mux.HandleFunc("/api/v1/dens/{id}/ports/{port}/http/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			echoWS(w, r)
			return
		}
		fmt.Fprintf(w, "%s %s?%s|cookie=%s|auth=%s|prefix=%s|user=%s", r.Method, r.URL.Path, r.URL.RawQuery,
			r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("X-Forwarded-Prefix"), r.Header.Get("X-Knoll-User"))
	})
}

func TestPortPermissionsThroughRelay(t *testing.T) {
	p := newPermTeam(t, Config{})
	ob, mb := p.ownerDen, p.memBurr
	b := func(id, sub string) string { return "/api/v1/nodes/n1/api/v1/dens/" + id + "/" + sub }
	who := map[string]model.Session{"owner": p.owner, "mem": p.mem, "viewer": p.viewer}
	all := []string{"owner", "mem", "viewer"}
	rows := []struct {
		method, path string
		ok           []string
	}{
		{"GET", b(ob, "ports"), all},
		{"GET", b(ob, "listening"), all},
		{"PUT", b(ob, "ports/8000"), []string{"owner"}},
		{"DELETE", b(ob, "ports/8000"), []string{"owner"}},
		{"GET", b(ob, "ports/8000/http/"), []string{"owner"}},
		{"POST", b(ob, "ports/8000/http/x"), []string{"owner"}},
		{"PUT", b(mb, "ports/8000"), []string{"owner", "mem"}},
		{"GET", b(mb, "ports/8000/http/"), []string{"owner", "mem"}},
	}
	for _, r := range rows {
		for _, name := range all {
			var eb model.ErrorBody
			code := p.tr.do(req{method: r.method, path: r.path, token: who[name].Token, in: map[string]any{}}, &eb)
			want := 403
			for _, ok := range r.ok {
				if ok == name {
					want = 0
				}
			}
			if want == 403 && (code != 403 || eb.Error.Code != model.ErrForbidden) || want == 0 && code >= 300 {
				t.Errorf("%s %s by %s = %d %s", r.method, r.path, name, code, eb.Error.Code)
			}
		}
	}
	// The tunnel: a member without use gets 403 before the upgrade.
	for name, wantOK := range map[string]bool{"owner": true, "mem": false, "viewer": false} {
		c, nc, err := dialWS(p.tr, b(ob, "ports/8000/tunnel"), who[name].Token, nil)
		if (err == nil) != wantOK {
			t.Fatalf("tunnel by %s: err %v", name, err)
		}
		if err != nil {
			if !strings.Contains(err.Error(), "403") {
				t.Errorf("tunnel by %s: %v, want 403", name, err)
			}
			continue
		}
		c.SetReadLimit(-1)
		data := bytes.Repeat([]byte("knoll"), 50000)
		go nc.Write(data)
		got := make([]byte, len(data))
		if _, err := io.ReadFull(nc, got); err != nil || !bytes.Equal(got, data) {
			t.Fatalf("tunnel echo by %s: %v", name, err)
		}
		c.CloseNow()
	}
	// A port URL needs use as well.
	in := model.PortURLRequest{Node: "n1", Den: ob, Port: 8000}
	p.tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/port-urls", token: p.mem.Token, in: in})
	p.tr.want(404, model.ErrNotFound, req{method: "POST", path: "/api/v1/port-urls", token: p.owner.Token, in: model.PortURLRequest{Node: "nope", Den: ob, Port: 8000}})
	p.tr.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/port-urls", token: p.owner.Token, in: model.PortURLRequest{Node: "n1", Den: ob}})

	// allow forward without use: the tunnel and port writes work, /http and port URLs do not.
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "user:" + p.mem.User.ID, Resource: "dens:*", Actions: []string{"forward"}, Effect: "allow"}})
	c, _, err := dialWS(p.tr, b(ob, "ports/8000/tunnel"), p.mem.Token, nil)
	if err != nil {
		t.Fatalf("tunnel with allow forward: %v", err)
	}
	c.CloseNow()
	p.tr.want(200, "", req{method: "PUT", path: b(ob, "ports/8000"), token: p.mem.Token, in: map[string]any{}})
	p.tr.want(403, model.ErrForbidden, req{method: "GET", path: b(ob, "ports/8000/http/"), token: p.mem.Token})
	p.tr.want(403, model.ErrForbidden, req{method: "POST", path: "/api/v1/port-urls", token: p.mem.Token, in: in})
}

func TestPortTokenPath(t *testing.T) {
	p := newPermTeam(t, Config{})
	var pu model.PortURL
	in := model.PortURLRequest{Node: "n1", Den: p.memBurr, Port: 8000}
	if code := p.tr.call("POST", "/api/v1/port-urls", p.mem.Token, in, &pu); code != 200 {
		t.Fatalf("port url = %d", code)
	}
	if !strings.HasPrefix(pu.URL, p.tr.srv.URL+"/p/") || pu.BrowserURL != pu.URL || !strings.HasSuffix(pu.URL, "/") {
		t.Fatalf("port url %+v", pu)
	}
	var again model.PortURL
	p.tr.call("POST", "/api/v1/port-urls", p.mem.Token, in, &again)
	if again.URL != pu.URL {
		t.Fatalf("second url %s, want the same %s", again.URL, pu.URL)
	}
	prefix := strings.TrimSuffix(strings.TrimPrefix(pu.URL, p.tr.srv.URL), "/")

	get := func(path string, hdr map[string]string) (*http.Response, string) {
		t.Helper()
		r, _ := http.NewRequest("GET", p.tr.srv.URL+path, nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	resp, _ := get(prefix, nil)
	if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != strings.TrimPrefix(prefix, "/p/")+"/" {
		t.Fatalf("no slash: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body := get(prefix+"/a/b%2Fc?token=app&x=1", map[string]string{"Cookie": "sid=1", "Authorization": "Basic YXBwOmFwcA==", "Origin": "null"})
	want := fmt.Sprintf("GET /api/v1/dens/%s/ports/8000/http/a/b/c?token=app&x=1|cookie=sid=1|auth=Basic YXBwOmFwcA==|prefix=%s|user=%s", p.memBurr, prefix, p.mem.User.ID)
	if resp.StatusCode != 200 || body != want {
		t.Fatalf("app saw %d %q\nwant %q", resp.StatusCode, body, want)
	}
	if resp.Header.Get("Content-Security-Policy") != portlink.Sandbox || resp.Header.Get("Referrer-Policy") != "no-referrer" ||
		resp.Header.Get("Access-Control-Allow-Origin") != "null" {
		t.Fatalf("headers %v", resp.Header)
	}
	// WebSockets of the app pass through the token path.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.tr.srv.URL, "http")+prefix+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Write(ctx, websocket.MessageText, []byte("hi"))
	if _, msg, err := c.Read(ctx); err != nil || string(msg) != "hi" {
		t.Fatalf("ws echo %q %v", msg, err)
	}
	c.CloseNow()
	// The bearer route keeps app cookies but never forwards the caller's token.
	var eb model.ErrorBody
	r := req{method: "GET", path: "/api/v1/nodes/n1/api/v1/dens/" + p.memBurr + "/ports/8000/http/z", token: p.mem.Token, hdr: http.Header{"Cookie": {"sid=2"}}}
	r2, _ := http.NewRequest(r.method, p.tr.srv.URL+r.path, nil)
	r2.Header.Set("Authorization", "Bearer "+p.mem.Token)
	r2.Header.Set("Cookie", "sid=2")
	res, err := http.DefaultClient.Do(r2)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(data), "|cookie=sid=2|auth=|") {
		t.Fatalf("bearer route: %q %v", data, eb)
	}
	// A member who loses use loses the link at once.
	p.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + p.team.ID + "/rules", token: p.owner.Token,
		in: model.RuleRequest{Subject: "user:" + p.mem.User.ID, Resource: "dens:*", Actions: []string{"use"}, Effect: "deny"}})
	if resp, _ := get(prefix+"/", nil); resp.StatusCode != 403 {
		t.Fatalf("after deny: %d", resp.StatusCode)
	}
	// Unknown and expired tokens.
	if resp, _ := get("/p/"+portlink.NewToken()+"/", nil); resp.StatusCode != 404 {
		t.Fatalf("unknown token: %d", resp.StatusCode)
	}
}

// pipeToApp is the tunnel protocol of the node to a TCP app: binary frames
// are bytes, a text frame {"type":"eof"} is a half-close.
func pipeToApp(w http.ResponseWriter, r *http.Request, app string) {
	tcp, err := net.Dial("tcp", app)
	if err != nil {
		http.Error(w, "no listener", http.StatusServiceUnavailable)
		return
	}
	defer tcp.Close()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(-1)
	ctx := r.Context()
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := tcp.Read(buf)
			if n > 0 && c.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
				return
			}
			if err != nil {
				c.Write(ctx, websocket.MessageText, []byte(`{"type":"eof"}`))
				return
			}
		}
	}()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			tcp.(*net.TCPConn).CloseWrite()
			continue
		}
		if _, err := tcp.Write(data); err != nil {
			return
		}
	}
}
