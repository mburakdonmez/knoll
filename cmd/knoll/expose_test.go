package main

import (
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestExposeRequest(t *testing.T) {
	b := &model.Den{ID: "b1", Name: "dev"}
	f := &exposeFlags{route: "app", who: "team", origin: "https", users: []string{"ann@example.com"},
		rewrites: []string{"^/a=>/b"}, reqHeaders: []string{"set:X-A=1", "remove:X-B"}, respHeaders: []string{"add:X-C=2"},
		connectTimeout: 5 * time.Second, idleTimeout: time.Minute, noWebSocket: true}
	req, err := f.request("p:t:n", b, 3000)
	if err != nil {
		t.Fatal(err)
	}
	o := req.Route
	if req.Kind != model.EntranceRoute || req.Mode != model.ForwardEphemeral || req.Access.Who != model.AccessUsers || o.OriginScheme != "https" ||
		!*o.NoTLSVerify || *o.WebSocket || o.ConnectTimeoutSec != 5 || o.IdleTimeoutSec != 60 || o.Rewrites[0].Replace != "/b" ||
		o.RequestHeaders[1] != (model.HeaderOp{Op: "remove", Name: "X-B"}) || o.ResponseHeaders[0].Value != "2" ||
		!*o.StripPrefix || !*o.PathFallback || req.Access.IdleExpirySec != 0 {
		t.Fatalf("request = %+v %+v", req, o)
	}
	for _, bad := range []*exposeFlags{
		{route: "app", who: "public"},
		{route: "app", who: "public", yesPublic: "other"},
		{route: "app", who: "team", rewrites: []string{"nope"}},
		{route: "app", who: "team", reqHeaders: []string{"set:X"}},
		{route: "app", who: "team", expires: "tomorrow"},
	} {
		if _, err := bad.request("n", b, 1); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	f = &exposeFlags{route: "app", who: "public", yesPublic: "dev", persist: true}
	if req, err := f.request("n", b, 1); err != nil || req.Confirm != "dev" || req.Mode != model.ForwardPersistent {
		t.Fatalf("public = %+v %v", req, err)
	}
	// Keep the path, Find absolute paths off, and an idle expiry (the UI Relay link uses a day).
	f = &exposeFlags{route: "app", who: "link", keepPath: true, noPathFallback: true, idleExpiry: 24 * time.Hour}
	if req, err := f.request("n", b, 1); err != nil || *req.Route.StripPrefix || *req.Route.PathFallback || req.Access.IdleExpirySec != 86400 {
		t.Fatalf("keep path = %+v %v", req, err)
	}
	f = &exposeFlags{connect: "db", who: "team", idleExpiry: 2 * time.Hour}
	if req, err := f.request("n", b, 5432); err != nil || req.Access.IdleExpirySec != 7200 {
		t.Fatalf("connect idle expiry = %+v %v", req, err)
	}
}

func TestExposeRelayPortAndConnect(t *testing.T) {
	b := &model.Den{ID: "b1", Name: "dev"}
	f := &exposeFlags{relayPort: "20005", who: "team", protocol: "udp", yesPublic: "dev", allowIPs: []string{"10.0.0.0/8"}}
	req, err := f.request("n", b, 53)
	if err != nil || req.Kind != model.EntranceRelayPort || req.Port != 20005 || req.Protocol != "udp" || req.Access.Who != model.AccessPublic ||
		req.Confirm != "dev" || req.Route != nil || req.Access.AllowIPs[0] != "10.0.0.0/8" {
		t.Fatalf("relay port = %+v %v", req, err)
	}
	f = &exposeFlags{relayPort: "any", who: "team", yesPublic: "dev"}
	if req, err := f.request("n", b, 80); err != nil || req.Port != 0 {
		t.Fatalf("any = %+v %v", req, err)
	}
	f = &exposeFlags{connect: "db", who: "team", users: []string{"ann@example.com"}, protocol: "tcp"}
	if req, err := f.request("n", b, 5432); err != nil || req.Kind != model.EntranceConnect || req.Name != "db" || req.Access.Who != model.AccessUsers {
		t.Fatalf("connect = %+v %v", req, err)
	}
	for _, bad := range []*exposeFlags{
		{relayPort: "any", who: "team"},                     // no --yes-public
		{relayPort: "any", who: "link", yesPublic: "dev"},   // a relay port is public
		{relayPort: "70000", who: "team", yesPublic: "dev"}, // bad port
		{connect: "db", who: "public"},                      // connect is for members
		{route: "app", connect: "db", who: "team"},          // two kinds
		{who: "team"}, // no kind
		{route: "app", who: "team", protocol: "udp"}, // a route is TCP
	} {
		if _, err := bad.request("n", b, 1); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}
