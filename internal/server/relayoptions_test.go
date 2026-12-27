package server

import (
	"net"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// PUT /api/v1/settings changes the relay options live, and config.json gets only what the request changed.
func TestRelayOptionSettings(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.RelayHost, cfg.RelayListen, cfg.Relay.PublicURL = true, anyPort, "https://flag.example.com" // as from flags
	s := start(t, cfg)
	u, tok := s.LocalURL()+"/api/v1/settings", s.LocalToken()
	relay := func() *hostRelay { s.mu.Lock(); defer s.mu.Unlock(); return s.host }
	put := func(in any, want int) (st model.Settings) {
		t.Helper()
		if code := do(t, "PUT", u, tok, in, &st); code != want {
			t.Fatalf("PUT %+v = %d, want %d", in, code, want)
		}
		return st
	}
	file := func() FileConfig {
		t.Helper()
		fc, err := ReadFileConfig(cfg.Home)
		if err != nil {
			t.Fatal(err)
		}
		return fc
	}

	var st model.Settings
	do(t, "GET", u, tok, nil, &st)
	if st.PublicURL == nil || *st.PublicURL != "https://flag.example.com" || st.RoutesURL == nil || *st.RoutesURL != "" || st.TrustedProxy == nil {
		t.Fatalf("settings = %+v", st)
	}

	// The UI sends back all that it read: that is no change of the relay.
	first, on := relay(), true
	st.NotchView = &on
	st = put(st, 200)
	if relay() != first {
		t.Fatal("a change of another setting started the relay again")
	}
	proxy, routes := " 127.0.0.1 ", "https://*.apps.example.com"
	st.TrustedProxy, st.RoutesURL = &proxy, &routes
	st = put(st, 200)
	if h := relay(); h == first || h.cfg.Relay.TrustedProxy != "127.0.0.1" || h.cfg.Relay.RoutesURL != routes || h.cfg.Relay.PublicURL != "https://flag.example.com" {
		t.Fatalf("the relay runs with %+v", h.cfg.Relay)
	}
	if fc := file(); fc.TrustedProxy != "127.0.0.1" || fc.RoutesURL != routes || fc.PublicURL != "" || fc.RelayListen != "" || fc.RelayHost || fc.NodeName != "" {
		t.Fatalf("config.json = %+v, want no value of a flag", fc)
	}
	st = put(map[string]any{"trusted_proxy": "", "public_url": "https://relay.example.com"}, 200)
	if fc := file(); *st.TrustedProxy != "" || fc.TrustedProxy != "" || fc.PublicURL != "https://relay.example.com" || fc.RoutesURL != routes {
		t.Fatalf("after a clear: %+v, config.json %+v", st, fc)
	}

	// An error changes nothing.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	put(map[string]any{"public_url": "relay.example.com"}, 400)
	put(map[string]any{"trusted_proxy": "proxy.example.com"}, 400)
	put(map[string]any{"relay_listen": busy.Addr().String(), "public_url": "https://other.example.com"}, 409)
	do(t, "GET", u, tok, nil, &st)
	if fc := file(); *st.PublicURL != "https://relay.example.com" || s.RelayAddr() == "" || fc.PublicURL != "https://relay.example.com" || fc.RelayListen != "" {
		t.Fatalf("after errors: %+v, relay %q, config.json %+v", st, s.RelayAddr(), fc)
	}
}

// A value that a request gives is saved, also when it is the default that runs already: the host name can change later.
func TestSettingsSaveAGivenDefault(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	cfg.NodeName = ""
	s := start(t, cfg)
	name := s.Settings().NodeName
	for _, c := range []struct {
		in            map[string]any
		name, runtime string
	}{
		{map[string]any{"notch_view": true}, "", ""}, // it gives neither
		{map[string]any{"node_name": name, "default_runtime": "auto"}, name, "auto"},
	} {
		if code := do(t, "PUT", s.LocalURL()+"/api/v1/settings", s.LocalToken(), c.in, nil); code != 200 {
			t.Fatalf("PUT %v = %d", c.in, code)
		}
		if fc, err := ReadFileConfig(cfg.Home); err != nil || fc.NodeName != c.name || fc.Runtime != c.runtime {
			t.Errorf("after %v: node name %q, runtime %q, %v", c.in, fc.NodeName, fc.Runtime, err)
		}
	}
}
