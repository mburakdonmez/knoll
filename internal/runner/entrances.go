package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// EntranceRelay reaches the relay of a node link for den entrances. The
// server implements it.
type EntranceRelay interface {
	// Dial opens a TCP connection to the target of entrance eid through the
	// relay of linkID. idleSec > 0 is the idle timeout on the target node.
	Dial(ctx context.Context, linkID, eid string, idleSec int) (backend.Conn, error)
	// DialUDP opens one UDP flow to the target of entrance eid.
	DialUDP(ctx context.Context, linkID, eid string, idleSec int) (backend.DatagramConn, error)
	// Check asks the relay of linkID whether the entrances ids may still run.
	Check(ctx context.Context, linkID string, ids []string) (model.EntranceCheckResponse, error)
}

// Times of den entrances. Tests shorten them.
var (
	// entranceTick is the interval of the entrance pass, and the wait
	// before a dead listener starts again (the poll interval of hub forwards).
	entranceTick = 3 * time.Second
	// entranceCheckEvery is the interval of the permission check at the relay.
	entranceCheckEvery = 15 * time.Second
	// entranceHoldGrace ends an entrance with hold that has no hold socket.
	entranceHoldGrace = 30 * time.Second
)

// entranceRead runs after an entrance pass read the dens of an entrance and before it decides. Tests delete a den in it.
var entranceRead = func(string) {}

const (
	entranceDialTimeout = 30 * time.Second // the handoff wait of the listener
	entrancePortWindow  = 100              // automatic ports: the target port and the next 100
	entranceUDPIdleSec  = 60               // C3: the UDP flow idle default
	maxEntranceIdleSec  = 86400
	msgEntranceRelay    = "access and route are for relay entrances"
	msgEntranceNoRelay  = "a den on another node needs the relay"
)

var entranceIDRe = regexp.MustCompile(`^be_[0-9a-f]{12}$`)

// EntranceGrantMissing is the answer to a create through a link without a
// relay grant: the relay is older than the node.
func EntranceGrantMissing() error {
	return &Error{Code: model.ErrForbidden,
		Message: "Update the relay to Knoll v" + model.NodeFeatureSince[model.FeatureEntrances] + " for den entrances"}
}

// entrance is one den entrance: a port in the listen den B that goes
// to a port of the target den A. The fields that change (Bind, Port,
// Running, IdleSec, the mode and the live state) change under Runner.ents.mu.
type entrance struct {
	store.Entrance
	persistent bool
	hold       bool // ephemeral: ends with its hold sockets
	holds      int
	holdTimer  *time.Timer
	ended      chan struct{} // closes when the entrance ends

	op sync.Mutex // one start, stop, change or delete at a time

	listenName, targetName string
	state, message         string
	ln                     backend.Listener
	udp                    *forward.UDPRelay
	conns                  map[io.Closer]struct{}
	active                 int       // TCP connections in flight
	retryAt                time.Time // a dead listener starts again after this
	kicks                  int       // kickEntrances calls for this entrance
	targetDeletes          int       // deletes of the target den (entrancesDenDeleted)
	gone                   bool

	bytesIn, bytesOut atomic.Int64
}

// setConfig takes the fields of c that a change may set. Call it with
// ents.mu and e.op held.
func (e *entrance) setConfig(c store.Entrance) {
	e.Bind, e.Port, e.Running, e.IdleSec = c.Bind, c.Port, c.Running, c.IdleSec
}

// entrances are the den entrances of the runner.
type entrances struct {
	mu      sync.Mutex
	byID    map[string]*entrance
	closed  bool
	wake    chan struct{}
	pending []entranceLog // written after mu is released
}

type entranceLog struct {
	e   model.ActivityEvent
	err error
}

func (r *Runner) initEntrances() {
	r.ents.byID = map[string]*entrance{}
	r.ents.wake = make(chan struct{}, 1)
}

// unlockEntrances releases ents.mu and writes the activity of the change.
func (r *Runner) unlockEntrances() {
	logs := r.ents.pending
	r.ents.pending = nil
	r.ents.mu.Unlock()
	for _, l := range logs {
		r.LogEvent(l.e, l.err)
	}
}

// kickEntrances starts an entrance pass now. A dead listener of den
// id ("" every den) starts again without its wait.
func (r *Runner) kickEntrances(id string) {
	r.ents.mu.Lock()
	for _, e := range r.ents.byID {
		if id == "" || e.ListenDen == id || e.TargetDen == id {
			e.retryAt = time.Time{}
			e.kicks++
		}
	}
	r.ents.mu.Unlock()
	select {
	case r.ents.wake <- struct{}{}:
	default:
	}
}

// loadEntrances reads the persistent entrances. The first pass starts them.
func (r *Runner) loadEntrances(ctx context.Context) {
	ses, err := r.store.Entrances(ctx)
	if err != nil {
		r.log.Warn("cannot read the den entrances", "err", err)
		return
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	for _, se := range ses {
		e := &entrance{Entrance: se, persistent: true, ended: make(chan struct{}), conns: map[io.Closer]struct{}{}, state: model.ForwardStopped}
		if se.Running {
			e.state, e.message = model.ForwardWaiting, "Checking the den"
		}
		r.ents.byID[e.ID] = e
	}
}

// watchEntrances runs the entrance pass every entranceTick (and on a kick),
// and the permission check every entranceCheckEvery.
func (r *Runner) watchEntrances() {
	r.wg.Add(2)
	go func() {
		defer r.wg.Done()
		t := time.NewTicker(entranceTick)
		defer t.Stop()
		for {
			r.syncEntrances()
			select {
			case <-r.ctx.Done():
				return
			case <-t.C:
			case <-r.ents.wake:
			}
		}
	}()
	go func() {
		defer r.wg.Done()
		t := time.NewTicker(entranceCheckEvery)
		defer t.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-t.C:
				r.checkEntrances()
			}
		}
	}()
}

// closeEntrances ends every listener at Close. Persistent entrances start
// again with the next runner.
func (r *Runner) closeEntrances() {
	r.ents.mu.Lock()
	r.ents.closed = true
	var closers []io.Closer
	for _, e := range r.ents.byID {
		closers = append(closers, r.detachEntranceLocked(e)...)
		if e.holdTimer != nil {
			e.holdTimer.Stop()
		}
	}
	r.ents.mu.Unlock()
	closeAll(closers)
}

func closeAll(cs []io.Closer) {
	for _, c := range cs {
		_ = c.Close()
	}
}

// detachEntranceLocked takes the listener and the connections of e. The caller
// closes them after it releases ents.mu.
func (r *Runner) detachEntranceLocked(e *entrance) []io.Closer {
	var out []io.Closer
	if e.ln != nil {
		out = append(out, e.ln)
		e.ln, e.udp = nil, nil
	}
	for c := range e.conns {
		out = append(out, c)
	}
	clear(e.conns)
	return out
}

// setStateLocked moves e to state and message and queues the activity of
// the change: entrance.start, entrance.stop or entrance.error.
func (r *Runner) setStateLocked(caller activity.Caller, e *entrance, state, msg string) {
	old := e.state
	if old == state && e.message == msg {
		return
	}
	e.state, e.message = state, msg
	switch {
	case state == model.ForwardError:
		r.queueEntranceLog(caller, e, "entrance.error", "An entrance failed: "+msg, errors.New(msg))
	case state == model.ForwardListening && old != model.ForwardListening:
		r.queueEntranceLog(caller, e, "entrance.start", "Started an entrance: "+e.describe(), nil)
	case state == model.ForwardStopped && old != model.ForwardStopped,
		state == model.ForwardWaiting && old == model.ForwardListening:
		text := "Stopped an entrance: " + e.describe()
		if msg != "" {
			text += ". " + msg
		}
		r.queueEntranceLog(caller, e, "entrance.stop", text, nil)
	}
}

// queueEntranceLog queues an event in the log of the listen den, and of
// the target den when it is on this node. Call it with ents.mu held.
func (r *Runner) queueEntranceLog(caller activity.Caller, e *entrance, action, text string, err error) {
	ids := []string{e.ListenDen}
	if e.TargetNode == "" && e.TargetDen != e.ListenDen {
		ids = append(ids, e.TargetDen)
	}
	for _, id := range ids {
		ev := caller.Event(id, model.ActivityGroupPorts, action)
		ev.Target, ev.Text = e.ID, text
		ev.Details = map[string]any{"entrance": e.ID, "port": e.Port, "protocol": e.Protocol, "bind": e.Bind,
			"den": e.TargetDen, "remote_port": e.TargetPort, "listen_den": e.ListenDen}
		if e.TargetNode != "" {
			ev.Details["node"] = e.TargetNode
		}
		r.ents.pending = append(r.ents.pending, entranceLog{ev, err})
	}
}

// describe is "port 5433 in den app to port 5432 of den db". Call it
// with ents.mu held.
func (e *entrance) describe() string {
	listen := e.listenName
	if listen == "" {
		listen = e.ListenDen
	}
	to := "den " + e.targetName
	switch {
	case e.TargetNode != "":
		to = fmt.Sprintf("den %s on node %s", e.TargetDen, e.TargetNode)
	case e.targetName == "":
		to = "den " + e.TargetDen
	}
	return fmt.Sprintf("%s in den %s to %s of %s", entrancePortText(e.Protocol, e.Port), listen, entrancePortText(e.Protocol, e.TargetPort), to)
}

func entrancePortText(proto string, port int) string {
	if proto == model.PortProtocolUDP {
		return "UDP port " + strconv.Itoa(port)
	}
	return "port " + strconv.Itoa(port)
}

// viewLocked is e as the Node API answers. names maps den ids to names.
func (r *Runner) viewLocked(e *entrance, names map[string]string) model.Entrance {
	mode := model.ForwardEphemeral
	if e.persistent {
		mode = model.ForwardPersistent
	}
	v := model.Entrance{
		ID: e.ID, Kind: model.EntranceDen, Node: e.TargetNode, Den: e.TargetDen, RemotePort: e.TargetPort,
		Protocol: e.Protocol, Bind: e.Bind, Port: e.Port, ListenDen: e.ListenDen, Mode: mode,
		State: e.state, Message: e.message, IdleTimeoutSec: e.IdleSec, Connections: e.active,
		BytesIn: e.bytesIn.Load(), BytesOut: e.bytesOut.Load(), CreatedBy: e.Client, CreatedAt: e.CreatedAt,
	}
	if e.udp != nil {
		v.Flows = e.udp.Flows()
	}
	v.ListenDenName = names[e.ListenDen]
	if e.TargetNode == "" {
		v.DenName = names[e.TargetDen]
	}
	return v
}

// visibleRec returns a den of this node that the caller of ctx sees. It
// reads only the store.
func (r *Runner) visibleRec(ctx context.Context, id string) (store.Record, error) {
	if !model.ValidDenID(id) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	rec, err := r.store.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && !visible(ctx, rec) {
		return store.Record{}, notFound("no den %q on this node", id)
	}
	return rec, err
}

// Entrances returns the den entrances of this node that the caller sees.
func (r *Runner) Entrances(ctx context.Context) ([]model.Entrance, error) {
	return r.listEntrances(ctx, "")
}

// DenEntrances returns the entrances whose listen den is id.
func (r *Runner) DenEntrances(ctx context.Context, id string) ([]model.Entrance, error) {
	rec, err := r.visibleRec(ctx, id)
	if err != nil {
		return nil, err
	}
	return r.listEntrances(ctx, rec.ID)
}

func (r *Runner) listEntrances(ctx context.Context, listen string) ([]model.Entrance, error) {
	recs, err := r.store.List(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	seen := map[string]bool{}
	for _, rec := range recs {
		names[rec.ID] = rec.Name
		seen[rec.ID] = visible(ctx, rec)
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	out := []model.Entrance{}
	for _, e := range r.ents.byID {
		if seen[e.ListenDen] && (listen == "" || e.ListenDen == listen) {
			out = append(out, r.viewLocked(e, names))
		}
	}
	slices.SortFunc(out, func(a, b model.Entrance) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// entranceBind checks the address of a listener in a den; "" is 127.0.0.1.
func entranceBind(bind string) (string, error) {
	switch {
	case bind == "", bind == "localhost":
		return model.DefaultForwardBind, nil
	case net.ParseIP(bind) != nil:
		return bind, nil
	}
	return "", badRequest("bind must be an IP address in the den (got %q)", bind)
}

func entranceMode(mode string) (string, error) {
	switch mode {
	case "", model.ForwardEphemeral:
		return model.ForwardEphemeral, nil
	case model.ForwardPersistent:
		return model.ForwardPersistent, nil
	}
	return "", badRequest("mode %q: use persistent or ephemeral", mode)
}

// entranceIdle checks an idle timeout; 0 is the default of the protocol.
func (r *Runner) entranceIdle(proto string, sec int) (int, error) {
	if sec < 0 || sec > maxEntranceIdleSec {
		return 0, badRequest("idle_timeout_sec must be from 0 to %d (got %d)", maxEntranceIdleSec, sec)
	}
	switch {
	case sec > 0:
		return sec, nil
	case proto == model.PortProtocolUDP:
		return entranceUDPIdleSec, nil
	}
	return int(r.PortIdleTimeout() / time.Second), nil
}

// entranceClient is the client of a create: ui, cli, mcp or api.
func entranceClient(ctx context.Context, by string) string {
	for _, c := range []string{by, activity.CallerFrom(ctx).Actor.Client} {
		switch c {
		case model.ForwardByUI, model.ForwardByCLI, model.ForwardByMCP, "api":
			return c
		}
	}
	return "api"
}

// targetPortOff says why the port of a target den on this node cannot
// take an entrance, or "" when it is enabled.
func (r *Runner) targetPortOff(ctx context.Context, target store.Record, port int, proto string) (string, error) {
	p, err := r.store.Port(ctx, target.ID, port, proto)
	switch {
	case errors.Is(err, store.ErrPortNotFound) || err == nil && !p.Enabled:
		if proto == model.PortProtocolUDP {
			return fmt.Sprintf("enable UDP port %d on den %s first", port, target.Name), nil
		}
		return fmt.Sprintf("enable port %d on den %s first", port, target.Name), nil
	case err != nil:
		return "", err
	}
	return "", nil
}

// entrancePortError is 409 port_in_use with a free port to suggest.
type entrancePortError struct {
	err       *Error
	suggested int
}

func (e *entrancePortError) Error() string { return e.err.Message }
func (e *entrancePortError) Unwrap() error { return e.err }

// ErrorDetail is the JSON error body with the suggested port.
func (e *entrancePortError) ErrorDetail() model.ErrorDetail {
	d := ErrorDetail(e.err)
	d.SuggestedPort = e.suggested
	return d
}

// usedPorts are the ports of proto with a socket in den rec. A den
// that cannot list them shows none: the listener then reports a taken port.
func (r *Runner) usedPorts(ctx context.Context, rec store.Record, proto string) map[int]bool {
	used := map[int]bool{}
	ls, err := r.Listening(ctx, rec.ID, true)
	if err != nil {
		r.log.Debug("list the ports of a listen den", "den", rec.ID, "err", err)
	}
	for _, l := range ls {
		if l.Protocol == proto {
			used[l.Port] = true
		}
	}
	return used
}

// takePortLocked picks the port of e in its listen den: want, or with
// want 0 the target port when free, else the next free one. Call it with
// ents.mu held.
func (r *Runner) takePortLocked(e *entrance, want int, used map[int]bool) (int, error) {
	inUse := func(p int) bool {
		if used[p] {
			return true
		}
		for _, o := range r.ents.byID {
			if o != e && !o.gone && o.ListenDen == e.ListenDen && o.Protocol == e.Protocol && o.Port == p {
				return true
			}
		}
		return false
	}
	if want != 0 {
		if !inUse(want) {
			return want, nil
		}
		return 0, r.portInUseLocked(e, want, inUse)
	}
	last := min(e.TargetPort+entrancePortWindow, 65535)
	for p := e.TargetPort; p <= last; p++ {
		if !inUse(p) {
			return p, nil
		}
	}
	return 0, conflict("no free port from %d to %d in den %s", e.TargetPort, last, e.listenName)
}

func (r *Runner) portInUseLocked(e *entrance, port int, inUse func(int) bool) error {
	pe := &entrancePortError{err: &Error{Code: model.ErrConflict, Detail: model.DetailPortInUse,
		Message: fmt.Sprintf("port %d is in use in den %s", port, e.listenName)}}
	for p := port + 1; p <= min(port+entrancePortWindow, 65535); p++ {
		if !inUse(p) {
			pe.suggested = p
			pe.err.Message += fmt.Sprintf(". Port %d is free", p)
			break
		}
	}
	return pe
}

// listenEntrance starts the listener of e in its listen den. waiting is
// set (and err nil) when the den does not run. Call it with e.op held.
func (r *Runner) listenEntrance(ctx context.Context, e *entrance) (waiting string, err error) {
	rec, err := r.store.Get(ctx, e.ListenDen)
	if errors.Is(err, store.ErrNotFound) {
		return "", notFound("no den %q on this node", e.ListenDen)
	} else if err != nil {
		return "", err
	}
	if rec.State != model.StateRunning {
		return fmt.Sprintf("Den %s is %s", rec.Name, rec.State), nil
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return "", err
	}
	if e, err := r.readyEngine(ctx, rec.Engine); err == nil && e.slow {
		return "", engineSilent(e.id)
	}
	r.ents.mu.Lock()
	spec := backend.ListenSpec{ID: e.ID, Bind: e.Bind, Port: e.Port, Protocol: e.Protocol}
	r.ents.mu.Unlock()
	lctx, cancel := context.WithTimeout(r.ctx, entranceDialTimeout)
	ln, err := be.Listen(lctx, rec.ContainerID, spec)
	cancel()
	switch {
	case errors.Is(err, backend.ErrAddrInUse):
		used := r.usedPorts(ctx, rec, spec.Protocol)
		used[spec.Port] = true
		r.ents.mu.Lock()
		defer r.ents.mu.Unlock()
		_, perr := r.takePortLocked(e, spec.Port, used)
		return "", perr
	case errors.Is(err, backend.ErrNotRunning):
		return fmt.Sprintf("Den %s is not running", rec.Name), nil
	case errors.Is(err, backend.ErrNoRelay):
		return "", conflict("den %s cannot run entrances: %v", rec.Name, err)
	case err != nil:
		return "", errorf(model.ErrUnavailable, "listen on %s port %d in den %s: %v", spec.Protocol, spec.Port, rec.Name, err)
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	if r.ents.closed || e.gone || !e.Running {
		_ = ln.Close()
		return "", errorf(model.ErrUnavailable, "the entrance %s ended", e.ID)
	}
	e.ln = ln
	r.wg.Add(1)
	if e.Protocol == model.PortProtocolUDP {
		pc := &flowConn{ln: ln}
		e.udp = r.entranceUDP(e, ln, pc)
		go func(relay *forward.UDPRelay) {
			defer r.wg.Done()
			relay.Serve(r.ctx)
			r.listenerEnded(e, ln, pc.err)
		}(e.udp)
		return "", nil
	}
	go r.acceptEntrance(e, ln, be, rec.ContainerID)
	return "", nil
}

// listenerEnded marks a listener that ended without a stop of the node. The
// next pass after entranceTick starts it again.
func (r *Runner) listenerEnded(e *entrance, ln backend.Listener, err error) {
	r.ents.mu.Lock()
	if e.ln != ln {
		r.ents.mu.Unlock()
		return
	}
	closers := r.detachEntranceLocked(e)
	e.retryAt = time.Now().Add(entranceTick)
	msg := fmt.Sprintf("The listener in den %s ended. It starts again", e.listenName)
	if err != nil {
		msg = fmt.Sprintf("The listener in den %s ended (%v). It starts again", e.listenName, err)
	}
	r.setStateLocked(activity.NodeCaller(), e, model.ForwardWaiting, msg)
	r.unlockEntrances()
	closeAll(closers)
}

func (r *Runner) acceptEntrance(e *entrance, ln backend.Listener, be backend.Backend, cid string) {
	defer r.wg.Done()
	for {
		n, _, err := ln.Accept()
		if err != nil {
			r.listenerEnded(e, ln, err)
			return
		}
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			r.handoff(e, ln, be, cid, n)
		}()
	}
}

// handoff connects the accepted connection n to the target: the handoff
// socket and the target open at the same time, then the bytes flow.
func (r *Runner) handoff(e *entrance, ln backend.Listener, be backend.Backend, cid string, n int) {
	ctx, cancel := context.WithTimeout(r.ctx, entranceDialTimeout)
	var local backend.Conn
	var lerr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		local, lerr = be.ForwardUnix(ctx, cid, ln.Path(n))
	}()
	remote, rerr := r.dialEntrance(ctx, e)
	<-done
	cancel()
	if lerr != nil || rerr != nil {
		if local != nil {
			_ = local.Close()
		}
		if remote != nil {
			_ = remote.Close()
		}
		r.log.Debug("entrance connection", "entrance", e.ID, "handoff", lerr, "target", rerr)
		return
	}
	if !r.trackEntranceConn(e, ln, local, remote) {
		_ = local.Close()
		_ = remote.Close()
		return
	}
	defer r.untrackEntranceConn(e, local, remote)
	forward.Pipe(local, remote, &e.bytesOut, &e.bytesIn)
}

func (r *Runner) trackEntranceConn(e *entrance, ln backend.Listener, cs ...io.Closer) bool {
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	if e.ln != ln {
		return false
	}
	for _, c := range cs {
		e.conns[c] = struct{}{}
	}
	e.active++
	return true
}

func (r *Runner) untrackEntranceConn(e *entrance, cs ...io.Closer) {
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	for _, c := range cs {
		delete(e.conns, c)
	}
	e.active--
}

// dialEntrance opens a TCP connection to the target of e: the port of a
// den of this node, or through the relay.
func (r *Runner) dialEntrance(ctx context.Context, e *entrance) (forward.Conn, error) {
	r.ents.mu.Lock()
	idle := e.IdleSec
	r.ents.mu.Unlock()
	if e.TargetNode == "" {
		c, err := r.OpenPort(ctx, e.TargetDen, e.TargetPort, PortTunnel, time.Duration(idle)*time.Second)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	if r.cfg.Entrances == nil {
		return nil, errorf(model.ErrUnavailable, msgEntranceNoRelay)
	}
	c, err := r.cfg.Entrances.Dial(ctx, e.LinkID, e.ID, idle)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// dialEntranceUDP opens one UDP flow to the target of e.
func (r *Runner) dialEntranceUDP(ctx context.Context, e *entrance) (forward.DatagramConn, error) {
	r.ents.mu.Lock()
	idle := e.IdleSec
	r.ents.mu.Unlock()
	if e.TargetNode == "" {
		c, err := r.OpenUDP(ctx, e.TargetDen, e.TargetPort, time.Duration(idle)*time.Second)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	if r.cfg.Entrances == nil {
		return nil, errorf(model.ErrUnavailable, msgEntranceNoRelay)
	}
	c, err := r.cfg.Entrances.DialUDP(ctx, e.LinkID, e.ID, idle)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// entranceUDP is the flow relay of a UDP listener: each flow of the
// listener gets its own flow to the target. A flow that ends is forgotten
// in the listener. Call it with ents.mu held.
func (r *Runner) entranceUDP(e *entrance, ln backend.Listener, pc *flowConn) *forward.UDPRelay {
	return &forward.UDPRelay{
		PC: pc,
		Dial: func(ctx context.Context) (forward.DatagramConn, error) {
			return r.dialEntranceUDP(ctx, e)
		},
		Idle: time.Duration(e.IdleSec) * time.Second,
		In:   &e.bytesIn,
		Out:  &e.bytesOut,
		OnDrop: func(src net.Addr) {
			if a, ok := src.(flowAddr); ok {
				_ = ln.WriteFlow(uint32(a), backend.FlowForget, nil)
			}
		},
		Log: r.log.With("entrance", e.ID),
	}
}

// flowConn shows the flows of a UDP Listener as a net.PacketConn for
// forward.UDPRelay: the address of a datagram is its flow number.
type flowConn struct {
	ln  backend.Listener
	err error // why ReadFrom ended; read it after the relay ends
}

type flowAddr uint32

func (a flowAddr) Network() string { return "flow" }
func (a flowAddr) String() string  { return strconv.FormatUint(uint64(a), 10) }

// ReadFrom returns the next datagram of a flow. The end of the listener is
// net.ErrClosed, so the relay stops.
func (c *flowConn) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		flow, data, open, err := c.ln.ReadFlow()
		if err != nil {
			c.err = err
			return 0, nil, fmt.Errorf("%w: %v", net.ErrClosed, err)
		}
		if open != "" {
			continue // the relay makes the flow at its first datagram
		}
		return copy(p, data), flowAddr(flow), nil
	}
}

func (c *flowConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	a, ok := addr.(flowAddr)
	if !ok {
		return 0, fmt.Errorf("not a flow address: %v", addr)
	}
	return len(p), c.ln.WriteFlow(uint32(a), backend.FlowData, p)
}

func (c *flowConn) Close() error                     { return c.ln.Close() }
func (c *flowConn) LocalAddr() net.Addr              { return flowAddr(0) }
func (c *flowConn) SetDeadline(time.Time) error      { return nil }
func (c *flowConn) SetReadDeadline(time.Time) error  { return nil }
func (c *flowConn) SetWriteDeadline(time.Time) error { return nil }

// CreateEntrance opens a port in den listenID (B) that goes to a port of
// a target den (A). grant is the entrance id that the relay granted; a
// create through a link needs it, a local create makes its own id.
func (r *Runner) CreateEntrance(ctx context.Context, listenID string, req model.EntranceRequest, grant string) (model.Entrance, error) {
	linkID, linked := LinkFromContext(ctx)
	id := "be_" + randomHex(6)
	if linked {
		if grant == "" {
			return model.Entrance{}, EntranceGrantMissing()
		}
		if !entranceIDRe.MatchString(grant) {
			return model.Entrance{}, badRequest("invalid entrance grant %q", grant)
		}
		id = grant
	}
	if req.Kind != "" && req.Kind != model.EntranceDen {
		return model.Entrance{}, badRequest("a node makes only den entrances (kind %q)", req.Kind)
	}
	if req.Access != nil || req.Route != nil {
		return model.Entrance{}, badRequest(msgEntranceRelay)
	}
	proto, err := portProtocol(req.Protocol)
	if err != nil {
		return model.Entrance{}, err
	}
	if req.RemotePort < 1 || req.RemotePort > 65535 {
		return model.Entrance{}, badRequest("remote_port must be a number from 1 to 65535 (got %d)", req.RemotePort)
	}
	if req.Port < 0 || req.Port > 65535 {
		return model.Entrance{}, badRequest("port must be 0 (automatic) or a number from 1 to 65535 (got %d)", req.Port)
	}
	bind, err := entranceBind(req.Bind)
	if err != nil {
		return model.Entrance{}, err
	}
	mode, err := entranceMode(req.Mode)
	if err != nil {
		return model.Entrance{}, err
	}
	if req.Hold && mode == model.ForwardPersistent {
		return model.Entrance{}, badRequest("hold needs an ephemeral entrance")
	}
	idle, err := r.entranceIdle(proto, req.IdleTimeoutSec)
	if err != nil {
		return model.Entrance{}, err
	}
	listen, err := r.visibleRec(ctx, listenID)
	if err != nil {
		return model.Entrance{}, err
	}
	if err := r.notElsewhere(ctx, listen); err != nil {
		return model.Entrance{}, err
	}
	targetName := ""
	if req.Node == "" {
		target, err := r.visibleRec(ctx, req.Den)
		if err != nil {
			return model.Entrance{}, err
		}
		if err := r.notElsewhere(ctx, target); err != nil {
			return model.Entrance{}, err
		}
		if target.LinkID != listen.LinkID {
			return model.Entrance{}, badRequest("den %s and den %s are in different scopes: an entrance needs both in one", listen.Name, target.Name)
		}
		if off, err := r.targetPortOff(ctx, target, req.RemotePort, proto); err != nil {
			return model.Entrance{}, err
		} else if off != "" {
			return model.Entrance{}, conflict("%s", off)
		}
		targetName = target.Name
	} else {
		if !linked {
			return model.Entrance{}, badRequest(msgEntranceNoRelay)
		}
		if !model.ValidDenID(req.Den) {
			return model.Entrance{}, badRequest("invalid den id %q", req.Den)
		}
		if r.cfg.Entrances == nil {
			return model.Entrance{}, errorf(model.ErrUnavailable, msgEntranceNoRelay)
		}
	}
	caller := activity.CallerFrom(ctx)
	createdBy := "local"
	if linked {
		createdBy = caller.Actor.ID
		if createdBy == "" {
			createdBy = "relay"
		}
	}
	e := &entrance{
		Entrance: store.Entrance{ID: id, ListenDen: listen.ID, Bind: bind, Protocol: proto, TargetNode: req.Node,
			TargetDen: req.Den, TargetPort: req.RemotePort, Running: true, IdleSec: idle, LinkID: linkID,
			CreatedBy: createdBy, Client: entranceClient(ctx, req.CreatedBy), CreatedAt: time.Now().UTC()},
		persistent: mode == model.ForwardPersistent, hold: req.Hold, ended: make(chan struct{}),
		conns: map[io.Closer]struct{}{}, listenName: listen.Name, targetName: targetName,
		state: model.ForwardWaiting, message: "Starting",
	}
	e.op.Lock()
	defer e.op.Unlock()
	r.ents.mu.Lock()
	switch {
	case r.ents.closed:
		r.ents.mu.Unlock()
		return model.Entrance{}, errorf(model.ErrUnavailable, "the node stops")
	case r.ents.byID[id] != nil:
		r.ents.mu.Unlock()
		return model.Entrance{}, conflict("entrance %s exists", id)
	}
	r.ents.byID[id] = e
	r.ents.mu.Unlock()
	v, err := r.startNewEntrance(ctx, e, listen, req.Port)
	if err != nil {
		r.ents.mu.Lock()
		e.gone = true
		delete(r.ents.byID, id)
		closers := r.detachEntranceLocked(e)
		r.ents.mu.Unlock()
		closeAll(closers)
		return model.Entrance{}, err
	}
	return v, nil
}

// startNewEntrance picks the port, starts the listener and stores e. Call
// it with e.op held.
func (r *Runner) startNewEntrance(ctx context.Context, e *entrance, listen store.Record, want int) (model.Entrance, error) {
	running := listen.State == model.StateRunning
	if !running && !e.persistent {
		return model.Entrance{}, conflict("den %s is %s: start it first", listen.Name, listen.State)
	}
	used := map[int]bool{}
	if running {
		used = r.usedPorts(ctx, listen, e.Protocol)
	}
	r.ents.mu.Lock()
	port, err := r.takePortLocked(e, want, used)
	e.Port = port
	r.ents.mu.Unlock()
	if err != nil {
		return model.Entrance{}, err
	}
	// The caller read the target before the runner knew e. From now on a delete counts in targetDeletes.
	if r.targetGone(ctx, e) {
		return model.Entrance{}, notFound("no den %q on this node", e.TargetDen)
	}
	waiting := fmt.Sprintf("Den %s is %s", listen.Name, listen.State)
	if running {
		if waiting, err = r.listenEntrance(ctx, e); err != nil {
			return model.Entrance{}, err
		}
		if waiting != "" && !e.persistent {
			return model.Entrance{}, conflict("%s: start it first", waiting)
		}
	}
	if e.persistent {
		if err := r.store.PutEntrance(ctx, e.Entrance); err != nil {
			switch {
			case errors.Is(err, store.ErrEntrancePortTaken):
				return model.Entrance{}, conflict("port %d is in use by another entrance of den %s", e.Port, listen.Name)
			case errors.Is(err, store.ErrNotFound):
				return model.Entrance{}, notFound("no den %q on this node", listen.ID)
			}
			return model.Entrance{}, err
		}
	}
	caller := activity.CallerFrom(ctx)
	var closers []io.Closer
	r.ents.mu.Lock()
	r.queueEntranceLog(caller, e, "entrance.create", "Made an entrance: "+e.describe(), nil)
	switch {
	case e.targetDeletes > 0: // during the start: the state is "is gone" already
		closers = r.detachEntranceLocked(e)
	case waiting != "":
		r.setStateLocked(caller, e, model.ForwardWaiting, waiting)
	default:
		r.setStateLocked(caller, e, model.ForwardListening, "")
	}
	if e.hold {
		e.holdTimer = time.AfterFunc(entranceHoldGrace, func() { r.endHeld(e) })
	}
	v := r.viewLocked(e, map[string]string{listen.ID: listen.Name, e.TargetDen: e.targetName})
	r.unlockEntrances()
	closeAll(closers)
	return v, nil
}

// targetGone reports whether the target den of e, on this node, was deleted.
func (r *Runner) targetGone(ctx context.Context, e *entrance) bool {
	if e.TargetNode != "" {
		return false
	}
	_, err := r.store.Get(ctx, e.TargetDen)
	return errors.Is(err, store.ErrNotFound)
}

// findEntrance returns entrance eid of the visible den listenID.
func (r *Runner) findEntrance(ctx context.Context, listenID, eid string) (*entrance, store.Record, error) {
	rec, err := r.visibleRec(ctx, listenID)
	if err != nil {
		return nil, rec, err
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	e := r.ents.byID[eid]
	if e == nil || e.gone || e.ListenDen != rec.ID {
		return nil, rec, notFound("den %s has no entrance %q", rec.Name, eid)
	}
	return e, rec, nil
}

// UpdateEntrance changes an entrance of den listenID, then starts or
// stops it.
func (r *Runner) UpdateEntrance(ctx context.Context, listenID, eid string, p model.EntrancePatch) (model.Entrance, error) {
	if p.Access != nil || p.Route != nil {
		return model.Entrance{}, badRequest(msgEntranceRelay)
	}
	e, listen, err := r.findEntrance(ctx, listenID, eid)
	if err != nil {
		return model.Entrance{}, err
	}
	if p.Running == nil || *p.Running { // a stop needs no engine
		if err := r.notElsewhere(ctx, listen); err != nil {
			return model.Entrance{}, err
		}
	}
	e.op.Lock()
	defer e.op.Unlock()

	r.ents.mu.Lock()
	if e.gone {
		r.ents.mu.Unlock()
		return model.Entrance{}, notFound("den %s has no entrance %q", listen.Name, eid)
	}
	old := e.Entrance
	oldPersistent, oldHold, listening := e.persistent, e.hold, e.ln != nil
	deletes := e.targetDeletes
	r.ents.mu.Unlock()

	next, persistent := old, oldPersistent
	if p.Running != nil {
		next.Running = *p.Running
	}
	if p.Port != nil {
		if *p.Port < 1 || *p.Port > 65535 {
			return model.Entrance{}, badRequest("port must be a number from 1 to 65535 (got %d)", *p.Port)
		}
		next.Port = *p.Port
	}
	if p.Bind != nil {
		if next.Bind, err = entranceBind(*p.Bind); err != nil {
			return model.Entrance{}, err
		}
	}
	if p.Mode != nil {
		mode, err := entranceMode(*p.Mode)
		if err != nil {
			return model.Entrance{}, err
		}
		persistent = mode == model.ForwardPersistent
	}
	if p.IdleTimeoutSec != nil {
		if next.IdleSec, err = r.entranceIdle(next.Protocol, *p.IdleTimeoutSec); err != nil {
			return model.Entrance{}, err
		}
	}
	moved := next.Port != old.Port || next.Bind != old.Bind
	// A UDP relay takes its idle time at the start.
	restart := moved || next.IdleSec != old.IdleSec && next.Protocol == model.PortProtocolUDP
	if moved && next.Running && listen.State == model.StateRunning {
		used := r.usedPorts(ctx, listen, next.Protocol)
		r.ents.mu.Lock()
		_, err := r.takePortLocked(e, next.Port, used)
		r.ents.mu.Unlock()
		if err != nil {
			return model.Entrance{}, err
		}
	}
	if persistent {
		if err := r.store.PutEntrance(ctx, next); err != nil {
			if errors.Is(err, store.ErrEntrancePortTaken) {
				return model.Entrance{}, conflict("port %d is in use by another entrance of den %s", next.Port, listen.Name)
			}
			return model.Entrance{}, err
		}
	} else if oldPersistent {
		if err := r.store.DeleteEntrance(ctx, e.ID); err != nil && !errors.Is(err, store.ErrEntranceNotFound) {
			return model.Entrance{}, err
		}
	}

	caller := activity.CallerFrom(ctx)
	r.ents.mu.Lock()
	e.setConfig(next)
	e.persistent = persistent
	if persistent && e.hold {
		e.hold = false
		if e.holdTimer != nil {
			e.holdTimer.Stop()
		}
	}
	var closers []io.Closer
	if !next.Running || restart {
		closers = r.detachEntranceLocked(e)
	}
	if !next.Running {
		r.setStateLocked(caller, e, model.ForwardStopped, "")
	}
	r.unlockEntrances()
	closeAll(closers)
	if next.Running && (restart || !listening) {
		gone, waiting := r.targetGone(ctx, e), ""
		var err error
		if !gone {
			waiting, err = r.listenEntrance(ctx, e)
		}
		closers = nil
		r.ents.mu.Lock()
		switch {
		case gone || e.targetDeletes != deletes:
			closers = r.detachEntranceLocked(e)
			r.setStateLocked(caller, e, model.ForwardError, fmt.Sprintf("Den %s is gone", e.targetNameOr()))
		case err != nil && moved:
			// Back to the old address and mode, where it listened before.
			e.setConfig(old)
			e.persistent, e.hold = oldPersistent, oldHold
			r.ents.mu.Unlock()
			switch {
			case oldPersistent:
				_ = r.store.PutEntrance(ctx, old)
			case persistent:
				_ = r.store.DeleteEntrance(ctx, e.ID)
			}
			if listening {
				_, _ = r.listenEntrance(ctx, e)
				r.ents.mu.Lock()
				if e.targetDeletes != deletes {
					closers = r.detachEntranceLocked(e)
				}
				r.ents.mu.Unlock()
				closeAll(closers)
			}
			return model.Entrance{}, err
		case err != nil:
			e.retryAt = time.Now().Add(entranceTick)
			r.setStateLocked(caller, e, model.ForwardError, err.Error())
		case waiting != "":
			r.setStateLocked(caller, e, model.ForwardWaiting, waiting)
		default:
			r.setStateLocked(caller, e, model.ForwardListening, "")
		}
		r.unlockEntrances()
		closeAll(closers)
	}
	r.kickEntrances("")
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	return r.viewLocked(e, map[string]string{listen.ID: listen.Name, e.TargetDen: e.targetName}), nil
}

// DeleteEntrance removes an entrance of den listenID and closes its connections.
func (r *Runner) DeleteEntrance(ctx context.Context, listenID, eid string) error {
	e, _, err := r.findEntrance(ctx, listenID, eid)
	if err != nil {
		return err
	}
	e.op.Lock()
	defer e.op.Unlock()
	r.ents.mu.Lock()
	persistent := e.persistent
	r.ents.mu.Unlock()
	if persistent {
		if err := r.store.DeleteEntrance(ctx, e.ID); err != nil && !errors.Is(err, store.ErrEntranceNotFound) {
			return err
		}
	}
	r.removeEntrance(activity.CallerFrom(ctx), e, "Removed an entrance: ")
	return nil
}

// removeEntrance forgets e, closes it and logs entrance.remove.
func (r *Runner) removeEntrance(caller activity.Caller, e *entrance, text string) {
	r.ents.mu.Lock()
	if e.gone {
		r.ents.mu.Unlock()
		return
	}
	e.gone = true
	if r.ents.byID[e.ID] == e {
		delete(r.ents.byID, e.ID)
	}
	if e.holdTimer != nil {
		e.holdTimer.Stop()
	}
	close(e.ended)
	closers := r.detachEntranceLocked(e)
	r.queueEntranceLog(caller, e, "entrance.remove", text+e.describe(), nil)
	r.unlockEntrances()
	closeAll(closers)
}

// HoldEntrance holds an entrance made with hold: it ends when its last hold
// is released, or entranceHoldGrace after a create without one. ended
// closes when the entrance ends in another way.
func (r *Runner) HoldEntrance(ctx context.Context, listenID, eid string) (ended <-chan struct{}, release func(), err error) {
	e, _, err := r.findEntrance(ctx, listenID, eid)
	if err != nil {
		return nil, nil, err
	}
	r.ents.mu.Lock()
	defer r.ents.mu.Unlock()
	if !e.hold {
		return nil, nil, conflict("entrance %s has no hold: make it with hold", e.ID)
	}
	e.holds++
	if e.holdTimer != nil {
		e.holdTimer.Stop()
	}
	var once sync.Once
	return e.ended, func() {
		once.Do(func() {
			r.ents.mu.Lock()
			e.holds--
			r.ents.mu.Unlock()
			r.endHeld(e)
		})
	}, nil
}

// endHeld removes an entrance with hold that has no hold socket. After
// Close it does nothing: the entrance ends with the runner.
func (r *Runner) endHeld(e *entrance) {
	if r.ctx.Err() != nil {
		return
	}
	e.op.Lock()
	defer e.op.Unlock()
	r.ents.mu.Lock()
	end := e.hold && e.holds == 0 && !e.gone
	r.ents.mu.Unlock()
	if end {
		r.removeEntrance(activity.NodeCaller(), e, "The hold of an entrance closed: removed ")
	}
}

// entrancesDenStopped closes the listeners in den id before it stops,
// and shows the entrances that go to it as waiting.
func (r *Runner) entrancesDenStopped(id string) {
	r.ents.mu.Lock()
	var closers []io.Closer
	for _, e := range r.ents.byID {
		switch {
		case !e.Running || e.gone:
		case e.ListenDen == id:
			closers = append(closers, r.detachEntranceLocked(e)...)
			r.setStateLocked(activity.NodeCaller(), e, model.ForwardWaiting, fmt.Sprintf("Den %s is stopped", e.listenName))
		case e.TargetNode == "" && e.TargetDen == id && e.ln != nil:
			r.setStateLocked(activity.NodeCaller(), e, model.ForwardWaiting, fmt.Sprintf("Den %s is stopped", e.targetName))
		}
	}
	r.unlockEntrances()
	closeAll(closers)
}

// entrancesDenDeleted forgets the entrances in den id (the store
// deleted their rows with it), and stops those that go to it.
func (r *Runner) entrancesDenDeleted(id string) {
	r.ents.mu.Lock()
	var in []*entrance
	var closers []io.Closer
	for _, e := range r.ents.byID {
		switch {
		case e.gone:
		case e.ListenDen == id:
			in = append(in, e)
		case e.TargetNode == "" && e.TargetDen == id:
			e.targetDeletes++
			closers = append(closers, r.detachEntranceLocked(e)...)
			r.setStateLocked(activity.NodeCaller(), e, model.ForwardError, fmt.Sprintf("Den %s is gone", e.targetNameOr()))
		}
	}
	r.unlockEntrances()
	closeAll(closers)
	for _, e := range in {
		r.removeEntrance(activity.NodeCaller(), e, "The den of an entrance was deleted: removed ")
	}
}

// syncEntrances is one pass over the entrances: each one moves to the state
// of its dens, and a listener that should run starts.
// It waits at most callWait for them: an entrance in a silent engine does not hold up the others.
func (r *Runner) syncEntrances() {
	r.ents.mu.Lock()
	list := make([]*entrance, 0, len(r.ents.byID))
	for _, e := range r.ents.byID {
		list = append(list, e)
	}
	r.ents.mu.Unlock()
	var wg sync.WaitGroup
	for _, e := range list {
		if !e.op.TryLock() {
			continue // a call or the last pass changes it now
		}
		done, ok := r.track()
		if !ok {
			e.op.Unlock()
			break
		}
		wg.Go(func() {
			defer done()
			defer e.op.Unlock()
			r.syncEntrance(e)
		})
	}
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	t := time.NewTimer(callWait)
	defer t.Stop()
	select {
	case <-all:
	case <-t.C:
	}
}

// syncEntrance moves e to the state of its dens. A delete of a den during the pass wins: what the pass read is old, so
// it sets no state and leaves no listener. Call it with e.op held.
func (r *Runner) syncEntrance(e *entrance) {
	if r.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, entranceDialTimeout)
	defer cancel()
	r.ents.mu.Lock()
	skip := e.gone || !e.Running
	deletes := e.targetDeletes
	r.ents.mu.Unlock()
	if skip {
		return
	}
	listen, err := r.store.Get(ctx, e.ListenDen)
	if errors.Is(err, store.ErrNotFound) {
		r.removeEntrance(activity.NodeCaller(), e, "The den of an entrance was deleted: removed ")
		return
	} else if err != nil {
		r.log.Warn("read the den of an entrance", "entrance", e.ID, "err", err)
		return
	}
	old := func() bool { return e.gone || e.targetDeletes != deletes } // with ents.mu held
	problem, targetDown := "", ""
	if e.TargetNode == "" {
		// The port before the den: a delete removes both, and a den that is gone must not look like a port that is off.
		off, err := r.targetPortOff(ctx, store.Record{Den: model.Den{ID: e.TargetDen}}, e.TargetPort, e.Protocol)
		if err != nil {
			return
		}
		target, err := r.store.Get(ctx, e.TargetDen)
		switch {
		case errors.Is(err, store.ErrNotFound):
			problem = fmt.Sprintf("Den %s is gone", e.targetNameOr())
		case err != nil:
			r.log.Warn("read the target of an entrance", "entrance", e.ID, "err", err)
			return
		default:
			r.ents.mu.Lock()
			e.targetName = target.Name
			r.ents.mu.Unlock()
			if off != "" {
				problem = fmt.Sprintf("%s %d is not enabled on den %s", portWord(e.Protocol), e.TargetPort, target.Name)
			}
			if target.State != model.StateRunning {
				targetDown = fmt.Sprintf("Den %s is %s", target.Name, target.State)
			}
		}
	}

	entranceRead(e.ID)
	node := activity.NodeCaller()
	r.ents.mu.Lock()
	if old() {
		r.ents.mu.Unlock()
		return
	}
	e.listenName = listen.Name
	var closers []io.Closer
	start := false
	switch {
	case problem != "":
		closers = r.detachEntranceLocked(e)
		r.setStateLocked(node, e, model.ForwardError, problem)
	case listen.State != model.StateRunning:
		closers = r.detachEntranceLocked(e)
		r.setStateLocked(node, e, model.ForwardWaiting, fmt.Sprintf("Den %s is %s", listen.Name, listen.State))
	case e.ln != nil && targetDown != "":
		r.setStateLocked(node, e, model.ForwardWaiting, targetDown)
	case e.ln != nil:
		r.setStateLocked(node, e, model.ForwardListening, "")
	case time.Now().After(e.retryAt):
		start = true
	}
	kicks := e.kicks
	r.unlockEntrances()
	closeAll(closers)
	if !start {
		return
	}
	waiting, err := r.listenEntrance(ctx, e)
	r.ents.mu.Lock()
	if old() {
		closers = r.detachEntranceLocked(e)
		r.ents.mu.Unlock()
		closeAll(closers)
		return
	}
	switch {
	case isEngineOther(err):
		// Only a change of the engine helps, and that calls kickEntrances.
		if e.kicks == kicks {
			e.retryAt = time.Now().AddDate(100, 0, 0)
		}
		r.setStateLocked(node, e, model.ForwardWaiting, fmt.Sprintf("Den %s is in another engine", listen.Name))
	case isSilent(err):
		e.retryAt = time.Now().Add(entranceTick)
		r.setStateLocked(node, e, model.ForwardWaiting, fmt.Sprintf("The runtime of den %s does not answer", listen.Name))
	case err != nil:
		e.retryAt = time.Now().Add(entranceTick)
		r.setStateLocked(node, e, model.ForwardError, err.Error())
	case waiting != "":
		r.setStateLocked(node, e, model.ForwardWaiting, waiting)
	case targetDown != "":
		r.setStateLocked(node, e, model.ForwardWaiting, targetDown)
	default:
		r.setStateLocked(node, e, model.ForwardListening, "")
	}
	r.unlockEntrances()
}

func (e *entrance) targetNameOr() string {
	if e.targetName != "" {
		return e.targetName
	}
	return e.TargetDen
}

func portWord(proto string) string {
	if proto == model.PortProtocolUDP {
		return "UDP port"
	}
	return "Port"
}

// checkEntrances asks the relay of each link whether its running entrances
// may still run. A refusal stops the entrance; a relay that does not answer
// keeps it running.
func (r *Runner) checkEntrances() {
	if r.cfg.Entrances == nil {
		return
	}
	r.ents.mu.Lock()
	byLink := map[string][]string{}
	for _, e := range r.ents.byID {
		if e.Running && !e.gone && e.LinkID != "" {
			byLink[e.LinkID] = append(byLink[e.LinkID], e.ID)
		}
	}
	r.ents.mu.Unlock()
	for link, ids := range byLink {
		slices.Sort(ids)
		ctx, cancel := context.WithTimeout(r.ctx, entranceDialTimeout)
		res, err := r.cfg.Entrances.Check(ctx, link, ids)
		cancel()
		if err != nil {
			if r.ctx.Err() == nil {
				level := slog.LevelWarn
				if Code(err) == model.ErrConflict {
					level = slog.LevelDebug // config.json lost the link: the start warned about it
				}
				r.log.Log(r.ctx, level, "check the den entrances at the relay", "link", link, "err", err)
			}
			continue
		}
		for _, c := range res.Results {
			if c.OK || !slices.Contains(ids, c.ID) {
				continue
			}
			msg := c.Message
			if msg == "" {
				msg = "The relay refused the entrance (" + c.Code + ")"
			}
			r.refuseEntrance(c.ID, msg)
		}
	}
}

// refuseEntrance stops entrance id after a refusal of the relay.
func (r *Runner) refuseEntrance(id, msg string) {
	r.ents.mu.Lock()
	e := r.ents.byID[id]
	r.ents.mu.Unlock()
	if e == nil {
		return
	}
	e.op.Lock()
	defer e.op.Unlock()
	r.ents.mu.Lock()
	if e.gone || !e.Running {
		r.ents.mu.Unlock()
		return
	}
	e.Running = false
	closers := r.detachEntranceLocked(e)
	r.setStateLocked(activity.NodeCaller(), e, model.ForwardError, msg)
	persistent, row := e.persistent, e.Entrance
	r.unlockEntrances()
	closeAll(closers)
	if persistent {
		if err := r.store.PutEntrance(r.ctx, row); err != nil && !errors.Is(err, store.ErrNotFound) {
			r.log.Warn("store a refused entrance", "entrance", id, "err", err)
		}
	}
}
