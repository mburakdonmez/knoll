package server

import (
	"context"
	"testing"
)

// The entrance dial goes to the relay of the link with its node token.
func TestEntranceDialURL(t *testing.T) {
	s := &Server{links: []StoredLink{
		{ID: "l1", RelayURL: "https://relay.example.com/base/", NodeID: "n1", NodeToken: "tok"},
		{ID: "l2", RelayURL: "http://relay.example.com", NodeID: "n2", NodeToken: "tok2"},
	}}
	r := entranceRelay{s}
	u, h, err := r.dialURL("l1", "be_0123456789ab", "udp", 60)
	if err != nil || u != "wss://relay.example.com/base/api/v1/nodes/n1/entrances/be_0123456789ab/dial?idle=60&protocol=udp" ||
		h.Get("Authorization") != "Bearer tok" {
		t.Fatalf("l1: %q %v %v", u, h, err)
	}
	// Plain http needs --insecure-relay.
	if _, _, err := r.dialURL("l2", "be_0123456789ab", "tcp", 0); err == nil {
		t.Fatal("http relay without insecure")
	}
	s.cfg.InsecureRelay = true
	if u, _, err := r.dialURL("l2", "be_0123456789ab", "tcp", 0); err != nil || u != "ws://relay.example.com/api/v1/nodes/n2/entrances/be_0123456789ab/dial?protocol=tcp" {
		t.Fatalf("l2: %q %v", u, err)
	}
	if _, _, err := r.dialURL("nope", "be_0123456789ab", "tcp", 0); err == nil {
		t.Fatal("unknown link")
	}
	// Without a hosted relay the in-process link fails.
	if _, err := r.Check(context.Background(), HostLinkID, []string{"be_0123456789ab"}); err == nil {
		t.Fatal("host link without a relay")
	}
}
