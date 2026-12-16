package forward

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func freeUDPPort(t *testing.T) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr).Port
}

// udpAsk sends msg from c and returns the reply.
func udpAsk(t *testing.T, c net.Conn, msg string) string {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	n, err := c.Read(buf)
	if err != nil {
		t.Fatalf("reply to %q: %v", msg, err)
	}
	return string(buf[:n])
}

func TestUDPForward(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	ctx := context.Background()
	local := freeUDPPort(t)
	f, err := m.Create(ctx, model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 53, LocalPort: local,
		Protocol: model.PortProtocolUDP, IdleTimeoutSec: 1, CreatedBy: model.ForwardByCLI})
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	udpOn, tcpOn := n.udpPorts[53], n.ports[53]
	n.mu.Unlock()
	if f.Protocol != model.PortProtocolUDP || f.State != model.ForwardListening || !udpOn || tcpOn {
		t.Fatalf("create %+v, udp %v tcp %v", f, udpOn, tcpOn)
	}

	// Two sources are two flows; each reply goes back to its own source.
	a, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.LocalPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.LocalPort)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for i := range 3 {
		if got := udpAsk(t, a, "from a"); got != "from a" {
			t.Fatalf("a round %d got %q", i, got)
		}
		if got := udpAsk(t, b, "from b"); got != "from b" {
			t.Fatalf("b round %d got %q", i, got)
		}
	}
	got, _ := m.Get(f.ID)
	for end := time.Now().Add(2 * time.Second); got.BytesIn < 36 && time.Now().Before(end); got, _ = m.Get(f.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	n.mu.Lock()
	dials, idle := n.udpDials, n.udpIdle
	n.mu.Unlock()
	if got.Flows != 2 || dials != 2 || idle != 1 || got.BytesIn != 36 || got.BytesOut != 36 {
		t.Fatalf("flows %d, dials %d, node idle %d, bytes %d/%d", got.Flows, dials, idle, got.BytesIn, got.BytesOut)
	}

	// The idle timeout closes both flows.
	deadline := time.Now().Add(5 * time.Second)
	for got.Flows != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("flows after idle: %d", got.Flows)
		}
		time.Sleep(50 * time.Millisecond)
		got, _ = m.Get(f.ID)
	}
	// A new datagram opens a new flow.
	if got := udpAsk(t, a, "again"); got != "again" {
		t.Fatalf("after idle got %q", got)
	}

	// A bound UDP port is port_in_use with a free port.
	busy, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	_, err = m.Create(ctx, model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 53, Protocol: model.PortProtocolUDP,
		LocalPort: busy.LocalAddr().(*net.UDPAddr).Port, CreatedBy: model.ForwardByCLI})
	if status, e := apiStatus(err); status != http.StatusConflict || e == nil || e.Detail != model.DetailPortInUse || e.SuggestedPort == 0 {
		t.Fatalf("busy udp port: %v", err)
	}

	// Remove deletes the UDP port it added, not a TCP port.
	n.set(func(n *fakeNode) { n.ports[53] = true })
	if err := m.Remove(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	_, udpLeft := n.udpPorts[53]
	tcpLeft := n.ports[53]
	n.mu.Unlock()
	if udpLeft || !tcpLeft {
		t.Fatalf("after remove: udp %v tcp %v", udpLeft, tcpLeft)
	}
}

func TestUDPForwardBadRequests(t *testing.T) {
	m := newManager(t, "", newFakeNode(t), nil)
	for name, req := range map[string]model.ForwardRequest{
		"protocol":  {Node: "n1", Den: "b1", RemotePort: 53, Protocol: "sctp"},
		"tcp idle":  {Node: "n1", Den: "b1", RemotePort: 53, IdleTimeoutSec: 5},
		"idle high": {Node: "n1", Den: "b1", RemotePort: 53, Protocol: model.PortProtocolUDP, IdleTimeoutSec: 86401},
	} {
		if _, err := m.Create(context.Background(), req); err == nil {
			t.Errorf("%s: want an error", name)
		} else if status, _ := apiStatus(err); status != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The flow idle timeout of a UDP forward changes while it runs: the listener
// starts again on the same port, and new flows get the new timeout.
func TestUDPForwardEditIdleTimeout(t *testing.T) {
	n := newFakeNode(t)
	m := newManager(t, "", n, nil)
	ctx := context.Background()
	f, err := m.Create(ctx, model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 53, LocalPort: freeUDPPort(t),
		Protocol: model.PortProtocolUDP, IdleTimeoutSec: 1, Mode: model.ForwardPersistent, CreatedBy: model.ForwardByUI})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(msg string) int {
		t.Helper()
		c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(f.LocalPort)))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if got := udpAsk(t, c, msg); got != msg {
			t.Fatalf("got %q, want %q", got, msg)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.udpIdle
	}
	if idle := ask("one"); idle != 1 {
		t.Fatalf("node idle %d, want 1", idle)
	}
	got, err := m.Update(ctx, f.ID, model.ForwardPatch{IdleTimeoutSec: new(30)})
	if err != nil || got.IdleTimeoutSec != 30 || got.State != model.ForwardListening || got.LocalPort != f.LocalPort {
		t.Fatalf("update = %+v %v", got, err)
	}
	if idle := ask("two"); idle != 30 {
		t.Fatalf("node idle after the edit %d, want 30", idle)
	}
	// A stopped forward keeps the new value for its next start.
	if _, err := m.Update(ctx, f.ID, model.ForwardPatch{Running: new(false)}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Update(ctx, f.ID, model.ForwardPatch{IdleTimeoutSec: new(0), Running: new(true)}); err != nil || got.IdleTimeoutSec != 0 ||
		got.State != model.ForwardListening {
		t.Fatalf("update stopped = %+v %v", got, err)
	}
	if idle := ask("three"); idle != 0 {
		t.Fatalf("node idle after the second edit %d, want 0 (the default)", idle)
	}

	tcp, err := m.Create(ctx, model.ForwardRequest{Node: "n1", Den: "b1", RemotePort: 8000, LocalPort: freePort(t), CreatedBy: model.ForwardByUI})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		id   string
		idle int
	}{"tcp": {tcp.ID, 5}, "high": {f.ID, 86401}, "negative": {f.ID, -1}} {
		if _, err := m.Update(ctx, c.id, model.ForwardPatch{IdleTimeoutSec: new(c.idle)}); err == nil {
			t.Errorf("%s: want an error", name)
		} else if status, _ := apiStatus(err); status != http.StatusBadRequest {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestForwardsFileOf0220 loads forwards.json of 0.2.20 (no protocol): TCP.
func TestForwardsFileOf0220(t *testing.T) {
	home := t.TempDir()
	data, err := os.ReadFile(filepath.Join("testdata", "forwards-0.2.20.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, FileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	m := newManager(t, home, newFakeNode(t), nil)
	list := m.List("", "")
	if len(list) != 1 || list[0].Protocol != model.PortProtocolTCP || list[0].RemotePort != 5432 || list[0].State != model.ForwardStopped {
		t.Fatalf("list %+v", list)
	}
}
