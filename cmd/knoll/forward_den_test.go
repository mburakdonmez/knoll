package main

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
)

// entranceHub starts a local hub in front of a fake node with dens dev and desk.
func entranceHub(t *testing.T) (*httptest.Server, *apiclienttest.Hub) {
	t.Helper()
	node := newHub(t)
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: tempDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(func() {
		srv.Close()
		h.Close()
	})
	return srv, node
}

func TestForwardIntoDen(t *testing.T) {
	srv, node := entranceHub(t)
	out := &lineBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	old := forwardWatch
	forwardWatch = 20 * time.Millisecond
	t.Cleanup(func() { forwardWatch = old })
	done := make(chan error, 1)
	go func() {
		done <- portsRootURL(t, srv.URL, "x", out, io.Discard, "forward", "dev", "5432", "53:5353/udp", "--into", "desk").ExecuteContext(ctx)
	}()
	ref := out.waitMatch(t, `Forwarding desk:5432 -> dev:5432 \(ephemeral, ref (n:n1:be_\w+)\)\n`)[1]
	out.waitMatch(t, `Forwarding desk:5353 -> dev:53/udp \(ephemeral, ref n:n1:be_\w+\)\n`)
	reqs := node.EntranceRequests()
	if len(reqs) != 2 || !reqs[0].Hold || reqs[0].Den != "aaaaaaaaaaaa" || reqs[0].Port != 0 || reqs[1].Port != 5353 ||
		reqs[1].Protocol != model.PortProtocolUDP || reqs[0].CreatedBy != model.ForwardByCLI {
		t.Fatalf("node requests: %+v", reqs)
	}
	if held := node.HeldEntrances(); len(held) != 2 {
		t.Fatalf("both entrances must be held: %v", held)
	}

	var ls bytes.Buffer
	if err := portsRootURL(t, srv.URL, "x", &ls, io.Discard, "forwards", "--kind", "den").Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"den", "desk:5432", "desk:5353", "53/udp", "dev"} {
		if !strings.Contains(ls.String(), want) {
			t.Fatalf("forwards has no %q:\n%s", want, ls.String())
		}
	}

	// A stop in the UI ends that entrance; the command keeps the other one.
	if _, err := apiclient.New(srv.URL, "x").UpdateEntrance(t.Context(), ref, model.EntrancePatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	out.waitMatch(t, `desk:5432 -> dev:5432: -: stopped\n`)
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Ctrl-C must exit 0: %v", err)
	}
	out.waitMatch(t, `Stopped desk:5353 -> dev:53/udp\n`)
	if es := node.Entrances("n1"); len(es) != 0 {
		t.Fatalf("Ctrl-C must remove the entrances: %+v", es)
	}
}

// The end of a forward on this machine keeps the den port that a den entrance uses (#39). The command
// of the entrance makes it again after a restart of the hub, on the port that no hub removed.
func TestForwardEndsBeforeInto(t *testing.T) {
	shortForwardTimes(t, time.Minute, time.Minute)
	r := newRestartHub(t)
	_, end, ended := r.forwardTo("dev", portSpec(8000, freePort(t)))
	out, cancel, done := r.forwardTo("dev", "8000", "--into", "desk")
	end()
	if err := waitDone(t, ended); err != nil {
		t.Fatal(err)
	}
	if ps := r.node.Ports(devID); len(ps) != 1 || !ps[0].Enabled {
		t.Fatalf("the den entrance uses the port: %+v", ps)
	}
	r.stop()
	out.waitMatch(t, `Trying again`)
	r.waitReleased()
	r.start()
	out.waitMatch(t, `Forwarding again desk:8000 -> dev:8000 \(ephemeral, ref n:n1:be_\w+\)\n`)
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestForwardIntoDenPersist(t *testing.T) {
	srv, node := entranceHub(t)
	run := func(args ...string) (string, error) {
		t.Helper()
		var b bytes.Buffer
		err := portsRootURL(t, srv.URL, "x", &b, io.Discard, args...).Execute()
		return b.String(), err
	}
	s, err := run("forward", "dev", "6000:7000", "--into", "desk", "--persist")
	if err != nil || !strings.Contains(s, "The node keeps it") {
		t.Fatalf("persist: %v\n%s", err, s)
	}
	es := node.Entrances("n1")
	if len(es) != 1 || es[0].Mode != model.ForwardPersistent || es[0].Port != 7000 || slices.Contains(node.HeldEntrances(), es[0].ID) {
		t.Fatalf("persistent entrance: %+v", es)
	}
	if ps := node.Ports("aaaaaaaaaaaa"); len(ps) != 1 || ps[0].Port != 6000 || !ps[0].Enabled {
		t.Fatalf("the target port must be enabled: %+v", ps)
	}
	if _, err := run("forward", "dev", "6000:7000", "--into", "desk"); err == nil ||
		!strings.Contains(err.Error(), "knoll den forward dev 6000:7001 --into desk") {
		t.Fatalf("want a port-in-use error with a command, got %v", err)
	}
	if s, err := run("forwards", "stop", "n:n1:"+es[0].ID); err != nil || !strings.Contains(s, "desk:7000") || !strings.Contains(s, "stopped") {
		t.Fatalf("stop by ref: %v %s", err, s)
	}
	if s, err := run("forwards", "start", es[0].ID); err != nil || !strings.Contains(s, "listening") {
		t.Fatalf("start by id: %v %s", err, s)
	}
	if _, err := run("forwards", "rm", es[0].ID); err != nil {
		t.Fatal(err)
	}
	if es := node.Entrances("n1"); len(es) != 0 {
		t.Fatalf("rm: %+v", es)
	}
	if _, err := run("forward", "dev", "5432", "--into-node", "n1"); err == nil || !strings.Contains(err.Error(), "--into-node needs --into") {
		t.Fatalf("--into-node alone: %v", err)
	}
}

func TestForwardIntoNeedsHub(t *testing.T) {
	err := portsRoot(t, newHub(t), io.Discard, io.Discard, "forward", "dev", "5432", "--into", "desk").Execute()
	if err == nil || !strings.Contains(err.Error(), "--into needs the local Knoll hub") {
		t.Fatalf("want a hub error, got %v", err)
	}
}
