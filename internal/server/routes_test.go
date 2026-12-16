package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// The routes host serves /f/ only: never the UI, the API or the install
// files. /f/ on the main host goes to the routes host (D1).
func TestRouteOriginIsolation(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	cfg.RelayListen = anyPort
	routesHost := "apps.localhost:7780" // only the Host header of the requests below: no listener needs the port
	cfg.Relay.RoutesURL = "http://" + routesHost
	s := start(t, cfg)
	base := "http://" + s.RelayAddr()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(host, path string) (int, string, http.Header) {
		t.Helper()
		r, _ := http.NewRequest("GET", base+path, nil)
		r.Host = host
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	_, ui, _ := get(s.RelayAddr(), "/")
	for _, p := range []string{"/", "/api/v1/relay/info", "/api/v1/me", "/route-login", "/install.sh", "/healthz", "/p/abc/", "/assets/x.js"} {
		if code, body, _ := get(routesHost, p); code != 404 || body == ui || strings.Contains(body, "api_features") {
			t.Errorf("routes host %s = %d %.80q", p, code, body)
		}
	}
	if code, body, _ := get(routesHost, "/f/team/app/"); code != 404 || !strings.Contains(body, "This app is off") {
		t.Errorf("routes host /f/ = %d %.80q", code, body)
	}
	if code, _, h := get(s.RelayAddr(), "/f/team/app/x?y=1"); code != http.StatusPermanentRedirect || h.Get("Location") != "http://"+routesHost+"/f/team/app/x?y=1" {
		t.Errorf("main host /f/ = %d %v", code, h)
	}
	if code, body, _ := get(s.RelayAddr(), "/api/v1/relay/info"); code != 200 || !strings.Contains(body, `"routes":true`) {
		t.Errorf("main host info = %d %.200q", code, body)
	}
	if code, body, _ := get(s.RelayAddr(), "/route-login?entrance=re_1"); code != 200 || body != ui {
		t.Errorf("main host /route-login = %d %.80q", code, body)
	}
}
