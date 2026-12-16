package mcp_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestPortTools(t *testing.T) {
	hub, cs, ctx := setup(t)

	res := call(t, ctx, cs, "enable_port", map[string]any{"den": "box", "port": 5173, "http": true, "name": "vite"})
	var p model.Port
	if res.IsError || json.Unmarshal([]byte(text(res)), &p) != nil || p.Port != 5173 || !p.HTTP || !p.Enabled || p.Name != "vite" {
		t.Fatalf("enable_port: %s", text(res))
	}

	hub.SetListening("bbbbbbbbbbbb", []model.ListeningPort{{Port: 5173, Protocol: "tcp", Address: "0.0.0.0", Process: "node"}})
	res = call(t, ctx, cs, "list_ports", map[string]any{"den": "box", "node": "n2"})
	var list struct {
		Ports     []model.Port          `json:"ports"`
		Listening []model.ListeningPort `json:"listening"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &list) != nil || len(list.Ports) != 1 || len(list.Listening) != 1 || list.Listening[0].Process != "node" {
		t.Fatalf("list_ports: %s", text(res))
	}

	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 5173})
	var u model.PortURL
	if res.IsError || json.Unmarshal([]byte(text(res)), &u) != nil || u.URL != hub.URL()+"/p/t-bbbbbbbbbbbb-5173/" || u.BrowserURL == "" || u.ExpiresAt.IsZero() {
		t.Fatalf("open_port_url: %s", text(res))
	}

	res = call(t, ctx, cs, "disable_port", map[string]any{"den": "box", "port": 5173})
	if res.IsError || json.Unmarshal([]byte(text(res)), &p) != nil || p.Enabled {
		t.Fatalf("disable_port: %s", text(res))
	}
	if got := hub.Ports("bbbbbbbbbbbb"); len(got) != 1 || got[0].Enabled || !got[0].HTTP {
		t.Fatalf("hub ports %+v", got)
	}

	// As the Proxy URL buttons of the UI: a disabled or non-HTTP port is enabled as HTTP first.
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 5173})
	if res.IsError {
		t.Fatalf("open_port_url of a disabled port: %s", text(res))
	}
	if got := hub.Ports("bbbbbbbbbbbb"); len(got) != 1 || !got[0].Enabled || !got[0].HTTP {
		t.Fatalf("open_port_url must enable the port as HTTP: %+v", got)
	}
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 3000})
	got := hub.Ports("bbbbbbbbbbbb")
	if res.IsError || len(got) != 2 || slices.ContainsFunc(got, func(p model.Port) bool { return !p.Enabled || !p.HTTP }) {
		t.Fatalf("open_port_url of a new port: %s %+v", text(res), got)
	}
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 53, "protocol": "udp"})
	if !res.IsError || !strings.Contains(text(res), "HTTP only") {
		t.Fatalf("open_port_url of a UDP port must fail: %s", text(res))
	}
	// The fake answers as a local hub whose nodes are on no relay.
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 5173, "via": "local"})
	if res.IsError || json.Unmarshal([]byte(text(res)), &u) != nil || u.URL != hub.URL()+"/p/t-bbbbbbbbbbbb-5173/" {
		t.Fatalf("open_port_url via local: %s", text(res))
	}
	res = call(t, ctx, cs, "open_port_url", map[string]any{"den": "box", "port": 5173, "via": "relay"})
	if !res.IsError || !strings.Contains(text(res), "is not on a relay") {
		t.Fatalf("open_port_url via relay of a node on no relay must fail: %s", text(res))
	}

	res = call(t, ctx, cs, "remove_port", map[string]any{"den": "box", "port": 3000})
	if got := hub.Ports("bbbbbbbbbbbb"); res.IsError || len(got) != 1 || got[0].Port != 5173 {
		t.Fatalf("remove_port: %s %+v", text(res), got)
	}
	res = call(t, ctx, cs, "list_ports", map[string]any{"den": "ghost"})
	if !res.IsError {
		t.Fatalf("list_ports of an unknown den must fail: %s", text(res))
	}
}

func TestListPortsStoppedDen(t *testing.T) {
	hub, cs, ctx := setup(t)
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "off", Kind: model.KindShell, State: model.StateStopped})
	res := call(t, ctx, cs, "list_ports", map[string]any{"den": "off"})
	if res.IsError || strings.TrimSpace(text(res)) != "{\n  \"ports\": [],\n  \"listening\": []\n}" {
		t.Fatalf("list_ports: %s", text(res))
	}
}
