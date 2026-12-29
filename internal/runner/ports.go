package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// DefaultPortIdleTimeout closes port connections without traffic for this long.
const DefaultPortIdleTimeout = time.Hour

// Reasons a port connection closes before its ends close it.
const (
	ReasonDisabled = "port disabled"
	ReasonIdle     = "idle timeout"
	ReasonStopped  = "den stopped"
)

// Kinds of port connections.
const (
	PortTunnel = "tunnel"
	PortHTTP   = "http"
	PortUDP    = "udp" // one UDP flow
)

const maxPortName = 64

type portKey struct {
	den   string
	port  int
	proto string
}

// portConns tracks the open connections of every den port, and the speaker connections (port 0, see soundProto).
type portConns struct {
	mu    sync.Mutex
	conns map[portKey]map[*portConn]struct{}
	wake  chan struct{} // an added conn may have a shorter idle timeout
}

// PortConn is an open connection to a den port. Done closes when it
// closes; Reason says why the node closed it ("" after Close).
type PortConn interface {
	backend.Conn
	Done() <-chan struct{}
	Reason() string
}

type portConn struct {
	backend.Conn                      // TCP; nil for a UDP flow
	dg           backend.DatagramConn // UDP
	key          portKey
	kind         string
	owner        *portConns
	idle         time.Duration // 0: the node default
	last         atomic.Int64  // unix nanoseconds of the last byte
	done         chan struct{}
	once         sync.Once
	reason       atomic.Value // string
}

func (c *portConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *portConn) ReadDatagram(p []byte) (int, error) {
	n, err := c.dg.ReadDatagram(p)
	if err == nil {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c *portConn) WriteDatagram(p []byte) error {
	err := c.dg.WriteDatagram(p)
	if err == nil {
		c.last.Store(time.Now().UnixNano())
	}
	return err
}

func (c *portConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// Close closes the connection and forgets it.
func (c *portConn) Close() error { c.shut(""); return nil }

// Done closes when the connection is closed.
func (c *portConn) Done() <-chan struct{} { return c.done }

// Reason is why the node closed the connection; "" after a normal Close.
func (c *portConn) Reason() string {
	s, _ := c.reason.Load().(string)
	return s
}

func (c *portConn) shut(reason string) {
	c.once.Do(func() {
		c.reason.Store(reason)
		c.owner.remove(c)
		if c.dg != nil {
			_ = c.dg.Close()
		} else {
			_ = c.Conn.Close()
		}
		close(c.done)
	})
}

func (pc *portConns) add(c *portConn) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.conns == nil {
		pc.conns = map[portKey]map[*portConn]struct{}{}
	}
	m := pc.conns[c.key]
	if m == nil {
		m = map[*portConn]struct{}{}
		pc.conns[c.key] = m
	}
	m[c] = struct{}{}
	if c.idle > 0 && pc.wake != nil {
		select {
		case pc.wake <- struct{}{}:
		default:
		}
	}
}

func (pc *portConns) remove(c *portConn) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if m := pc.conns[c.key]; m != nil {
		delete(m, c)
		if len(m) == 0 {
			delete(pc.conns, c.key)
		}
	}
}

func (pc *portConns) count(k portKey) int {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return len(pc.conns[k])
}

// perDen counts the open connections of each den, over all its ports.
func (pc *portConns) perDen() map[string]int {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	out := map[string]int{}
	for k, m := range pc.conns {
		if k.port != 0 { // not the sound
			out[k.den] += len(m)
		}
	}
	return out
}

// matching returns the connections of den (port 0: every port) of proto
// ("" any) and kind ("" any).
func (pc *portConns) matching(den string, port int, proto, kind string) []*portConn {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	var out []*portConn
	for k, m := range pc.conns {
		if den != "" && k.den != den || port != 0 && k.port != port || proto != "" && k.proto != proto {
			continue
		}
		for c := range m {
			if kind == "" || c.kind == kind {
				out = append(out, c)
			}
		}
	}
	return out
}

// idle returns the connections without traffic for their idle timeout
// (def for those without one; 0: never), and the smallest timeout in use.
func (pc *portConns) idle(now time.Time, def time.Duration) (out []*portConn, smallest time.Duration) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	smallest = def
	for _, m := range pc.conns {
		for c := range m {
			d := def
			if c.idle > 0 {
				d = c.idle
			}
			if d == 0 {
				continue
			}
			if smallest == 0 || d < smallest {
				smallest = d
			}
			if c.last.Load() < now.Add(-d).UnixNano() {
				out = append(out, c)
			}
		}
	}
	return out, smallest
}

// closePortConns closes the open connections of a den port (0: all
// ports) of proto ("" any) and kind ("" any).
func (r *Runner) closePortConns(den string, port int, proto, kind, reason string) {
	for _, c := range r.portConns.matching(den, port, proto, kind) {
		c.shut(reason)
	}
}

// PortIdleTimeout is the idle timeout of port connections; 0 means none.
func (r *Runner) PortIdleTimeout() time.Duration {
	if r.cfg.PortIdleTimeout < 0 {
		return 0
	}
	if r.cfg.PortIdleTimeout == 0 {
		return DefaultPortIdleTimeout
	}
	return r.cfg.PortIdleTimeout
}

// watchIdlePorts closes port connections without traffic for their idle
// timeout. The tick is min(smallest idle/4, 30 s).
func (r *Runner) watchIdlePorts() {
	def := r.PortIdleTimeout()
	r.portConns.mu.Lock()
	r.portConns.wake = make(chan struct{}, 1)
	wake := r.portConns.wake
	r.portConns.mu.Unlock()
	tickOf := func(smallest time.Duration) time.Duration {
		if smallest == 0 {
			return 30 * time.Second
		}
		return max(min(smallest/4, 30*time.Second), 10*time.Millisecond)
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		_, smallest := r.portConns.idle(time.Now(), def)
		t := time.NewTimer(tickOf(smallest))
		defer t.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-wake:
			case <-t.C:
			}
			var shut []*portConn
			shut, smallest = r.portConns.idle(time.Now(), def)
			for _, c := range shut {
				c.shut(ReasonIdle)
			}
			t.Reset(tickOf(smallest))
		}
	}()
}

func validPort(port int) error {
	if port < 1 || port > 65535 {
		return badRequest("port must be a number from 1 to 65535 (got %d)", port)
	}
	return nil
}

// portProtocol checks a protocol; "" is tcp.
func portProtocol(protocol string) (string, error) {
	switch protocol {
	case "", model.PortProtocolTCP:
		return model.PortProtocolTCP, nil
	case model.PortProtocolUDP:
		return model.PortProtocolUDP, nil
	}
	return "", badRequest("protocol must be tcp or udp (got %q)", protocol)
}

// portName trims a port name and checks it.
func portName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if len([]rune(name)) > maxPortName || strings.ContainsFunc(name, unicode.IsControl) {
		return "", badRequest("name must be at most %d characters without control characters", maxPortName)
	}
	return name, nil
}

// Ports returns the ports of a den (TCP, then UDP) with their open
// connection or flow counts.
func (r *Runner) Ports(ctx context.Context, id string) ([]model.Port, error) {
	rec, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	ps, err := r.store.Ports(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	for i := range ps {
		ps[i].Connections = r.portConns.count(portKey{rec.ID, ps[i].Port, ps[i].Protocol})
	}
	return ps, nil
}

// SetPort adds or changes a port of a den. createdBy is recorded on a
// new port. Disabling a port closes its open connections at once, also for a den elsewhere.
func (r *Runner) SetPort(ctx context.Context, id string, port int, protocol string, req model.PortRequest, createdBy string) (model.Port, error) {
	if err := validPort(port); err != nil {
		return model.Port{}, err
	}
	protocol, err := portProtocol(protocol)
	if err != nil {
		return model.Port{}, err
	}
	if protocol == model.PortProtocolUDP && req.HTTP != nil && *req.HTTP {
		return model.Port{}, badRequest("HTTP needs a TCP port")
	}
	if req.Name != nil {
		name, err := portName(*req.Name)
		if err != nil {
			return model.Port{}, err
		}
		req.Name = &name
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.Port{}, err
	}
	if err := r.notSnapshotting(rec.ID, true); err != nil {
		return model.Port{}, err
	}
	unlock, err := r.lockFor(ctx, rec.ID)
	if err != nil {
		return model.Port{}, err
	}
	defer unlock()
	p, err := r.store.Port(ctx, rec.ID, port, protocol)
	if disables := err == nil && req.Enabled != nil && !*req.Enabled; rec.EngineOther && !disables {
		return model.Port{}, engineOther(rec)
	}
	if errors.Is(err, store.ErrPortNotFound) {
		p = model.Port{Port: port, Protocol: protocol, Enabled: true, CreatedBy: createdBy, CreatedAt: time.Now().UTC()}
	} else if err != nil {
		return model.Port{}, err
	}
	if req.Name != nil {
		p.Name = *req.Name
	}
	if req.HTTP != nil {
		p.HTTP = *req.HTTP
	}
	if req.Enabled != nil {
		p.Enabled = *req.Enabled
	}
	if err := r.store.PutPort(ctx, rec.ID, p); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.Port{}, notFound("no den %q on this node", id)
		}
		return model.Port{}, err
	}
	switch {
	case !p.Enabled:
		r.closePortConns(rec.ID, port, protocol, "", ReasonDisabled)
	case !p.HTTP:
		r.closePortConns(rec.ID, port, protocol, PortHTTP, ReasonDisabled)
	}
	p.Connections = r.portConns.count(portKey{rec.ID, port, protocol})
	r.kickEntrances(rec.ID)
	return p, nil
}

// DeletePort removes a port of a den and closes its connections, also for a den elsewhere.
func (r *Runner) DeletePort(ctx context.Context, id string, port int, protocol string) error {
	if err := validPort(port); err != nil {
		return err
	}
	protocol, err := portProtocol(protocol)
	if err != nil {
		return err
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return err
	}
	if err := r.notSnapshotting(rec.ID, true); err != nil {
		return err
	}
	unlock, err := r.lockFor(ctx, rec.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.store.DeletePort(ctx, rec.ID, port, protocol); err != nil {
		if errors.Is(err, store.ErrPortNotFound) {
			return notFound("den %s has no %s port %d", rec.Name, protocol, port)
		}
		return err
	}
	r.closePortConns(rec.ID, port, protocol, "", ReasonDisabled)
	r.kickEntrances(rec.ID)
	return nil
}

// CheckPort reports whether the caller may use an enabled port of kind now.
// It reads only the store, so the HTTP proxy calls it on every request.
func (r *Runner) CheckPort(ctx context.Context, id string, port int, protocol, kind string) error {
	if err := validPort(port); err != nil {
		return err
	}
	protocol, err := portProtocol(protocol)
	if err != nil {
		return err
	}
	if !model.ValidDenID(id) {
		return notFound("no den %q on this node", id)
	}
	rec, err := r.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !visible(ctx, rec) {
		return notFound("no den %q on this node", id)
	} else if err != nil {
		return err
	}
	p, err := r.store.Port(ctx, rec.ID, port, protocol)
	switch {
	case errors.Is(err, store.ErrPortNotFound) || err == nil && !p.Enabled:
		if protocol == model.PortProtocolUDP {
			return conflict("UDP port %d is not enabled on den %s", port, rec.Name)
		}
		return conflict("port %d is not enabled on den %s", port, rec.Name)
	case err != nil:
		return err
	case kind == PortHTTP && !p.HTTP:
		return conflict("port %d of den %s is not marked HTTP", port, rec.Name)
	}
	return nil
}

// OpenPort connects to an enabled TCP port of a running den. kind is
// PortTunnel or PortHTTP (the port must be marked HTTP). idle closes the
// connection without traffic (0: the node default).
func (r *Runner) OpenPort(ctx context.Context, id string, port int, kind string, idle time.Duration) (PortConn, error) {
	if err := r.CheckPort(ctx, id, port, model.PortProtocolTCP, kind); err != nil {
		return nil, err
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return nil, err
	}
	conn, err := be.Forward(ctx, rec.ContainerID, port)
	switch {
	case errors.Is(err, backend.ErrRefused):
		return nil, errorf(model.ErrUnavailable, "nothing listens on port %d in den %s", port, rec.Name)
	case errors.Is(err, backend.ErrNoRelay):
		return nil, conflict("den %s cannot forward ports: %v", rec.Name, err)
	case errors.Is(err, backend.ErrNotRunning):
		return nil, conflict("den %s is not running", rec.Name)
	case err != nil:
		return nil, errorf(model.ErrUnavailable, "port %d of den %s is not reachable: %v", port, rec.Name, err)
	}
	c := &portConn{Conn: conn, key: portKey{rec.ID, port, model.PortProtocolTCP}, kind: kind, idle: idle, owner: &r.portConns, done: make(chan struct{})}
	if err := r.trackPortConn(ctx, id, rec.ID, c); err != nil {
		return nil, err
	}
	return c, nil
}

// UDPConn is one open UDP flow to a den port. Done and Reason as PortConn.
type UDPConn interface {
	backend.DatagramConn
	Done() <-chan struct{}
	Reason() string
}

// OpenUDP opens a UDP flow to an enabled UDP port of a running den.
// idle closes the flow without traffic (0: the node default).
func (r *Runner) OpenUDP(ctx context.Context, id string, port int, idle time.Duration) (UDPConn, error) {
	if err := r.CheckPort(ctx, id, port, model.PortProtocolUDP, PortUDP); err != nil {
		return nil, err
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return nil, err
	}
	dg, err := be.ForwardUDP(ctx, rec.ContainerID, port)
	switch {
	case errors.Is(err, backend.ErrNoUDPRelay):
		return nil, &Error{Code: model.ErrConflict, Detail: model.DetailNoUDPRelay,
			Message: fmt.Sprintf("den %s has no perl or python3: UDP needs one of them", rec.Name)}
	case errors.Is(err, backend.ErrNotRunning):
		return nil, conflict("den %s is not running", rec.Name)
	case err != nil:
		return nil, errorf(model.ErrUnavailable, "UDP port %d of den %s is not reachable: %v", port, rec.Name, err)
	}
	c := &portConn{dg: dg, key: portKey{rec.ID, port, model.PortProtocolUDP}, kind: PortUDP, idle: idle, owner: &r.portConns, done: make(chan struct{})}
	if err := r.trackPortConn(ctx, id, rec.ID, c); err != nil {
		return nil, err
	}
	return c, nil
}

// trackPortConn adds an opened connection; a disable that raced with the
// dial still closes it.
func (r *Runner) trackPortConn(ctx context.Context, id, recID string, c *portConn) error {
	c.last.Store(time.Now().UnixNano())
	r.portConns.add(c)
	if err := r.CheckPort(ctx, id, c.key.port, c.key.proto, c.kind); err != nil {
		c.shut(ReasonDisabled)
		return err
	}
	r.touch(recID)
	return nil
}

// fillPorts sets Den.Ports and Den.UDPPorts (the enabled ports) of every record.
func (r *Runner) fillPorts(ctx context.Context, recs []store.Record) error {
	ports, err := r.store.EnabledPorts(ctx)
	if err != nil {
		return err
	}
	for i := range recs {
		e := ports[recs[i].ID]
		recs[i].Ports, recs[i].UDPPorts = e.TCP, e.UDP
	}
	return nil
}

// listeningScript prints the TCP and UDP tables, the socket fds and the
// command names of the den's processes. It needs no program but sh.
const listeningScript = `echo '#tcp'; cat /proc/net/tcp 2>/dev/null; echo '#tcp6'; cat /proc/net/tcp6 2>/dev/null
echo '#udp'; cat /proc/net/udp 2>/dev/null; echo '#udp6'; cat /proc/net/udp6 2>/dev/null
echo '#fd'; ls -l /proc/[0-9]*/fd 2>/dev/null
echo '#comm'; for f in /proc/[0-9]*/comm; do read -r c < "$f" 2>/dev/null && echo "${f#/proc/} $c"; done; exit 0`

// Listening returns the TCP ports with a listening socket in a running
// den; all adds the bound UDP ports.
func (r *Runner) Listening(ctx context.Context, id string, all bool) ([]model.ListeningPort, error) {
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &capped{max: maxExecOutput}
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
		Cmd: []string{"/bin/sh", "-c", listeningScript}, User: "0", Stdout: out, Timeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, errorf(model.ErrInternal, "listing the ports of den %s failed (exit %d)", rec.Name, res.ExitCode)
	}
	info := parseProc(out.buf.Bytes())
	if !all {
		info.socks = slices.DeleteFunc(info.socks, func(s procSock) bool { return s.proto != model.PortProtocolTCP })
	}
	// gVisor lets only the owner (or CAP_SYS_PTRACE) read the fds of a process.
	for _, uid := range info.unresolvedUIDs() {
		fds := &capped{max: maxExecOutput}
		if _, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
			Cmd: []string{"/bin/sh", "-c", "ls -l /proc/[0-9]*/fd 2>/dev/null; exit 0"}, User: uid, Stdout: fds, Timeout: 30 * time.Second,
		}); err == nil {
			info.scan(fds.buf.Bytes(), "fd")
		}
	}
	return info.ports(), nil
}

// procInfo is what listeningScript shows: listening sockets, socket fds
// of processes and command names.
type procInfo struct {
	socks    []procSock
	inodePID map[string]string
	comm     map[string]string
}

type procSock struct {
	proto string
	port  int
	addr  string
	uid   string
	inode string
}

func parseProc(data []byte) *procInfo {
	p := &procInfo{inodePID: map[string]string{}, comm: map[string]string{}}
	p.scan(data, "")
	return p
}

// scan reads lines of the sections of listeningScript (section: the start one).
func (p *procInfo) scan(data []byte, section string) {
	pid := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "#") {
			section = line[1:]
			continue
		}
		switch section {
		case "tcp", "tcp6", "udp", "udp6":
			f := strings.Fields(line)
			udp := strings.HasPrefix(section, "udp")
			// 0A: TCP LISTEN. A bound UDP socket is 07 with no remote address.
			if len(f) < 10 || !udp && f[3] != "0A" || udp && (f[3] != "07" || strings.Trim(f[2], "0:") != "") {
				continue
			}
			host, portHex, ok := strings.Cut(f[1], ":")
			if !ok {
				continue
			}
			port, err := strconv.ParseUint(portHex, 16, 16)
			if err != nil || port == 0 {
				continue
			}
			proto := model.PortProtocolTCP
			if udp {
				proto = model.PortProtocolUDP
			}
			p.socks = append(p.socks, procSock{proto: proto, port: int(port), addr: procAddr(host), uid: f[7], inode: f[9]})
		case "fd":
			if strings.HasPrefix(line, "/proc/") && strings.HasSuffix(line, ":") {
				pid = strings.TrimSuffix(strings.TrimPrefix(line, "/proc/"), "/fd:")
				continue
			}
			if _, target, ok := strings.Cut(line, " -> socket:["); ok {
				p.inodePID[strings.TrimSuffix(target, "]")] = pid
			}
		case "comm":
			who, rest, ok := strings.Cut(line, " ")
			if ok {
				p.comm[strings.TrimSuffix(who, "/comm")] = strings.TrimSpace(rest)
			}
		}
	}
}

// unresolvedUIDs are the owners of listening sockets without a known process.
func (p *procInfo) unresolvedUIDs() []string {
	var out []string
	for _, s := range p.socks {
		if _, ok := p.inodePID[s.inode]; !ok && s.uid != "0" && !slices.Contains(out, s.uid) {
			out = append(out, s.uid)
		}
	}
	return out
}

// ports is one entry per protocol and port: a wildcard address wins, then a
// known process. TCP comes first, then UDP, each ascending.
func (p *procInfo) ports() []model.ListeningPort {
	type key struct {
		proto string
		port  int
	}
	byPort := map[key]model.ListeningPort{}
	for _, s := range p.socks {
		lp := model.ListeningPort{Port: s.port, Protocol: s.proto, Address: s.addr, Process: p.comm[p.inodePID[s.inode]]}
		k := key{s.proto, s.port}
		cur, seen := byPort[k]
		if !seen || !anyAddr(cur.Address) && anyAddr(lp.Address) || cur.Process == "" && lp.Process != "" && anyAddr(cur.Address) == anyAddr(lp.Address) {
			byPort[k] = lp
		}
	}
	out := make([]model.ListeningPort, 0, len(byPort))
	for _, lp := range byPort {
		out = append(out, lp)
	}
	slices.SortFunc(out, func(a, b model.ListeningPort) int {
		if c := strings.Compare(a.Protocol, b.Protocol); c != 0 {
			return c
		}
		return a.Port - b.Port
	})
	return out
}

func anyAddr(a string) bool { return a == "0.0.0.0" || a == "::" }

// procAddr turns a /proc/net/tcp address (32-bit words in host order,
// little-endian on every engine Knoll supports) into text.
func procAddr(h string) string {
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != 4 && len(b) != 16 {
		return h
	}
	for i := 0; i+4 <= len(b); i += 4 {
		b[i], b[i+1], b[i+2], b[i+3] = b[i+3], b[i+2], b[i+1], b[i]
	}
	ip := net.IP(b)
	if v4 := ip.To4(); v4 != nil && len(b) == 16 && !ip.Equal(net.IPv6zero) && !ip.Equal(net.IPv6loopback) {
		return v4.String()
	}
	return ip.String()
}
