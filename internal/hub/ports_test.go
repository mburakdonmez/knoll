package hub

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
)

// portApp answers port proxy calls with what reached the node.
func portApp(name string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/dens/{id}/ports/{port}/http/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s %s cookie=%q auth=%q prefix=%q knoll=%q", name, r.Method, r.URL.RequestURI(),
			r.Header.Get("Cookie"), r.Header.Get("Authorization"), r.Header.Get("X-Forwarded-Prefix"), r.Header.Get("X-Knoll-User"))
	})
	return mux
}

func TestPortLinks(t *testing.T) {
	home := tempHome(t)
	b := &fakeBackend{localID: "local1", local: portApp("local1")}
	h, err := New(Config{Backend: b, Home: home, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	srv := testServer(t, h.WithPorts(h))
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer s9" || r.Header.Get("X-Knoll-Team") != "t9" {
			http.Error(w, "unauthorized", 401)
			return
		}
		rest, _ := strings.CutPrefix(r.URL.EscapedPath(), "/api/v1/nodes/n9")
		r2 := r.Clone(r.Context())
		r2.URL.Path, _ = url.PathUnescape(rest)
		r2.URL.RawPath = rest
		portApp("n9").ServeHTTP(w, r2)
	}))
	t.Cleanup(relay.Close)
	e := &env{t: t, home: home, hub: srv, b: b}
	e.addProfile("p9", &fakeRelay{srv: relay, user: model.User{ID: "u9"}}, "s9")

	mint := func(node string) model.PortURL {
		t.Helper()
		var pu model.PortURL
		if code, body := e.do("POST", "/api/v1/port-urls", model.PortURLRequest{Node: node, Den: "0123456789ab", Port: 8000}, &pu); code != 200 {
			t.Fatalf("mint %s: %d %s", node, code, body)
		}
		return pu
	}
	get := func(rawURL string, host string) (int, string, http.Header) {
		t.Helper()
		r, _ := http.NewRequest("GET", rawURL, nil)
		if host != "" {
			r.Host = host
		}
		r.Header.Set("Cookie", "sid=1")
		r.Header.Set("Authorization", "Basic YXBwOmFwcA==")
		r.Header.Set("X-Knoll-User", "forged")
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), resp.Header
	}

	local := mint("local1")
	if again := mint("local1"); again.URL != local.URL {
		t.Fatalf("second mint %s != %s", again.URL, local.URL)
	}
	token := strings.TrimSuffix(strings.TrimPrefix(local.URL, srv.URL+"/p/"), "/")
	port := srv.URL[strings.LastIndexByte(srv.URL, ':')+1:]
	if local.URL != srv.URL+"/p/"+token+"/" || local.BrowserURL != "http://p8000-"+token+".localhost:"+port+"/" {
		t.Fatalf("urls %+v", local)
	}
	// Path form: sandboxed, app headers pass, Knoll headers do not.
	code, body, hdr := get(srv.URL+"/p/"+token+"/x/y?z=1", "")
	want := `local1 GET /api/v1/dens/0123456789ab/ports/8000/http/x/y?z=1 cookie="sid=1" auth="Basic YXBwOmFwcA==" prefix="/p/` + token + `" knoll=""`
	if code != 200 || body != want || hdr.Get("Content-Security-Policy") != portlink.Sandbox {
		t.Fatalf("path form: %d %q %v\nwant %q", code, body, hdr, want)
	}
	if code, _, hdr := get(srv.URL+"/p/"+token, ""); code != 308 || hdr.Get("Location") != token+"/" {
		t.Fatalf("no slash: %d %v", code, hdr)
	}
	// Host form: an origin of its own, the app at /, no sandbox.
	code, body, hdr = get(srv.URL+"/a", "p8000-"+token+".localhost:"+port)
	want = `local1 GET /api/v1/dens/0123456789ab/ports/8000/http/a cookie="sid=1" auth="Basic YXBwOmFwcA==" prefix="" knoll=""`
	if code != 200 || body != want || hdr.Get("Content-Security-Policy") != "" {
		t.Fatalf("host form: %d %q %v", code, body, hdr)
	}
	if code, _, _ := get(srv.URL+"/a", "p9999-"+token+".localhost:"+port); code != 404 {
		t.Fatalf("host form with another port: %d", code)
	}
	if code, _, _ := get(srv.URL+"/p/"+portlink.NewToken()+"/", ""); code != 404 {
		t.Fatalf("unknown token: %d", code)
	}
	// Remote node: through the profile's relay with its session; app cookies pass.
	remote := mint(NodeRef("p9", "t9", "n9"))
	rtoken := strings.TrimSuffix(strings.TrimPrefix(remote.URL, srv.URL+"/p/"), "/")
	code, body, _ = get(srv.URL+"/p/"+rtoken+"/r", "")
	want = `n9 GET /api/v1/dens/0123456789ab/ports/8000/http/r cookie="sid=1" auth="Bearer s9" prefix="/p/` + rtoken + `" knoll=""`
	if code != 200 || body != want {
		t.Fatalf("remote: %d %q\nwant %q", code, body, want)
	}
	// Bad requests.
	if code, _ := e.do("POST", "/api/v1/port-urls", model.PortURLRequest{Node: "nope", Den: "0123456789ab", Port: 8000}, nil); code != 404 {
		t.Fatalf("unknown node: %d", code)
	}
	if code, _ := e.do("POST", "/api/v1/port-urls", model.PortURLRequest{Node: "local1", Den: "0123456789ab", Port: 70000}, nil); code != 400 {
		t.Fatalf("bad port: %d", code)
	}
}

func TestPortHost(t *testing.T) {
	for host, want := range map[string]string{
		"p8000-abc.localhost:7777": "abc 8000",
		"P3000-XyZ.LOCALHOST":      "xyz 3000",
		"localhost:7777":           "",
		"p80.localhost":            "",
		"px-abc.localhost":         "",
		"p80-abc.example.com":      "",
	} {
		tok, port, ok := portHost(host)
		got := ""
		if ok {
			got = fmt.Sprintf("%s %d", tok, port)
		}
		if got != want {
			t.Errorf("portHost(%q) = %q, want %q", host, got, want)
		}
	}
}
