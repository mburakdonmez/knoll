package forward

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

type nodeErr struct{ status int }

func (e *nodeErr) Error() string   { return "status " + strconv.Itoa(e.status) }
func (e *nodeErr) HTTPStatus() int { return e.status }

// fakeNode has one den "b1" on node "n1". Each den port is an echo
// server: TCP ports one TCP echo, UDP ports one UDP echo.
type fakeNode struct {
	mu       sync.Mutex
	den      model.Den
	ports    map[int]bool // port → enabled
	udpPorts map[int]bool
	offline  bool
	echo     net.Listener
	udpEcho  net.PacketConn
	dials    int
	udpDials int
	udpIdle  int // idleSec of the last DialUDP

	created                   map[DenPort]time.Time // of the ports that SetPort added; no node ref
	taken                     map[int]model.Port    // name, HTTP mark and connections of a TCP port
	entrance                  map[int]bool          // den ports with an entrance on a node or a relay
	unsure                    bool                  // a place that can have an entrance does not answer
	looks                     int                   // calls of Unused
	newPortAt                 *time.Time            // created_at of denPort
	hang                      chan struct{}         // Unused waits for its end
	deleteErr                 error                 // of DeletePort
	onUnused, onSet, onDelete func()                // run in the call, without the lock
}

func newFakeNode(t *testing.T) *fakeNode {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _ = io.Copy(c, c)
				_ = c.(*net.TCPConn).CloseWrite()
			}()
		}
	}()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 65536)
		for {
			n, src, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteTo(buf[:n], src)
		}
	}()
	return &fakeNode{den: model.Den{ID: "b1", Name: "dev", State: model.StateRunning}, ports: map[int]bool{}, udpPorts: map[int]bool{}, echo: ln, udpEcho: pc,
		created: map[DenPort]time.Time{}, taken: map[int]model.Port{}, entrance: map[int]bool{}}
}

func (n *fakeNode) set(f func(n *fakeNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f(n)
}

func (n *fakeNode) Den(_ context.Context, node, den string) (*model.Den, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.offline {
		return nil, &nodeErr{http.StatusBadGateway}
	}
	if node != "n1" && node != "p:t:n1" || den != n.den.ID {
		return nil, &nodeErr{http.StatusNotFound}
	}
	b := n.den
	b.Ports, b.UDPPorts = nil, nil
	for p, on := range n.ports {
		if on {
			b.Ports = append(b.Ports, p)
		}
	}
	for p, on := range n.udpPorts {
		if on {
			b.UDPPorts = append(b.UDPPorts, p)
		}
	}
	return &b, nil
}

func (n *fakeNode) Ports(_ context.Context, _, den string) ([]model.Port, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.offline:
		return nil, &nodeErr{http.StatusBadGateway}
	case den != n.den.ID:
		return nil, &nodeErr{http.StatusNotFound}
	}
	var out []model.Port
	for p := range n.ports {
		out = append(out, n.port(den, p, model.PortProtocolTCP))
	}
	for p := range n.udpPorts {
		out = append(out, n.port(den, p, model.PortProtocolUDP))
	}
	return out, nil
}

func (n *fakeNode) port(den string, port int, proto string) model.Port {
	p := model.Port{Port: port, Protocol: proto, Enabled: n.table(proto)[port], CreatedAt: n.created[DenPort{Den: den, Port: port, Protocol: proto}]}
	if proto == model.PortProtocolTCP {
		p.Name, p.HTTP, p.Connections = n.taken[port].Name, n.taken[port].HTTP, n.taken[port].Connections
	}
	return p
}

func (n *fakeNode) Unused(ctx context.Context, ports []DenPort, each func(i int, unused bool)) {
	n.mu.Lock()
	n.looks++
	out := make([]bool, len(ports))
	for i, p := range ports {
		out[i] = !n.unsure && !n.entrance[p.Port]
	}
	hook, hang := n.onUnused, n.hang
	n.mu.Unlock()
	if hook != nil {
		hook()
	}
	if hang != nil {
		select {
		case <-hang:
		case <-ctx.Done():
			clear(out)
		}
	}
	for i := range out {
		each(i, out[i])
	}
}

func (n *fakeNode) table(proto string) map[int]bool {
	if proto == model.PortProtocolUDP {
		return n.udpPorts
	}
	return n.ports
}

func (n *fakeNode) SetPort(_ context.Context, _, den string, port int, proto string, req model.PortRequest) (model.Port, error) {
	n.mu.Lock()
	hook := n.onSet
	n.mu.Unlock()
	if hook != nil {
		hook()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.den.Allowed != nil && !slices.Contains(n.den.Allowed, model.ActionUse) {
		return model.Port{}, &nodeErr{http.StatusForbidden}
	}
	if _, ok := n.table(proto)[port]; !ok {
		at := time.Now().UTC()
		if n.newPortAt != nil && port == denPort {
			at = *n.newPortAt
		}
		n.created[DenPort{Den: den, Port: port, Protocol: proto}] = at
	}
	n.table(proto)[port] = req.Enabled == nil || *req.Enabled
	return n.port(den, port, proto), nil
}

func (n *fakeNode) DeletePort(_ context.Context, _, _ string, port int, proto string) error {
	n.mu.Lock()
	hook := n.onDelete
	n.mu.Unlock()
	if hook != nil {
		hook()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.deleteErr != nil {
		return n.deleteErr
	}
	delete(n.table(proto), port)
	return nil
}

// fakeFlow is a UDP flow of fakeNode: a connected UDP socket to the echo.
type fakeFlow struct{ net.Conn }

func (f fakeFlow) ReadDatagram(p []byte) (int, error) { return f.Read(p) }
func (f fakeFlow) WriteDatagram(p []byte) error {
	_, err := f.Write(p)
	return err
}

func (n *fakeNode) DialUDP(ctx context.Context, _, _ string, port, idleSec int) (DatagramConn, error) {
	n.mu.Lock()
	ok := n.udpPorts[port] && n.den.State == model.StateRunning && !n.offline
	n.udpDials++
	n.udpIdle = idleSec
	n.mu.Unlock()
	if !ok {
		return nil, &nodeErr{http.StatusConflict}
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", n.udpEcho.LocalAddr().String())
	if err != nil {
		return nil, err
	}
	return fakeFlow{c}, nil
}

func (n *fakeNode) Dial(ctx context.Context, _, _ string, port int) (Conn, error) {
	n.mu.Lock()
	ok := n.ports[port] && n.den.State == model.StateRunning && !n.offline
	n.dials++
	n.mu.Unlock()
	if !ok {
		return nil, &nodeErr{http.StatusConflict}
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", n.echo.Addr().String())
	if err != nil {
		return nil, err
	}
	return c.(*net.TCPConn), nil
}

// alivePIDs is a fake process table.
type alivePIDs struct {
	mu    sync.Mutex
	pids  map[int]bool
	asked int // calls of alive
}

func (a *alivePIDs) alive(pid int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	return a.pids[pid]
}

func (a *alivePIDs) set(pid int, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pids[pid] = on
}

func newManager(t *testing.T, home string, n *fakeNode, a *alivePIDs) *Manager {
	t.Helper()
	if a == nil {
		a = &alivePIDs{pids: map[int]bool{}}
	}
	m := New(Config{Home: home, Node: n, Poll: 20 * time.Millisecond, PortRetry: 20 * time.Millisecond, PortWait: time.Hour, Alive: a.alive})
	t.Cleanup(m.Close)
	return m
}

// freePort returns a local port that nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func echo(t *testing.T, port int) {
	t.Helper()
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	_ = c.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hello" {
		t.Fatalf("echo %q, %v", got, err)
	}
}

// waitState waits until the forward has state.
func waitState(t *testing.T, m *Manager, id, state string) model.Forward {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := m.Get(id)
		if err == nil && f.State == state {
			return f
		}
		if time.Now().After(deadline) {
			t.Fatalf("forward %s: want state %s, got %+v (%v)", id, state, f, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func apiStatus(err error) (int, *Error) {
	var e *Error
	if errors.As(err, &e) {
		return e.Status, e
	}
	return statusOf(err), nil
}

func TestCreateListensAndEnables(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	port := freePort(t)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: port, Mode: model.ForwardEphemeral})
	if err != nil {
		t.Fatal(err)
	}
	if f.State != model.ForwardListening || f.Bind != "127.0.0.1" || f.LocalPort != port || f.CreatedBy != model.ForwardByUI || f.DenName != "dev" {
		t.Fatalf("forward %+v", f)
	}
	if !n.ports[8000] {
		t.Fatal("create must enable the port on the node")
	}
	echo(t, port)
	got, _ := m.Get(f.ID)
	if got.BytesIn != 5 || got.BytesOut != 5 {
		t.Fatalf("bytes in %d, out %d", got.BytesIn, got.BytesOut)
	}
	if err := m.Remove(t.Context(), f.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.ports[8000]; ok {
		t.Fatal("remove must delete the port that the forward added")
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		c.Close()
		t.Fatal("the local port must close")
	}
}

func TestAutoLocalPortTakesNextFree(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	remote := busy.Addr().(*net.TCPAddr).Port
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: remote})
	if err != nil {
		t.Fatal(err)
	}
	if f.LocalPort <= remote {
		t.Fatalf("local port %d: want a port after the busy %d", f.LocalPort, remote)
	}
}

func TestPortInUseSuggestsFreePort(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	busy, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	_, err = m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: port})
	status, e := apiStatus(err)
	if status != http.StatusConflict || e == nil || e.Detail != model.DetailPortInUse || e.SuggestedPort <= port {
		t.Fatalf("want 409 port_in_use with a suggestion, got %v %+v", err, e)
	}
	if n.ports[8000] {
		t.Fatal("a failed listen must not enable the port")
	}
	if len(m.List("", "")) != 0 {
		t.Fatal("a failed create must leave no forward")
	}
}

func TestEphemeralNeedsRunningDen(t *testing.T) {
	n := newFakeNode(t)
	n.den.State = model.StateStopped
	m := newManager(t, "", n, nil)
	_, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t)})
	if status, _ := apiStatus(err); status != http.StatusConflict {
		t.Fatalf("want 409, got %v", err)
	}
	_, err = m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "nope", RemotePort: 8000})
	if status, _ := apiStatus(err); status != http.StatusNotFound {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestViewerIsForbidden(t *testing.T) {
	n := newFakeNode(t)
	n.den.Allowed = []string{model.ActionView}
	n.ports[8000] = true
	m := newManager(t, "", n, nil)
	_, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t)})
	if status, _ := apiStatus(err); status != http.StatusForbidden {
		t.Fatalf("want 403, got %v", err)
	}
}

func TestWaitingWhileDenStops(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	port := freePort(t)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: port, Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	n.set(func(n *fakeNode) { n.den.State = model.StateStopped })
	w := waitState(t, m, f.ID, model.ForwardWaiting)
	if w.Message != "Den dev is stopped" {
		t.Fatalf("message %q", w.Message)
	}
	n.set(func(n *fakeNode) { n.offline = true })
	waitState(t, m, f.ID, model.ForwardWaiting)
	n.set(func(n *fakeNode) { n.offline, n.den.State = false, model.StateRunning })
	waitState(t, m, f.ID, model.ForwardListening)
	echo(t, port)
}

func TestPersistentOnStoppedDenWaits(t *testing.T) {
	n := newFakeNode(t)
	n.den.State = model.StateStopped
	m := newManager(t, "", n, nil)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t), Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	if f.State != model.ForwardWaiting || !n.ports[8000] {
		t.Fatalf("forward %+v, ports %v", f, n.ports)
	}
	n.set(func(n *fakeNode) { n.den.State = model.StateRunning })
	waitState(t, m, f.ID, model.ForwardListening)
}

func TestNodeDisableStopsForward(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	port := freePort(t)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: port, Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	n.set(func(n *fakeNode) { n.ports[8000] = false })
	d := waitState(t, m, f.ID, model.ForwardDisabled)
	if d.Message != "Disabled on the node" {
		t.Fatalf("message %q", d.Message)
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		c.Close()
		t.Fatal("a disabled forward must not listen")
	}
	got, err := m.Update(t.Context(), f.ID, model.ForwardPatch{Running: new(true)})
	if err != nil || got.State != model.ForwardListening || !n.ports[8000] {
		t.Fatalf("start must enable the port again: %+v %v", got, err)
	}
	echo(t, port)
}

func TestPersistentComesBackAfterRestart(t *testing.T) {
	home := t.TempDir()
	n := newFakeNode(t)
	m := New(Config{Home: home, Node: n, Poll: 20 * time.Millisecond})
	running := freePort(t)
	a, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: running, Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 9000, LocalPort: freePort(t), Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(t.Context(), b.ID, model.ForwardPatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 7000, LocalPort: freePort(t)}); err != nil {
		t.Fatal(err)
	}
	m.Close()

	m2 := newManager(t, home, n, nil)
	list := m2.List("", "")
	if len(list) != 2 {
		t.Fatalf("want the 2 persistent forwards, got %+v", list)
	}
	waitState(t, m2, a.ID, model.ForwardListening)
	if got, _ := m2.Get(b.ID); got.State != model.ForwardStopped {
		t.Fatalf("a stopped forward stays stopped: %+v", got)
	}
	echo(t, running)
}

func TestEphemeralEndsWithOwner(t *testing.T) {
	n := newFakeNode(t)
	a := &alivePIDs{pids: map[int]bool{4242: true}}
	m := newManager(t, "", n, a)
	port := freePort(t)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: port, CreatedBy: model.ForwardByCLI, OwnerPID: 4242})
	if err != nil {
		t.Fatal(err)
	}
	if f.OwnerPID != 4242 || f.CreatedBy != model.ForwardByCLI {
		t.Fatalf("forward %+v", f)
	}
	a.set(4242, false)
	deadline := time.Now().Add(5 * time.Second)
	for len(m.List("", "")) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the forward of an ended process must go")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second); err == nil {
		c.Close()
		t.Fatal("the local port must close")
	}
	if _, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, OwnerPID: 4242}); err == nil {
		t.Fatal("an owner that does not run must fail")
	}
}

func TestStopEphemeralRemovesIt(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := m.Update(t.Context(), f.ID, model.ForwardPatch{Running: new(false)})
	if err != nil || got.State != model.ForwardStopped {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := m.Get(f.ID); err == nil {
		t.Fatal("a stopped ephemeral forward must be gone")
	}
}

func TestEditLocalPortOnlyWhileStopped(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	f, err := m.Create(t.Context(), model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t), Mode: model.ForwardPersistent})
	if err != nil {
		t.Fatal(err)
	}
	next := freePort(t)
	if _, err := m.Update(t.Context(), f.ID, model.ForwardPatch{LocalPort: &next}); err == nil {
		t.Fatal("a running forward must refuse a new local port")
	}
	if _, err := m.Update(t.Context(), f.ID, model.ForwardPatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	got, err := m.Update(t.Context(), f.ID, model.ForwardPatch{LocalPort: &next, Running: new(true)})
	if err != nil || got.LocalPort != next || got.State != model.ForwardListening {
		t.Fatalf("%+v %v", got, err)
	}
	echo(t, next)
}

func TestBadRequests(t *testing.T) {
	m := newManager(t, "", newFakeNode(t), nil)
	for _, req := range []model.ForwardRequest{
		{Den: "b1", RemotePort: 1},
		{Node: "n1", Den: "b1", RemotePort: 0},
		{Node: "n1", Den: "b1", RemotePort: 1, LocalPort: 70000},
		{Node: "n1", Den: "b1", RemotePort: 1, Bind: "my host"},
		{Node: "n1", Den: "b1", RemotePort: 1, Mode: "forever"},
		{Node: "n1", Den: "b1", RemotePort: 1, CreatedBy: "robot"},
		{Node: "n1", Den: "b1", RemotePort: 1, Mode: model.ForwardPersistent, OwnerPID: 1},
	} {
		if _, err := m.Create(t.Context(), req); err == nil {
			t.Errorf("%+v: want an error", req)
		} else if status, _ := apiStatus(err); status != http.StatusBadRequest {
			t.Errorf("%+v: want 400, got %v", req, err)
		}
	}
}
