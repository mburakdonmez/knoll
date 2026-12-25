// Package forward keeps the local forwards of the local hub: a listener on
// this machine for each one, and a pipe from each accepted connection to a
// port of a den. Persistent forwards, and the den ports that forwards added,
// are saved in $KNOLL_HOME.
package forward

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// FileName is the file in $KNOLL_HOME with the persistent forwards and the added den ports.
const FileName = "forwards.json"

// Conn is a connection to a den port.
type Conn interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// DatagramConn is one UDP flow to a den port: each call moves one datagram.
type DatagramConn interface {
	ReadDatagram(p []byte) (int, error) // p holds MaxDatagram bytes
	WriteDatagram(p []byte) error
	Close() error
}

// MaxDatagram is the largest UDP payload a flow carries.
const MaxDatagram = 65507

// Node is what the manager needs from the nodes. Errors with an HTTP
// status (HTTPStatus() int) are API errors of the node. protocol is tcp or udp.
type Node interface {
	Den(ctx context.Context, node, den string) (*model.Den, error)
	Ports(ctx context.Context, node, den string) ([]model.Port, error)
	SetPort(ctx context.Context, node, den string, port int, protocol string, req model.PortRequest) (model.Port, error)
	DeletePort(ctx context.Context, node, den string, port int, protocol string) error
	// Unused calls each one time for each port as soon as it knows the answer, in more than one
	// goroutine, and returns after the last call. unused is false when an entrance on a node or a relay
	// uses the port, and when a place that can have such an entrance does not answer.
	Unused(ctx context.Context, ports []DenPort, each func(i int, unused bool))
	Dial(ctx context.Context, node, den string, port int) (Conn, error)
	// DialUDP opens one UDP flow; idleSec > 0 is the idle timeout on the node.
	DialUDP(ctx context.Context, node, den string, port, idleSec int) (DatagramConn, error)
}

// Error is an API error of the manager.
type Error struct {
	model.ErrorDetail
	Status int
}

func (e *Error) Error() string { return e.Message }

// HTTPStatus is the response status.
func (e *Error) HTTPStatus() int { return e.Status }

// ErrorCode is the model.Err* code.
func (e *Error) ErrorCode() string { return e.Code }

// APIError is the full error body.
func (e *Error) APIError() model.ErrorDetail { return e.ErrorDetail }

func apiErr(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, ErrorDetail: model.ErrorDetail{Code: code, Message: fmt.Sprintf(format, args...)}}
}

func badRequest(format string, args ...any) *Error {
	return apiErr(http.StatusBadRequest, model.ErrBadRequest, format, args...)
}

func conflict(format string, args ...any) *Error {
	return apiErr(http.StatusConflict, model.ErrConflict, format, args...)
}

func notFound(format string, args ...any) *Error {
	return apiErr(http.StatusNotFound, model.ErrNotFound, format, args...)
}

// errStops is the answer after Close.
func errStops() *Error {
	return apiErr(http.StatusServiceUnavailable, model.ErrUnavailable, "the hub stops")
}

// statusOf is the HTTP status of a node error, or 0.
func statusOf(err error) int {
	var se interface{ HTTPStatus() int }
	if errors.As(err, &se) {
		return se.HTTPStatus()
	}
	return 0
}

// Config of a Manager.
type Config struct {
	Home   string // $KNOLL_HOME; "" keeps nothing on disk
	Node   Node
	Logger *slog.Logger
	// Poll is how often the manager reads the state of the dens (default 3 s).
	Poll time.Duration
	// PortRetry is how often the manager looks again at an added den port that is in use, or
	// whose node does not answer (default 45 s).
	PortRetry time.Duration
	// PortWait is how long an added den port waits for a command that runs and can make its
	// forward or entrance again (default 4 min).
	PortWait time.Duration
	// Alive reports whether a process of this machine runs (default: processAlive).
	Alive func(pid int) bool
	// Events, when set, gets the start, stop and error of each forward. It
	// runs with the manager lock held and must not block. ctx is the call
	// that caused the event, or the manager context.
	Events func(ctx context.Context, ev Event)
}

// Event kinds (Event.Kind).
const (
	EventStart = "start"
	EventStop  = "stop"
	EventError = "error"
)

// Event is a start, stop or error of a forward.
type Event struct {
	Kind    string
	Forward model.Forward // with its byte counters
	// Connections is the count of connections since the hub made the forward.
	Connections int64
	Message     string // the error of an error event
}

// Manager is the registry of local forwards.
type Manager struct {
	node   Node
	path   string
	log    *slog.Logger
	poll   time.Duration
	alive  func(int) bool
	events func(context.Context, Event)

	portRetry, portWait time.Duration

	mu     sync.Mutex
	list   []*fwd // in creation order
	added  []*addedPort
	gates  map[portKey]*portGate // den ports with a create or a removal that runs
	closed bool
	// startMu makes starts and stops of one forward run one at a time.
	startMu sync.Map // id → *sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// fwd is one forward with its runtime state. The fields of Forward and the
// listener change under Manager.mu.
type fwd struct {
	model.Forward
	running bool // the user wants it to run
	// enablePending: enable the port on the node when it answers again.
	enablePending bool
	ln            io.Closer // net.Listener (tcp) or net.PacketConn (udp)
	udp           *UDPRelay // the flows of ln (udp)
	conns         map[io.Closer]struct{}
	bytesIn       atomic.Int64
	bytesOut      atomic.Int64
	accepted      atomic.Int64 // connections or flows since the hub made the forward
}

// stored is one persistent forward in forwards.json.
type stored struct {
	ID             string    `json:"id"`
	Node           string    `json:"node"`
	Den            string    `json:"den"`
	DenName        string    `json:"den_name,omitempty"`
	RemotePort     int       `json:"remote_port"`
	Protocol       string    `json:"protocol,omitempty"` // "" is tcp (files of 0.2.20 and older)
	IdleTimeoutSec int       `json:"idle_timeout_sec,omitempty"`
	Bind           string    `json:"bind"`
	LocalPort      int       `json:"local_port"`
	Running        bool      `json:"running"`
	AddedPort      bool      `json:"added_port,omitempty"` // for hubs up to 0.3.2, which have no storeFile.Ports
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
}

type storeFile struct {
	Forwards []stored     `json:"forwards"`
	Ports    []*addedPort `json:"ports"` // nil: a file of 0.3.2 or older
}

// New loads the persistent forwards, starts those that ran, and polls the
// state of their dens until Close.
func New(cfg Config) *Manager {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Poll <= 0 {
		cfg.Poll = 3 * time.Second
	}
	if cfg.PortRetry <= 0 {
		cfg.PortRetry = defaultPortRetry
	}
	if cfg.PortWait <= 0 {
		cfg.PortWait = defaultPortWait
	}
	if cfg.Alive == nil {
		cfg.Alive = processAlive
	}
	m := &Manager{node: cfg.Node, log: cfg.Logger.With("component", "forwards"), poll: cfg.Poll, alive: cfg.Alive, events: cfg.Events,
		portRetry: cfg.PortRetry, portWait: cfg.PortWait, gates: map[portKey]*portGate{}}
	if cfg.Home != "" {
		m.path = filepath.Join(cfg.Home, FileName)
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	sf := m.load()
	m.added = slices.DeleteFunc(sf.Ports, func(a *addedPort) bool { return a == nil })
	for _, s := range sf.Forwards {
		proto := s.Protocol
		if proto == "" {
			proto = model.PortProtocolTCP
		}
		f := &fwd{Forward: model.Forward{
			ID: s.ID, Node: s.Node, Den: s.Den, DenName: s.DenName, RemotePort: s.RemotePort,
			Protocol: proto, IdleTimeoutSec: s.IdleTimeoutSec,
			Bind: s.Bind, LocalPort: s.LocalPort, Mode: model.ForwardPersistent, State: model.ForwardStopped,
			CreatedBy: s.CreatedBy, CreatedAt: s.CreatedAt,
		}, running: s.Running, conns: map[io.Closer]struct{}{}}
		m.list = append(m.list, f)
		if sf.Ports == nil && s.AddedPort {
			m.recordLocked(f, time.Time{})
		}
		if f.running {
			// The port was enabled when it ran: the poll reports a disable since.
			if err := m.listen(f); err != nil {
				f.State, f.Message = model.ForwardError, err.Error()
				m.emitLocked(m.ctx, EventError, f, err.Error())
			} else {
				f.State, f.Message = model.ForwardWaiting, "Checking the den"
				m.emitLocked(m.ctx, EventStart, f, "")
			}
		}
	}
	m.wg.Add(1)
	go m.loop()
	return m
}

func (m *Manager) load() (sf storeFile) {
	if m.path == "" {
		return sf
	}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, os.ErrNotExist) {
		return sf
	}
	if err == nil {
		err = json.Unmarshal(data, &sf)
	}
	if err != nil {
		m.log.Warn("read forwards", "path", m.path, "err", err)
		return storeFile{}
	}
	return sf
}

// save writes the persistent forwards and the added den ports. Call it with m.mu held.
func (m *Manager) save() {
	if m.path == "" {
		return
	}
	sf := storeFile{Forwards: []stored{}, Ports: m.savedPortsLocked()}
	for _, f := range m.list {
		if f.Mode != model.ForwardPersistent {
			continue
		}
		added := slices.ContainsFunc(m.added, func(a *addedPort) bool { return a.key() == f.key() })
		sf.Forwards = append(sf.Forwards, stored{
			ID: f.ID, Node: f.Node, Den: f.Den, DenName: f.DenName, RemotePort: f.RemotePort,
			Protocol: f.Protocol, IdleTimeoutSec: f.IdleTimeoutSec,
			Bind: f.Bind, LocalPort: f.LocalPort, Running: f.running, AddedPort: added,
			CreatedBy: f.CreatedBy, CreatedAt: f.CreatedAt,
		})
	}
	data, err := json.MarshalIndent(sf, "", "  ")
	if err == nil {
		tmp := m.path + ".tmp"
		if err = os.WriteFile(tmp, append(data, '\n'), 0o600); err == nil {
			err = os.Rename(tmp, m.path)
		}
	}
	if err != nil {
		m.log.Error("save forwards", "path", m.path, "err", err)
	}
}

// Close stops every listener and connection. Persistent forwards stay saved
// as they are; ephemeral forwards are gone. The added den ports stay on their
// nodes: the next hub removes those that nothing uses.
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	m.closed = true
	for _, f := range m.list {
		m.closeLocked(f)
	}
	m.mu.Unlock()
	m.wg.Wait()
}

// List returns the forwards, filtered by node ref and den id when set.
func (m *Manager) List(node, den string) []model.Forward {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []model.Forward{}
	if m.closed {
		return out
	}
	for _, f := range m.list {
		if (node == "" || f.Node == node) && (den == "" || f.Den == den) {
			out = append(out, m.viewLocked(f))
		}
	}
	return out
}

// Get returns one forward.
func (m *Manager) Get(id string) (model.Forward, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.findLocked(id)
	switch {
	case f == nil && m.closed:
		return model.Forward{}, errStops() // not removed by a user
	case f == nil:
		return model.Forward{}, notFound("no forward %s", id)
	}
	return m.viewLocked(f), nil
}

func (m *Manager) viewLocked(f *fwd) model.Forward {
	v := f.Forward
	v.Connections = len(f.conns)
	if f.udp != nil {
		v.Flows = f.udp.Flows()
	}
	v.BytesIn, v.BytesOut = f.bytesIn.Load(), f.bytesOut.Load()
	return v
}

// emitLocked sends an event of f to Config.Events. Call it with m.mu held.
func (m *Manager) emitLocked(ctx context.Context, kind string, f *fwd, msg string) {
	if m.events == nil {
		return
	}
	m.events(ctx, Event{Kind: kind, Forward: m.viewLocked(f), Connections: f.accepted.Load(), Message: msg})
}

// findLocked is the forward with id, or nil. After Close no forward is left, and
// the list is only for save.
func (m *Manager) findLocked(id string) *fwd {
	if m.closed {
		return nil
	}
	for _, f := range m.list {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// lock serializes the start and stop of one forward.
func (m *Manager) lock(id string) func() {
	v, _ := m.startMu.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func checkMode(mode string) error {
	if mode != model.ForwardPersistent && mode != model.ForwardEphemeral {
		return badRequest("mode %q: use persistent or ephemeral", mode)
	}
	return nil
}

// checkIdle checks the flow idle timeout of a forward of proto: UDP only.
func checkIdle(proto string, sec int) error {
	switch {
	case sec != 0 && proto != model.PortProtocolUDP:
		return badRequest("idle_timeout_sec is for UDP forwards only")
	case sec < 0 || sec > 86400:
		return badRequest("idle_timeout_sec %d: use 1-86400, or 0 for 60", sec)
	}
	return nil
}

func checkBind(bind string) error {
	if bind == "localhost" || net.ParseIP(bind) != nil {
		return nil
	}
	return badRequest("bind %q: use an IP address of this machine, for example 127.0.0.1 or 0.0.0.0", bind)
}

func checkPort(name string, p int, zeroOK bool) error {
	if (zeroOK && p == 0) || (p >= 1 && p <= 65535) {
		return nil
	}
	return badRequest("%s %d: use 1-65535", name, p)
}

// Create makes a forward and starts it. It returns after the local port
// listens, or with the error.
func (m *Manager) Create(ctx context.Context, req model.ForwardRequest) (model.Forward, error) {
	if req.Bind == "" {
		req.Bind = model.DefaultForwardBind
	}
	if req.Mode == "" {
		req.Mode = model.ForwardEphemeral
	}
	if req.CreatedBy == "" {
		req.CreatedBy = model.ForwardByUI
	}
	if req.Protocol == "" {
		req.Protocol = model.PortProtocolTCP
	}
	switch {
	case req.Node == "" || req.Den == "":
		return model.Forward{}, badRequest("node and den are required")
	case !slices.Contains([]string{model.ForwardByUI, model.ForwardByCLI, model.ForwardByMCP}, req.CreatedBy):
		return model.Forward{}, badRequest("created_by %q: use ui, cli or mcp", req.CreatedBy)
	case req.OwnerPID < 0 || (req.OwnerPID > 0 && req.Mode != model.ForwardEphemeral):
		return model.Forward{}, badRequest("owner_pid is only for an ephemeral forward")
	case req.OwnerPID > 0 && !m.alive(req.OwnerPID):
		return model.Forward{}, badRequest("process %d does not run", req.OwnerPID)
	case req.Protocol != model.PortProtocolTCP && req.Protocol != model.PortProtocolUDP:
		return model.Forward{}, badRequest("protocol %q: use tcp or udp", req.Protocol)
	}
	if err := checkIdle(req.Protocol, req.IdleTimeoutSec); err != nil {
		return model.Forward{}, err
	}
	for _, err := range []error{checkMode(req.Mode), checkBind(req.Bind), checkPort("remote_port", req.RemotePort, false), checkPort("local_port", req.LocalPort, true)} {
		if err != nil {
			return model.Forward{}, err
		}
	}
	f := &fwd{Forward: model.Forward{
		ID: newID(), Node: req.Node, Den: req.Den, RemotePort: req.RemotePort, Protocol: req.Protocol,
		IdleTimeoutSec: req.IdleTimeoutSec, Bind: req.Bind,
		LocalPort: req.LocalPort, Mode: req.Mode, State: model.ForwardStopped, CreatedBy: req.CreatedBy,
		OwnerPID: req.OwnerPID, CreatedAt: time.Now().UTC(),
	}, conns: map[io.Closer]struct{}{}}
	unlock := m.lock(f.ID)
	defer unlock()
	// Until the forward is in the list, a removal of the port does not see it.
	done, err := m.UsePort(ctx, f.Den, f.RemotePort, f.Protocol)
	if err != nil {
		m.startMu.Delete(f.ID)
		return model.Forward{}, err
	}
	defer done()
	if err := m.start(ctx, f, true); err != nil {
		m.startMu.Delete(f.ID)
		m.startFailed(ctx, f, err)
		return model.Forward{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		m.closeLocked(f) // Close did not see it
		return model.Forward{}, errStops()
	}
	m.list = append(m.list, f)
	for a := range m.addedLocked(f.key()) {
		a.PIDs, a.until = slices.DeleteFunc(a.PIDs, func(pid int) bool { return pid > 0 && pid == f.OwnerPID }), time.Time{}
	}
	m.save()
	return m.viewLocked(f), nil
}

// Update changes a forward, then starts or stops it.
func (m *Manager) Update(ctx context.Context, id string, p model.ForwardPatch) (model.Forward, error) {
	unlock := m.lock(id)
	defer unlock()
	m.mu.Lock()
	f := m.findLocked(id)
	if f == nil {
		m.mu.Unlock()
		return model.Forward{}, notFound("no forward %s", id)
	}
	if p.Mode != nil {
		if err := checkMode(*p.Mode); err != nil {
			m.mu.Unlock()
			return model.Forward{}, err
		}
	}
	if p.Bind != nil {
		if err := checkBind(*p.Bind); err != nil {
			m.mu.Unlock()
			return model.Forward{}, err
		}
	}
	if p.LocalPort != nil {
		if err := checkPort("local_port", *p.LocalPort, true); err != nil {
			m.mu.Unlock()
			return model.Forward{}, err
		}
	}
	if p.IdleTimeoutSec != nil {
		if err := checkIdle(f.Protocol, *p.IdleTimeoutSec); err != nil {
			m.mu.Unlock()
			return model.Forward{}, err
		}
	}
	if (p.LocalPort != nil && *p.LocalPort != f.LocalPort) || (p.Bind != nil && *p.Bind != f.Bind) {
		if f.ln != nil {
			m.mu.Unlock()
			return model.Forward{}, conflict("stop the forward before you change its local port")
		}
		if p.LocalPort != nil {
			f.LocalPort = *p.LocalPort
		}
		if p.Bind != nil {
			f.Bind = *p.Bind
		}
	}
	if p.Mode != nil && *p.Mode != f.Mode {
		f.Mode = *p.Mode
		if f.Mode == model.ForwardPersistent {
			f.OwnerPID = 0
		}
	}
	if p.IdleTimeoutSec != nil && *p.IdleTimeoutSec != f.IdleTimeoutSec {
		f.IdleTimeoutSec = *p.IdleTimeoutSec
		// The flow relay takes the idle timeout when it starts: listen again on the same port.
		if f.ln != nil {
			m.closeLocked(f)
			if err := m.listen(f); err != nil {
				f.State, f.Message = model.ForwardError, err.Error()
				m.save()
				m.mu.Unlock()
				m.startFailed(ctx, f, err)
				return model.Forward{}, err
			}
		}
	}
	m.save()
	start := p.Running != nil && *p.Running && f.ln == nil
	stop := p.Running != nil && !*p.Running
	m.mu.Unlock()

	switch {
	case start:
		if err := m.start(ctx, f, false); err != nil {
			m.startFailed(ctx, f, err)
			return model.Forward{}, err
		}
	case stop:
		m.mu.Lock()
		f.running = false
		m.stopLocked(ctx, f)
		f.State, f.Message = model.ForwardStopped, ""
		ended := f.Mode == model.ForwardEphemeral
		if ended {
			m.dropLocked(f)
		}
		m.save()
		v := m.viewLocked(f)
		m.mu.Unlock()
		if ended {
			m.sweepPort(ctx, f)
		}
		return v, nil
	}
	return m.Get(id)
}

// Remove stops a forward and forgets it. A port that a forward added to the
// node is removed when no other forward and no entrance uses it.
func (m *Manager) Remove(ctx context.Context, id string) error {
	unlock := m.lock(id)
	defer unlock()
	m.mu.Lock()
	f := m.findLocked(id)
	if f == nil {
		m.mu.Unlock()
		return notFound("no forward %s", id)
	}
	m.stopLocked(ctx, f)
	m.dropLocked(f)
	m.save()
	m.mu.Unlock()
	m.sweepPort(ctx, f)
	return nil
}

func (m *Manager) dropLocked(f *fwd) {
	m.list = slices.DeleteFunc(m.list, func(o *fwd) bool { return o == f })
	m.startMu.Delete(f.ID)
	for a := range m.addedLocked(f.key()) {
		a.next = time.Time{}
	}
}

// start checks the den, listens and enables the port. strict (a new
// forward) needs a node that answers.
func (m *Manager) start(ctx context.Context, f *fwd, strict bool) error {
	m.mu.Lock()
	ref, den, port, mode := f.Node, f.Den, f.RemotePort, f.Mode
	m.mu.Unlock()

	bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	b, berr := m.node.Den(bctx, ref, den)
	waiting := ""
	switch {
	case berr != nil && statusOf(berr) == http.StatusNotFound:
		return notFound("den %s not found", den)
	case berr != nil && (strict || mode == model.ForwardEphemeral):
		return berr
	case berr != nil:
		waiting = "The node does not answer: " + berr.Error()
	case b.Allowed != nil && !slices.Contains(b.Allowed, model.ActionForward) && !slices.Contains(b.Allowed, model.ActionUse):
		e := apiErr(http.StatusForbidden, model.ErrForbidden, "you may not forward ports of den %s (missing permission forward)", b.Name)
		e.Detail, e.Permission = model.DetailMissingPermission, model.ActionForward
		return e
	case b.State != model.StateRunning && mode == model.ForwardEphemeral:
		return conflict("den %s is %s: start it first", b.Name, b.State)
	case b.State != model.StateRunning:
		waiting = fmt.Sprintf("Den %s is %s", b.Name, b.State)
	}

	m.mu.Lock()
	if b != nil {
		f.DenName = b.Name
	}
	err := m.listen(f)
	m.mu.Unlock()
	if err != nil {
		return err
	}

	pending := false
	if b != nil && !portEnabled(b, port, f.Protocol) {
		if err := m.enable(bctx, f); err != nil {
			m.mu.Lock()
			m.closeLocked(f)
			m.mu.Unlock()
			return err
		}
	} else if b == nil {
		pending = true
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	f.running = true
	f.enablePending = pending
	if waiting != "" {
		f.State, f.Message = model.ForwardWaiting, waiting
	} else {
		f.State, f.Message = model.ForwardListening, ""
	}
	m.save()
	m.emitLocked(ctx, EventStart, f, "")
	return nil
}

// startFailed sends the error event of a start, unless the den is gone.
func (m *Manager) startFailed(ctx context.Context, f *fwd, err error) {
	if statusOf(err) == http.StatusNotFound {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.emitLocked(ctx, EventError, f, err.Error())
}

// portEnabled reports whether b lists port as enabled for proto.
func portEnabled(b *model.Den, port int, proto string) bool {
	if proto == model.PortProtocolUDP {
		return slices.Contains(b.UDPPorts, port)
	}
	return slices.Contains(b.Ports, port)
}

// enable enables the port of f on the node, and records it when the node did
// not have the port at all.
func (m *Manager) enable(ctx context.Context, f *fwd) error {
	done, err := m.UsePort(ctx, f.Den, f.RemotePort, f.Protocol)
	if err != nil {
		return err
	}
	defer done()
	ports, err := m.node.Ports(ctx, f.Node, f.Den)
	if err != nil {
		return err
	}
	p, err := m.node.SetPort(ctx, f.Node, f.Den, f.RemotePort, f.Protocol, model.PortRequest{Enabled: new(true)})
	if err != nil || slices.ContainsFunc(ports, func(p model.Port) bool { return isPort(p, f.RemotePort, f.Protocol) }) {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordLocked(f, p.CreatedAt)
	m.save()
	return nil
}

// listen opens the local port of f. A local port 0 takes the remote port
// when it is free, else the next free port. Call it with m.mu held.
func (m *Manager) listen(f *fwd) error {
	if f.ln != nil {
		return nil
	}
	if m.closed {
		return errStops()
	}
	if f.LocalPort != 0 {
		ln, err := listenProto(f.Protocol, f.Bind, f.LocalPort)
		if err != nil {
			return m.listenError(f.Protocol, f.Bind, f.LocalPort, err)
		}
		m.serve(f, ln)
		return nil
	}
	for p := f.RemotePort; p <= min(f.RemotePort+100, 65535); p++ {
		if ln, err := listenProto(f.Protocol, f.Bind, p); err == nil {
			f.LocalPort = p
			m.serve(f, ln)
			return nil
		}
	}
	return conflict("no free local port from %d to %d", f.RemotePort, min(f.RemotePort+100, 65535))
}

// errInUse: a program answers on the local port.
var errInUse = errors.New("in use")

// listenProto listens on bind:port: a net.Listener for tcp, a
// net.PacketConn for udp.
func listenProto(proto, bind string, port int) (io.Closer, error) {
	if proto == model.PortProtocolUDP {
		// No probe: a dial cannot see a UDP listener. EADDRINUSE is the signal.
		return net.ListenPacket("udp", net.JoinHostPort(bind, strconv.Itoa(port)))
	}
	return listenFree(bind, port)
}

// listenFree listens on bind:port. It fails when a program already answers
// there: on macOS a listener on 127.0.0.1 can hide one on 0.0.0.0.
func listenFree(bind string, port int) (net.Listener, error) {
	probe := bind
	if ip := net.ParseIP(bind); ip != nil && ip.IsUnspecified() {
		probe = "127.0.0.1"
	}
	addr := net.JoinHostPort(bind, strconv.Itoa(port))
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(probe, strconv.Itoa(port)), 300*time.Millisecond); err == nil {
		c.Close()
		return nil, errInUse
	}
	return net.Listen("tcp", addr)
}

func (m *Manager) listenError(proto, bind string, port int, err error) error {
	free := 0
	for p := port + 1; p <= min(port+100, 65535); p++ {
		if ln, err := listenProto(proto, bind, p); err == nil {
			ln.Close()
			free = p
			break
		}
	}
	var e *Error
	switch {
	case errors.Is(err, errInUse) || errors.Is(err, syscall.EADDRINUSE) || m.usedByForward(proto, bind, port):
		e = conflict("port %d is in use by another program", port)
		e.Detail = model.DetailPortInUse
	case errors.Is(err, syscall.EACCES) || errors.Is(err, os.ErrPermission):
		e = conflict("port %d needs admin rights on this machine", port)
		e.Detail = model.DetailPortInUse
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		return badRequest("address %s is not on this machine", bind)
	default:
		return badRequest("listen on %s: %v", net.JoinHostPort(bind, strconv.Itoa(port)), err)
	}
	e.SuggestedPort = free
	if free != 0 {
		e.Message += fmt.Sprintf(". Port %d is free", free)
	}
	return e
}

// usedByForward reports whether another forward of proto listens on
// bind:port. Call it with m.mu held.
func (m *Manager) usedByForward(proto, bind string, port int) bool {
	for _, o := range m.list {
		if o.ln != nil && o.Protocol == proto && o.LocalPort == port && (o.Bind == bind || o.Bind == "0.0.0.0" || bind == "0.0.0.0") {
			return true
		}
	}
	return false
}

// serve takes ln as the listener of f. Call it with m.mu held.
func (m *Manager) serve(f *fwd, ln io.Closer) {
	f.ln = ln
	if pc, ok := ln.(net.PacketConn); ok {
		f.udp = m.udpRelay(f, pc)
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			f.udp.Serve(m.ctx)
		}()
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.accept(f, ln.(net.Listener))
	}()
}

// udpRelay makes the flow relay of a UDP forward. Call it with m.mu held.
func (m *Manager) udpRelay(f *fwd, pc net.PacketConn) *UDPRelay {
	ref, den, port, idle := f.Node, f.Den, f.RemotePort, f.IdleTimeoutSec
	return &UDPRelay{
		PC: pc,
		Dial: func(ctx context.Context) (DatagramConn, error) {
			return m.node.DialUDP(ctx, ref, den, port, idle)
		},
		Idle:   time.Duration(idle) * time.Second,
		In:     &f.bytesIn,
		Out:    &f.bytesOut,
		OnFlow: func() { f.accepted.Add(1) },
		Log:    m.log.With("forward", f.ID),
	}
}

// closeLocked closes the listener of f and its connections.
func (m *Manager) closeLocked(f *fwd) {
	if f.ln != nil {
		_ = f.ln.Close()
		f.ln = nil
	}
	for c := range f.conns {
		go func() { _ = c.Close() }()
	}
	clear(f.conns)
}

// stopLocked closes f and sends a stop event when it listened.
func (m *Manager) stopLocked(ctx context.Context, f *fwd) {
	listening := f.ln != nil
	m.closeLocked(f)
	if listening {
		m.emitLocked(ctx, EventStop, f, "")
	}
}

// track adds c to the connections of f while ln is its listener.
func (m *Manager) track(f *fwd, ln net.Listener, c io.Closer) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f.ln != io.Closer(ln) {
		return false
	}
	f.conns[c] = struct{}{}
	return true
}

func (m *Manager) untrack(f *fwd, c io.Closer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(f.conns, c)
}

func (m *Manager) accept(f *fwd, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// For example too many open files: wait, then accept again.
			m.log.Warn("accept", "forward", f.ID, "err", err)
			select {
			case <-m.ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.pipeConn(f, ln, conn)
		}()
	}
}

func (m *Manager) pipeConn(f *fwd, ln net.Listener, local net.Conn) {
	if !m.track(f, ln, local) {
		_ = local.Close()
		return
	}
	defer m.untrack(f, local)
	m.mu.Lock()
	ref, den, port := f.Node, f.Den, f.RemotePort
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
	remote, err := m.node.Dial(ctx, ref, den, port)
	cancel()
	if err != nil {
		_ = local.Close()
		m.log.Debug("dial den port", "forward", f.ID, "err", err)
		return
	}
	if !m.track(f, ln, remote) {
		_ = remote.Close()
		_ = local.Close()
		return
	}
	defer m.untrack(f, remote)
	f.accepted.Add(1)
	Pipe(local, remote, &f.bytesOut, &f.bytesIn)
}

// Pipe copies both ways with half-close, then closes both ends.
func Pipe(local net.Conn, remote Conn, out, in *atomic.Int64) {
	done := make(chan struct{}, 2)
	half := func(dst io.Writer, src io.Reader, n *atomic.Int64, closeWrite func() error) {
		buf := make([]byte, 64<<10)
		for {
			k, err := src.Read(buf)
			if k > 0 {
				if _, werr := dst.Write(buf[:k]); werr != nil {
					break
				}
				n.Add(int64(k))
			}
			if errors.Is(err, io.EOF) {
				_ = closeWrite()
				done <- struct{}{}
				return
			}
			if err != nil {
				break
			}
		}
		_ = local.Close()
		_ = remote.Close()
		done <- struct{}{}
	}
	localCloseWrite := func() error {
		if cw, ok := local.(interface{ CloseWrite() error }); ok {
			return cw.CloseWrite()
		}
		return nil
	}
	go half(remote, local, out, remote.CloseWrite)
	go half(local, remote, in, localCloseWrite)
	<-done
	<-done
	_ = local.Close()
	_ = remote.Close()
}

func (m *Manager) loop() {
	defer m.wg.Done()
	t := time.NewTicker(m.poll)
	defer t.Stop()
	m.check()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.check()
		}
	}
}

type denKey struct{ node, den string }

// check reads the dens of running forwards and moves each forward to the
// state of its den. It removes ephemeral forwards whose owner ended, and
// starts the removal of the added den ports that nothing uses.
func (m *Manager) check() {
	m.mu.Lock()
	keys, ended := map[denKey]bool{}, map[portKey]bool{}
	for _, f := range slices.Clone(m.list) {
		if f.OwnerPID > 0 && f.Mode == model.ForwardEphemeral && !m.alive(f.OwnerPID) {
			m.log.Info("the owner of a forward ended", "forward", f.ID, "pid", f.OwnerPID)
			m.stopLocked(m.ctx, f)
			m.dropLocked(f)
			ended[f.key()] = true
			continue
		}
		if f.running {
			keys[denKey{f.Node, f.Den}] = true
		}
	}
	if len(ended) > 0 {
		m.save()
		m.sweepLocked(m.ctx, func(a *addedPort) bool { return ended[a.key()] }, false)
	}
	now := time.Now()
	m.sweepLocked(m.ctx, func(a *addedPort) bool { return !a.looking && !now.Before(a.next) }, true)
	m.mu.Unlock()
	var wg sync.WaitGroup
	for k := range keys {
		wg.Go(func() { m.checkDen(k) })
	}
	wg.Wait()
}

func (m *Manager) checkDen(k denKey) {
	ctx, cancel := context.WithTimeout(m.ctx, 10*time.Second)
	defer cancel()
	b, err := m.node.Den(ctx, k.node, k.den)
	if m.ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	var fs []*fwd
	for _, f := range m.list {
		if f.running && f.Node == k.node && f.Den == k.den {
			fs = append(fs, f)
		}
	}
	m.mu.Unlock()
	for _, f := range fs {
		m.apply(ctx, f, b, err)
	}
}

// apply moves f to the state that the den answer b (or err) gives.
func (m *Manager) apply(ctx context.Context, f *fwd, b *model.Den, err error) {
	unlock := m.lock(f.ID)
	defer unlock()
	m.mu.Lock()
	if !f.running || m.findLocked(f.ID) == nil {
		m.mu.Unlock()
		return
	}
	pending := f.enablePending
	enabled := b != nil && portEnabled(b, f.RemotePort, f.Protocol)
	m.mu.Unlock()
	if err == nil && !enabled && pending && b.State == model.StateRunning {
		eerr := m.enable(ctx, f)
		m.mu.Lock()
		f.enablePending = false
		if eerr != nil {
			f.running = false
			m.closeLocked(f)
			f.State, f.Message = model.ForwardError, eerr.Error()
			m.emitLocked(ctx, EventError, f, eerr.Error())
			m.save()
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		enabled = true
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err != nil && statusOf(err) == http.StatusNotFound:
		f.running = false
		m.closeLocked(f)
		f.State, f.Message = model.ForwardError, "The den is gone"
		m.save()
		return
	case err != nil:
		f.State, f.Message = model.ForwardWaiting, "The node does not answer: "+err.Error()
		return
	}
	f.DenName = b.Name
	switch {
	case !enabled && !pending:
		f.running = false
		m.stopLocked(ctx, f)
		f.State, f.Message = model.ForwardDisabled, "Disabled on the node"
		m.save()
		return
	case f.ln == nil:
		if lerr := m.listen(f); lerr != nil {
			if f.State != model.ForwardError || f.Message != lerr.Error() {
				m.emitLocked(ctx, EventError, f, lerr.Error())
			}
			f.State, f.Message = model.ForwardError, lerr.Error()
			return
		}
	}
	if b.State != model.StateRunning {
		f.State, f.Message = model.ForwardWaiting, fmt.Sprintf("Den %s is %s", b.Name, b.State)
		return
	}
	f.State, f.Message = model.ForwardListening, ""
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
