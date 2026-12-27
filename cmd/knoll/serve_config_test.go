package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/spf13/pflag"

	"github.com/mburakdonmez/knoll/internal/server"
)

// serveConfigOf is the Config of `knoll serve args...` with this config.json and environment.
func serveConfigOf(t *testing.T, home, file string, env map[string]string, args ...string) server.Config {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	fc, err := server.ReadFileConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := server.ConfigFor(home, fc, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	f := pflag.NewFlagSet("serve", pflag.ContinueOnError)
	server.AddFlags(f)
	if err := f.Parse(args); err != nil {
		t.Fatal(err)
	}
	if err := server.ApplyFlags(f, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The desktop app gets no flags: each option of a relay host works from config.json as from its flag.
func TestServeOptionsFromConfigJSON(t *testing.T) {
	home := tempDir(t)
	defaults := serveConfigOf(t, home, "", nil)
	for _, c := range []struct{ flag, env, key, value string }{
		{"--relay-host=true", "KNOLL_RELAY_HOST", "relay_host", "true"},
		{"--listen=127.0.0.1:17777", "KNOLL_LISTEN", "listen", `"127.0.0.1:17777"`},
		{"--relay-listen=127.0.0.1:17780", "KNOLL_RELAY_LISTEN", "relay_listen", `"127.0.0.1:17780"`},
		{"--public-url=https://relay.example.com", "KNOLL_PUBLIC_URL", "public_url", `"https://relay.example.com"`},
		{"--routes-url=https://*.apps.example.com", "KNOLL_ROUTES_URL", "routes_url", `"https://*.apps.example.com"`},
		{"--relay-ports=20000-20099", "KNOLL_RELAY_PORTS", "relay_ports", `"20000-20099"`},
		{"--trusted-proxy=127.0.0.1", "KNOLL_TRUSTED_PROXY", "trusted_proxy", `"127.0.0.1"`},
		{"--owner-email=ops@example.com", "KNOLL_OWNER_EMAIL", "owner_email", `"ops@example.com"`},
		{"--signup=invite", "KNOLL_SIGNUP", "signup", `"invite"`},
		{"--plans=on", "KNOLL_PLANS", "plans", `"on"`},
		{"--builtin-engine=off", "KNOLL_BUILTIN_ENGINE", "builtin_engine", `"off"`},
	} {
		want := serveConfigOf(t, home, "", nil, c.flag)
		if reflect.DeepEqual(want, defaults) {
			t.Errorf("%s changes nothing", c.flag)
		}
		if got := serveConfigOf(t, home, fmt.Sprintf(`{%q: %s}`, c.key, c.value), nil); !reflect.DeepEqual(got, want) {
			t.Errorf("config.json %s: %+v, want the config of %s: %+v", c.key, got, c.flag, want)
		}
		value := c.value
		if value[0] == '"' {
			value = value[1 : len(value)-1]
		}
		if got := serveConfigOf(t, home, "", map[string]string{c.env: value}); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want the config of %s: %+v", c.env, got, c.flag, want)
		}
	}
}

// A flag wins over the environment, which wins over config.json, which wins over the default.
func TestServeOptionOrder(t *testing.T) {
	home := tempDir(t)
	const file = `{"routes_url": "https://file.example.com", "plans": "on"}`
	env := map[string]string{"KNOLL_ROUTES_URL": "https://env.example.com", "KNOLL_PLANS": "off"}
	if c := serveConfigOf(t, home, file, nil); c.Relay.RoutesURL != "https://file.example.com" || !c.Relay.Plans {
		t.Errorf("config.json: %+v", c.Relay)
	}
	if c := serveConfigOf(t, home, file, env); c.Relay.RoutesURL != "https://env.example.com" || c.Relay.Plans {
		t.Errorf("the environment over config.json: %+v", c.Relay)
	}
	if c := serveConfigOf(t, home, file, env, "--routes-url=https://flag.example.com", "--plans=on"); c.Relay.RoutesURL != "https://flag.example.com" || !c.Relay.Plans {
		t.Errorf("a flag over the environment: %+v", c.Relay)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"plans": "maybe"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ReadFileConfig(home); err == nil {
		t.Error("plans maybe is accepted")
	}
}
