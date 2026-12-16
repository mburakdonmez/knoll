package relay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// A relay port is public by protocol (C2): only the IP allow list and the expiry apply.
const settingRelayPorts = "relay_ports"

// Idle defaults of relay entrances without an idle_timeout_sec.
const (
	relayTCPIdle = 3600 // section 3: idle 1 h
	relayUDPIdle = 60   // R6
)

// parsePortRange reads "a-b" (1 <= a <= b <= 65535). "" is no range.
func parsePortRange(s string) (lo, hi int, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, nil
	}
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		b = a
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(a))
	hi, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || lo < 1 || hi > 65535 || lo > hi {
		return 0, 0, fmt.Errorf("relay ports %q: want a-b with 1 <= a <= b <= 65535, like 20000-20099", s)
	}
	return lo, hi, nil
}

// CheckPortRange validates a --relay-ports value.
func CheckPortRange(s string) error {
	_, _, err := parsePortRange(s)
	return err
}

// relayPorts is the range that applies: the stored value, else the flag.
func (rl *Relay) relayPorts() string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.portsStored != "" {
		return rl.portsStored
	}
	return rl.cfg.RelayPorts
}

// relayPortHost is the host name of relay port URLs (tcp://host:port).
func (rl *Relay) relayPortHost() string {
	if u, err := url.Parse(rl.cfg.PublicURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	if ip := net.ParseIP(rl.cfg.RelayPortsHost); rl.cfg.RelayPortsHost != "" && (ip == nil || !ip.IsUnspecified()) {
		return rl.cfg.RelayPortsHost
	}
	if u, err := url.Parse(rl.cfg.LocalURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "localhost"
}

// relayListener is one listening relay port.
type relayListener struct {
	id     string
	port   int
	ln     net.Listener   // tcp
	pc     net.PacketConn // udp
	cancel context.CancelFunc
	expiry *time.Timer
	done   chan struct{}
}

// relayPortSet is the listening relay ports by entrance id.
type relayPortSet struct {
	mu        sync.Mutex
	listeners map[string]*relayListener
}

// bindRelayPort listens on port of the relay host for proto.
func (rl *Relay) bindRelayPort(proto string, port int) (net.Listener, net.PacketConn, error) {
	addr := net.JoinHostPort(rl.cfg.RelayPortsHost, strconv.Itoa(port))
	if proto == model.PortProtocolUDP {
		pc, err := net.ListenPacket("udp", addr)
		return nil, pc, err
	}
	ln, err := net.Listen("tcp", addr)
	return ln, nil, err
}

// allocRelayPort binds the relay port of e: e.RelayPort, or the lowest free
// port of the range when it is 0. It sets e.RelayPort.
func (rl *Relay) allocRelayPort(ctx context.Context, e *entranceRow) (net.Listener, net.PacketConn, error) {
	lo, hi, err := parsePortRange(rl.relayPorts())
	if err != nil {
		return nil, nil, err
	}
	if lo == 0 {
		return nil, nil, &entrance.Error{Status: http.StatusConflict, ErrorDetail: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailModeOff,
			Message: "this relay has no relay ports: the relay operator sets a range with --relay-ports"}}
	}
	if e.RelayPort != 0 && (e.RelayPort < lo || e.RelayPort > hi) {
		return nil, nil, badRequestf("relay port %d is outside the range of this relay (%d-%d)", e.RelayPort, lo, hi)
	}
	rl.rports.mu.Lock()
	defer rl.rports.mu.Unlock()
	rl.rports.listeners = mapOr(rl.rports.listeners)
	used, err := rl.usedRelayPortsLocked(ctx)
	if err != nil {
		return nil, nil, err
	}
	free := func(p int) (net.Listener, net.PacketConn, bool) {
		if used[p] {
			return nil, nil, false
		}
		ln, pc, err := rl.bindRelayPort(e.Protocol, p)
		return ln, pc, err == nil
	}
	if e.RelayPort != 0 {
		if ln, pc, ok := free(e.RelayPort); ok {
			rl.rports.listeners[e.ID] = &relayListener{id: e.ID, port: e.RelayPort, ln: ln, pc: pc}
			return ln, pc, nil
		}
		ee := &entrance.Error{Status: http.StatusConflict, ErrorDetail: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailPortInUse,
			Message: fmt.Sprintf("relay port %d is in use", e.RelayPort)}}
		for p := lo; p <= hi; p++ {
			if ln, pc, ok := free(p); ok {
				closeBound(ln, pc)
				ee.SuggestedPort = p
				ee.Message += fmt.Sprintf(": port %d is free", p)
				break
			}
		}
		return nil, nil, ee
	}
	for p := lo; p <= hi; p++ {
		if ln, pc, ok := free(p); ok {
			e.RelayPort = p
			rl.rports.listeners[e.ID] = &relayListener{id: e.ID, port: p, ln: ln, pc: pc}
			return ln, pc, nil
		}
	}
	return nil, nil, &entrance.Error{Status: http.StatusConflict, ErrorDetail: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailRangeFull,
		Message: fmt.Sprintf("no free relay port in %d-%d: ask the relay operator for a larger range", lo, hi)}}
}

func mapOr(m map[string]*relayListener) map[string]*relayListener {
	if m == nil {
		return map[string]*relayListener{}
	}
	return m
}

// usedRelayPortsLocked is usedRelayPorts with rl.rports.mu held.
func (rl *Relay) usedRelayPortsLocked(ctx context.Context) (map[int]bool, error) {
	rows, err := rl.store.relayPortEntrances(ctx)
	if err != nil {
		return nil, err
	}
	used := map[int]bool{}
	for _, e := range rows {
		used[e.RelayPort] = true
	}
	rl.entr.mu.Lock()
	for _, e := range rl.entr.mem {
		if e.RelayPort > 0 {
			used[e.RelayPort] = true
		}
	}
	rl.entr.mu.Unlock()
	for _, l := range rl.rports.listeners {
		used[l.port] = true
	}
	return used, nil
}

func closeBound(ln net.Listener, pc net.PacketConn) {
	if ln != nil {
		ln.Close()
	}
	if pc != nil {
		pc.Close()
	}
}

// forgetRelayPort drops a bound port that never started (a failed create).
func (rl *Relay) forgetRelayPort(id string) {
	rl.rports.mu.Lock()
	l := rl.rports.listeners[id]
	delete(rl.rports.listeners, id)
	rl.rports.mu.Unlock()
	if l != nil && l.cancel == nil {
		closeBound(l.ln, l.pc)
	}
}

// relayPortWanted reports whether e should listen now.
func (rl *Relay) relayPortWanted(e entranceRow) bool {
	return e.Kind == model.EntranceRelayPort && e.Running && (e.Access.ExpiresAt == nil || rl.cfg.Now().Before(*e.Access.ExpiresAt))
}

// syncRelayPort starts or stops the listener of e to match its state, and
// sets the expiry timer.
func (rl *Relay) syncRelayPort(e entranceRow) {
	if e.Kind != model.EntranceRelayPort {
		return
	}
	if !rl.relayPortWanted(e) {
		rl.stopRelayPort(e.ID)
		return
	}
	rl.rports.mu.Lock()
	rl.rports.listeners = mapOr(rl.rports.listeners)
	l := rl.rports.listeners[e.ID]
	if l == nil {
		ln, pc, err := rl.bindRelayPort(e.Protocol, e.RelayPort)
		if err != nil {
			rl.rports.mu.Unlock()
			rl.runOf(e.ID).setListenError(fmt.Sprintf("listen on relay port %d: %v", e.RelayPort, err))
			return
		}
		l = &relayListener{id: e.ID, port: e.RelayPort, ln: ln, pc: pc}
		rl.rports.listeners[e.ID] = l
	}
	if l.cancel == nil {
		rl.startListenerLocked(l, e)
	}
	if l.expiry != nil {
		l.expiry.Stop()
		l.expiry = nil
	}
	if e.Access.ExpiresAt != nil {
		id := e.ID
		l.expiry = time.AfterFunc(e.Access.ExpiresAt.Sub(rl.cfg.Now()), func() { rl.stopRelayPort(id) })
	}
	rl.rports.mu.Unlock()
	rl.runOf(e.ID).setListenError("")
}

// startListenerLocked serves l. rl.rports.mu is held.
func (rl *Relay) startListenerLocked(l *relayListener, e entranceRow) {
	ctx, cancel := context.WithCancel(rl.ctx)
	l.cancel, l.done = cancel, make(chan struct{})
	id, proto := e.ID, e.Protocol
	rl.wg.Add(1)
	go func() {
		defer rl.wg.Done()
		defer close(l.done)
		if proto == model.PortProtocolUDP {
			rl.serveRelayUDP(ctx, id, l.pc)
			return
		}
		rl.serveRelayTCP(ctx, id, l.ln)
	}()
}

// stopRelayPort closes the listener of id. Open connections stay until they end.
func (rl *Relay) stopRelayPort(id string) {
	rl.rports.mu.Lock()
	l := rl.rports.listeners[id]
	delete(rl.rports.listeners, id)
	rl.rports.mu.Unlock()
	if l == nil {
		return
	}
	if l.expiry != nil {
		l.expiry.Stop()
	}
	closeBound(l.ln, l.pc)
	if l.cancel != nil {
		l.cancel()
		<-l.done
	}
}

// startRelayPorts starts the stored relay ports (New).
func (rl *Relay) startRelayPorts(ctx context.Context) error {
	rows, err := rl.store.relayPortEntrances(ctx)
	if err != nil {
		return err
	}
	for _, e := range rows {
		rl.syncRelayPort(e)
	}
	return nil
}

// stopRelayPorts closes every relay port (Close).
func (rl *Relay) stopRelayPorts() {
	rl.rports.mu.Lock()
	ids := make([]string, 0, len(rl.rports.listeners))
	for id := range rl.rports.listeners {
		ids = append(ids, id)
	}
	rl.rports.mu.Unlock()
	for _, id := range ids {
		rl.stopRelayPort(id)
	}
}

// relayPortGate checks one new connection or flow of a relay port: the
// entrance runs, the operator allows ports, the address is allowed, and
// the owner may still share it. It returns the entrance and the team limiter.
func (rl *Relay) relayPortGate(ctx context.Context, id string, peer net.Addr) (entranceRow, *teamLimiter, *entranceRun, bool) {
	e, err := rl.entranceByID(ctx, id)
	if err != nil || !rl.relayPortWanted(e) || !rl.modeAllowed(e.Kind, e.Access.Who) {
		return e, nil, nil, false
	}
	if !entrance.IPAllowed(e.Access.AllowIPs, addrIP(peer)) {
		return e, nil, nil, false
	}
	run := rl.runOf(e.ID)
	if !rl.noOwnerCheck {
		msg, err := rl.ownerMay(ctx, e, teamRow{ID: e.TeamID})
		if err != nil {
			rl.log.Error("relay port owner check failed", "err", err)
			return e, nil, nil, false
		}
		run.setError(msg)
		if msg != "" {
			return e, nil, nil, false
		}
	}
	tl, err := rl.teamLimiter(ctx, e.TeamID)
	if err != nil {
		rl.log.Error("relay port limits", "err", err)
		return e, nil, nil, false
	}
	if !tl.acquire() {
		run.limitHit(limitConnections, rl.cfg.Now())
		return e, nil, nil, false
	}
	return e, tl, run, true
}

func addrIP(a net.Addr) string {
	switch v := a.(type) {
	case *net.TCPAddr:
		return v.IP.String()
	case *net.UDPAddr:
		return v.IP.String()
	}
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

// nodePortURL is the WebSocket URL of a tunnel or UDP flow of e on its node.
func nodePortURL(e entranceRow) string {
	what := "tunnel"
	if e.Protocol == model.PortProtocolUDP {
		what = "udp"
	}
	u := fmt.Sprintf("ws://node/api/v1/dens/%s/ports/%d/%s", url.PathEscape(e.DenID), e.Port, what)
	if e.IdleTimeoutSec > 0 {
		u += "?idle=" + strconv.Itoa(e.IdleTimeoutSec)
	}
	return u
}

// nodeDial opens the WebSocket of e on its node as the owner.
func (rl *Relay) nodeDialArgs(e entranceRow, client string) (*http.Client, string, http.Header, error) {
	l := rl.getLink(nodeKey{team: e.TeamID, node: e.NodeID})
	if l == nil {
		return nil, "", nil, errors.New("node is offline")
	}
	h := http.Header{}
	setNodeHeaders(h, e.CreatedBy, e.TeamID)
	h.Set(model.HeaderClient, client)
	return &http.Client{Transport: l.transport}, nodePortURL(e), h, nil
}

// serveRelayTCP accepts the connections of a TCP relay port.
func (rl *Relay) serveRelayTCP(ctx context.Context, id string, ln net.Listener) {
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		rl.wg.Add(1)
		go func() {
			defer rl.wg.Done()
			rl.relayTCPConn(ctx, id, c)
		}()
	}
}

// relayTCPConn sends one connection of a relay port to the node.
func (rl *Relay) relayTCPConn(ctx context.Context, id string, c net.Conn) {
	e, tl, run, ok := rl.relayPortGate(ctx, id, c.RemoteAddr())
	if !ok {
		c.Close()
		return
	}
	defer tl.release()
	hc, u, h, err := rl.nodeDialArgs(e, "relay_port")
	var remote *apiclient.PortConn
	if err == nil {
		dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		remote, err = apiclient.DialPortURL(dctx, hc, u, h)
		cancel()
	}
	if err != nil {
		rl.log.Debug("relay port dial", "entrance", id, "err", err)
		c.Close()
		return
	}
	run.inflight.Add(1)
	defer run.inflight.Add(-1)
	stop := context.AfterFunc(ctx, func() { c.Close(); remote.Close() })
	defer stop()
	forward.Pipe(wrapConn(ctx, c, tl), remote, &run.bytesIn, &run.bytesOut)
}

// serveRelayUDP relays the flows of a UDP relay port.
func (rl *Relay) serveRelayUDP(ctx context.Context, id string, pc net.PacketConn) {
	e, err := rl.entranceByID(ctx, id)
	if err != nil {
		pc.Close()
		return
	}
	run := rl.runOf(id)
	idle := time.Duration(e.IdleTimeoutSec) * time.Second
	ur := &forward.UDPRelay{
		PC:   pc,
		Idle: idle,
		Out:  &run.bytesIn,
		In:   &run.bytesOut,
		Log:  rl.log,
		Accept: func(src net.Addr) bool {
			e, err := rl.entranceByID(ctx, id)
			return err == nil && entrance.IPAllowed(e.Access.AllowIPs, addrIP(src))
		},
		Dial: func(dctx context.Context) (forward.DatagramConn, error) {
			e, tl, run, ok := rl.relayPortGate(dctx, id, &net.UDPAddr{IP: net.IPv4zero})
			if !ok {
				return nil, errors.New("flow refused")
			}
			hc, u, h, err := rl.nodeDialArgs(e, "relay_port")
			var d *apiclient.UDPConn
			if err == nil {
				d, err = apiclient.DialUDPURL(dctx, hc, u, h)
			}
			if err != nil {
				tl.release()
				return nil, err
			}
			run.flows.Add(1)
			return &countedFlow{DatagramConn: wrapPacket(ctx, d, tl), done: func() { run.flows.Add(-1); tl.release() }}, nil
		},
	}
	ur.Serve(ctx)
}

// countedFlow calls done one time when the flow closes.
type countedFlow struct {
	forward.DatagramConn
	once sync.Once
	done func()
}

func (f *countedFlow) Close() error {
	err := f.DatagramConn.Close()
	f.once.Do(f.done)
	return err
}

// relayPortEntrances are the stored relay ports of every team.
func (s *store) relayPortEntrances(ctx context.Context) ([]entranceRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+entranceCols+` FROM entrances WHERE relay_port > 0 ORDER BY relay_port`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entranceRow
	for rows.Next() {
		e, err := scanEntrance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
