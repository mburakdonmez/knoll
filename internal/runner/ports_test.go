package runner

import (
	"context"
	"io"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// echoListener serves an echo app and returns its address.
func echoListener(t *testing.T) string {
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
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

func runningShell(t *testing.T, r *Runner) model.Den {
	t.Helper()
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	return waitState(t, r, b.ID, model.StateRunning)
}

func waitClosed(t *testing.T, c PortConn, reason string) {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("connection still open")
	}
	if c.Reason() != reason {
		t.Fatalf("reason %q, want %q", c.Reason(), reason)
	}
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("read after close succeeded")
	}
}

func TestPortsEnableDisableWhileRunning(t *testing.T) {
	f := seedImages(newFake())
	f.ports = map[int]string{8000: echoListener(t)}
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	b := runningShell(t, r)

	if _, err := r.OpenPort(ctx, b.ID, 8000, PortTunnel, 0); Code(err) != model.ErrConflict {
		t.Fatalf("open before enable: %v", err)
	}
	p, err := r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{Name: new(" web "), HTTP: new(true)}, "u1")
	if err != nil || !p.Enabled || !p.HTTP || p.Name != "web" || p.CreatedBy != "u1" || p.Protocol != "tcp" {
		t.Fatalf("enable: %+v %v", p, err)
	}
	c, err := r.OpenPort(ctx, b.ID, 8000, PortTunnel, 0)
	if err != nil {
		t.Fatal(err)
	}
	h, err := r.OpenPort(ctx, b.ID, 8000, PortHTTP, 0)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hi"))
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hi" {
		t.Fatalf("echo %q %v", buf, err)
	}
	ps, _ := r.Ports(ctx, b.ID)
	if len(ps) != 1 || ps[0].Connections != 2 {
		t.Fatalf("ports %+v", ps)
	}
	got, _ := r.Get(ctx, b.ID)
	if !reflect.DeepEqual(got.Ports, []int{8000}) {
		t.Fatalf("den ports %v", got.Ports)
	}
	// HTTP off cuts only the HTTP proxy connections.
	if _, err := r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{HTTP: new(false)}, "u2"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, h, ReasonDisabled)
	if _, err := r.OpenPort(ctx, b.ID, 8000, PortHTTP, 0); Code(err) != model.ErrConflict {
		t.Fatalf("http open of a TCP port: %v", err)
	}
	// Disable cuts the open tunnel at once.
	p, err = r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{Enabled: new(false)}, "u2")
	if err != nil || p.Enabled || p.CreatedBy != "u1" || p.Name != "web" {
		t.Fatalf("disable: %+v %v", p, err)
	}
	waitClosed(t, c, ReasonDisabled)
	if _, err := r.OpenPort(ctx, b.ID, 8000, PortTunnel, 0); Code(err) != model.ErrConflict {
		t.Fatalf("open after disable: %v", err)
	}
	if got, _ := r.Get(ctx, b.ID); len(got.Ports) != 0 {
		t.Fatalf("den ports after disable %v", got.Ports)
	}
	// Nothing listens on 9000.
	r.SetPort(ctx, b.ID, 9000, "tcp", model.PortRequest{}, "local")
	if _, err := r.OpenPort(ctx, b.ID, 9000, PortTunnel, 0); Code(err) != model.ErrUnavailable {
		t.Fatalf("open of a port without a listener: %v", err)
	}
	for _, bad := range []int{0, -1, 65536} {
		if _, err := r.SetPort(ctx, b.ID, bad, "tcp", model.PortRequest{}, ""); Code(err) != model.ErrBadRequest {
			t.Errorf("port %d: %v", bad, err)
		}
	}
	if _, err := r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{Name: new("a\nb")}, ""); Code(err) != model.ErrBadRequest {
		t.Errorf("name with a newline: %v", err)
	}
	if err := r.DeletePort(ctx, b.ID, 9000, "tcp"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeletePort(ctx, b.ID, 9000, "tcp"); Code(err) != model.ErrNotFound {
		t.Fatalf("second delete: %v", err)
	}
}

func TestPortsSurviveRestartAndGoWithTheDen(t *testing.T) {
	f := seedImages(newFake())
	f.ports = map[int]string{5432: echoListener(t)}
	home := tempHome(t)
	ctx := context.Background()
	r := newTestRunner(t, home, f, Config{})
	b := runningShell(t, r)
	r.SetPort(ctx, b.ID, 5432, "tcp", model.PortRequest{Name: new("db")}, "local")
	r.SetPort(ctx, b.ID, 3000, "tcp", model.PortRequest{HTTP: new(true), Enabled: new(false)}, "local")
	c, err := r.OpenPort(ctx, b.ID, 5432, PortTunnel, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	waitClosedAny(t, c)

	r2 := newTestRunner(t, home, f, Config{})
	ps, err := r2.Ports(ctx, b.ID)
	if err != nil || len(ps) != 2 || ps[0].Port != 3000 || ps[0].Enabled || !ps[0].HTTP || ps[1].Port != 5432 || !ps[1].Enabled || ps[1].Name != "db" {
		t.Fatalf("ports after restart %+v %v", ps, err)
	}
	c2, err := r2.OpenPort(ctx, b.ID, 5432, PortTunnel, 0)
	if err != nil {
		t.Fatalf("open after restart: %v", err)
	}
	// Stop closes the connections; delete forgets the ports.
	if _, err := r2.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c2, ReasonStopped)
	if ps, _ := r2.Ports(ctx, b.ID); len(ps) != 2 {
		t.Fatalf("ports of a stopped den %+v", ps)
	}
	if _, err := r2.OpenPort(ctx, b.ID, 5432, PortTunnel, 0); Code(err) != model.ErrConflict {
		t.Fatalf("open on a stopped den: %v", err)
	}
	if err := r2.Delete(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if ps, err := r2.store.Ports(ctx, b.ID); err != nil || len(ps) != 0 {
		t.Fatalf("ports after delete %+v %v", ps, err)
	}
}

// waitClosedAny waits until the connection is unusable (runner closed or not).
func waitClosedAny(t *testing.T, c PortConn) {
	t.Helper()
	c.Close()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("connection still open")
	}
}

func TestPortsIdleTimeout(t *testing.T) {
	f := seedImages(newFake())
	f.ports = map[int]string{8000: echoListener(t)}
	r := newTestRunner(t, tempHome(t), f, Config{PortIdleTimeout: 200 * time.Millisecond})
	ctx := context.Background()
	b := runningShell(t, r)
	r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{}, "local")
	busy, _ := r.OpenPort(ctx, b.ID, 8000, PortTunnel, 0)
	idle, _ := r.OpenPort(ctx, b.ID, 8000, PortTunnel, 0)
	stop := time.After(600 * time.Millisecond)
	buf := make([]byte, 1)
loop:
	for {
		select {
		case <-stop:
			break loop
		case <-time.After(50 * time.Millisecond):
			busy.Write([]byte("x"))
			io.ReadFull(busy, buf)
		}
	}
	waitClosed(t, idle, ReasonIdle)
	select {
	case <-busy.Done():
		t.Fatal("a busy connection was closed as idle")
	default:
	}
	if r.PortIdleTimeout() != 200*time.Millisecond {
		t.Fatal(r.PortIdleTimeout())
	}
	if (&Runner{cfg: Config{PortIdleTimeout: -1}}).PortIdleTimeout() != 0 || (&Runner{}).PortIdleTimeout() != DefaultPortIdleTimeout {
		t.Fatal("idle timeout defaults")
	}
}

func TestPortsLinkScope(t *testing.T) {
	f := seedImages(newFake())
	f.ports = map[int]string{8000: echoListener(t)}
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := runningShell(t, r)
	r.SetPort(ctx, b.ID, 8000, "tcp", model.PortRequest{HTTP: new(true)}, "local")
	other := WithLink(ctx, "link-2")
	if _, err := r.Ports(other, b.ID); Code(err) != model.ErrNotFound {
		t.Fatalf("ports through another link: %v", err)
	}
	if err := r.CheckPort(other, b.ID, 8000, "tcp", PortHTTP); Code(err) != model.ErrNotFound {
		t.Fatalf("check through another link: %v", err)
	}
	if _, err := r.SetPort(other, b.ID, 8000, "tcp", model.PortRequest{Enabled: new(false)}, "u"); Code(err) != model.ErrNotFound {
		t.Fatalf("set through another link: %v", err)
	}
}

func TestParseListening(t *testing.T) {
	out := `#tcp
  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 111 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 222 1 0000000000000000 100 0 0 10 0
   2: 0100007F:1F40 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 333 1 0000000000000000 20 4 30 10 -1
   3: 0100007F:170C 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 444 1 0000000000000000 100 0 0 10 0
#tcp6
  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:1F40 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 555 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:15B3 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 666 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:2382 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 777 1 0000000000000000 100 0 0 10 0
#fd
/proc/1/fd:
total 0
lrwx------ 1 root root 64 Oct 30 10:00 0 -> /dev/null
/proc/42/fd:
lrwx------ 1 knoll knoll 64 Oct 30 10:00 3 -> socket:[111]
lrwx------ 1 knoll knoll 64 Oct 30 10:00 4 -> socket:[555]
/proc/77/fd:
lrwx------ 1 knoll knoll 64 Oct 30 10:00 5 -> socket:[222]
#comm
1/comm tini
42/comm python3
77/comm node
`
	p := parseProc([]byte(out))
	if uids := p.unresolvedUIDs(); !reflect.DeepEqual(uids, []string{"1000"}) {
		t.Fatalf("unresolved uids %v", uids)
	}
	// The second pass runs as uid 1000 (gVisor hides other users' fds from root).
	p.scan([]byte("/proc/77/fd:\nlrwx------ 1 knoll knoll 64 Oct 30 10:00 9 -> socket:[666]\n"), "fd")
	got := p.ports()
	want := []model.ListeningPort{
		{Port: 3000, Protocol: "tcp", Address: "127.0.0.1", Process: "node"},
		{Port: 5555, Protocol: "tcp", Address: "::1", Process: "node"},
		{Port: 5900, Protocol: "tcp", Address: "127.0.0.1"},
		{Port: 8000, Protocol: "tcp", Address: "0.0.0.0", Process: "python3"},
		{Port: 9090, Protocol: "tcp", Address: "127.0.0.1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if got := parseProc(nil).ports(); len(got) != 0 {
		t.Fatalf("empty: %+v", got)
	}
}

// udpEcho serves a UDP echo app and returns its address.
func udpEcho(t *testing.T) string {
	t.Helper()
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
	return pc.LocalAddr().String()
}

func waitFlowClosed(t *testing.T, c UDPConn, reason string) {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("flow still open")
	}
	if c.Reason() != reason {
		t.Fatalf("reason %q, want %q", c.Reason(), reason)
	}
}

func TestPortsUDPAndTCPSameNumber(t *testing.T) {
	f := seedImages(newFake())
	f.ports = map[int]string{53: echoListener(t)}
	f.udpPorts = map[int]string{53: udpEcho(t)}
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b := runningShell(t, r)

	if _, err := r.OpenUDP(ctx, b.ID, 53, 0); Code(err) != model.ErrConflict {
		t.Fatalf("flow before enable: %v", err)
	}
	if _, err := r.SetPort(ctx, b.ID, 53, "udp", model.PortRequest{HTTP: new(true)}, "u"); Code(err) != model.ErrBadRequest {
		t.Fatalf("HTTP on UDP: %v", err)
	}
	if _, err := r.SetPort(ctx, b.ID, 53, "sctp", model.PortRequest{}, "u"); Code(err) != model.ErrBadRequest {
		t.Fatalf("bad protocol: %v", err)
	}
	if _, err := r.SetPort(ctx, b.ID, 53, "tcp", model.PortRequest{}, "u"); err != nil {
		t.Fatal(err)
	}
	p, err := r.SetPort(ctx, b.ID, 53, "udp", model.PortRequest{Name: new("dns")}, "u")
	if err != nil || p.Protocol != "udp" || !p.Enabled || p.Name != "dns" {
		t.Fatalf("udp enable %+v %v", p, err)
	}
	got, _ := r.Get(ctx, b.ID)
	if !reflect.DeepEqual(got.Ports, []int{53}) || !reflect.DeepEqual(got.UDPPorts, []int{53}) {
		t.Fatalf("ports %v udp %v", got.Ports, got.UDPPorts)
	}

	tcp, err := r.OpenPort(ctx, b.ID, 53, PortTunnel, 0)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := r.OpenUDP(ctx, b.ID, 53, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := flow.WriteDatagram([]byte("q")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65507)
	if n, err := flow.ReadDatagram(buf); err != nil || string(buf[:n]) != "q" {
		t.Fatalf("udp echo %q %v", buf[:n], err)
	}
	ps, _ := r.Ports(ctx, b.ID)
	if len(ps) != 2 || ps[0].Protocol != "tcp" || ps[1].Protocol != "udp" || ps[0].Connections != 1 || ps[1].Connections != 1 {
		t.Fatalf("ports %+v", ps)
	}

	// Disabling UDP 53 closes the flow and keeps TCP 53 with its connection.
	if _, err := r.SetPort(ctx, b.ID, 53, "udp", model.PortRequest{Enabled: new(false)}, "u"); err != nil {
		t.Fatal(err)
	}
	waitFlowClosed(t, flow, ReasonDisabled)
	select {
	case <-tcp.Done():
		t.Fatal("the TCP connection closed with the UDP port")
	default:
	}
	if got, _ := r.Get(ctx, b.ID); !reflect.DeepEqual(got.Ports, []int{53}) || len(got.UDPPorts) != 0 {
		t.Fatalf("after udp disable: ports %v udp %v", got.Ports, got.UDPPorts)
	}
	// Removing TCP 53 keeps the disabled UDP 53.
	if err := r.DeletePort(ctx, b.ID, 53, "tcp"); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, tcp, ReasonDisabled)
	if ps, _ := r.Ports(ctx, b.ID); len(ps) != 1 || ps[0].Protocol != "udp" || ps[0].Enabled {
		t.Fatalf("after tcp delete %+v", ps)
	}

	// A flow with its own idle timeout closes before the node default.
	r.SetPort(ctx, b.ID, 53, "udp", model.PortRequest{Enabled: new(true)}, "u")
	idle, err := r.OpenUDP(ctx, b.ID, 53, 150*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	waitFlowClosed(t, idle, ReasonIdle)

	// An image without perl and python3 is 409 no_udp_relay.
	f.mu.Lock()
	f.noUDPRelay = true
	f.mu.Unlock()
	_, err = r.OpenUDP(ctx, b.ID, 53, 0)
	if d := ErrorDetail(err); d.Code != model.ErrConflict || d.Detail != model.DetailNoUDPRelay {
		t.Fatalf("no relay: %+v", d)
	}
	// Stop closes flows with ReasonStopped.
	f.mu.Lock()
	f.noUDPRelay = false
	f.mu.Unlock()
	stopFlow, err := r.OpenUDP(ctx, b.ID, 53, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	waitFlowClosed(t, stopFlow, ReasonStopped)
}

func TestListeningUDP(t *testing.T) {
	// /proc/net/udp of a den: dnsmasq on 0.0.0.0:53 (07, no remote), a
	// connected socket to 8.8.8.8:53 (01) and a socket of the relay (07 but
	// connected to 127.0.0.1:5353): only the first is a bound port.
	out := `#tcp
  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 100 1 0000000000000000 100 0 0 10 0
#udp
  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  1: 00000000:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 200 2 0000000000000000 0
  2: 0100007F:A000 08080808:0035 01 00000000:00000000 00:00000000 00000000     0        0 201 2 0000000000000000 0
  3: 0100007F:A001 0100007F:14E9 07 00000000:00000000 00:00000000 00000000     0        0 202 2 0000000000000000 0
#udp6
  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  4: 00000000000000000000000001000000:14E9 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000  1000        0 300 2 0000000000000000 0
#fd
/proc/7/fd:
lrwx------ 1 root root 64 Jan  1 00:00 3 -> socket:[200]
/proc/8/fd:
lrwx------ 1 root root 64 Jan  1 00:00 3 -> socket:[100]
#comm
7 dnsmasq
8 python3
`
	got := parseProc([]byte(out)).ports()
	want := []model.ListeningPort{
		{Port: 8000, Protocol: "tcp", Address: "0.0.0.0", Process: "python3"},
		{Port: 53, Protocol: "udp", Address: "0.0.0.0", Process: "dnsmasq"},
		{Port: 5353, Protocol: "udp", Address: "::1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ports\n got %+v\nwant %+v", got, want)
	}
}
