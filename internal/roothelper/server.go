package roothelper

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/user"
	"sort"
	"strconv"
	"sync"
	"time"
)

// maxRequest is the size limit of one request line (a daemon.json travels inline).
const maxRequest = 1 << 20

// Caller is the user at the other end of a connection, as the kernel reports it.
type Caller struct {
	UID  int
	SID  string // Windows
	Name string
	Home string
}

// Call is one request that a handler serves.
type Call struct {
	Caller Caller
	Config *Config
	Args   json.RawMessage
	Log    *slog.Logger
	out    func(Frame) error
	server *Server
}

// Restart makes the helper exit after this reply; the service manager starts the new binary.
func (c *Call) Restart() {
	if c.server != nil {
		c.server.requestRestart()
	}
}

// Decode reads the arguments into v; an unknown field is an error.
func (c *Call) Decode(v any) error {
	if len(c.Args) == 0 {
		return Errorf(CodeBadArgs, "the operation needs arguments")
	}
	dec := json.NewDecoder(bytes.NewReader(c.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Errorf(CodeBadArgs, "bad arguments: %v", err)
	}
	return nil
}

// Line sends one output line to the caller and logs it.
func (c *Call) Line(s string) {
	c.Log.Info(s)
	_ = c.out(Frame{Line: s})
}

// Handler serves one operation. Its result goes to the caller as JSON.
type Handler func(ctx context.Context, c *Call) (any, error)

// Handlers are the operations of a helper, by name.
type Handlers map[string]Handler

// Server is the helper: it serves Handlers on a listener for the users of Config.
type Server struct {
	Config   *Config
	Handlers Handlers
	Version  string
	Log      *slog.Logger
	// Peer reads the caller of a connection (default: the kernel credentials of the socket).
	Peer func(net.Conn) (Caller, error)
	// AfterReply runs after the reply of a request whose handler asked for it (helper.update: restart).
	AfterReply func()

	mu      sync.Mutex
	restart bool
}

func (s *Server) requestRestart() {
	s.mu.Lock()
	s.restart = true
	s.mu.Unlock()
}

// Ops are the operation names of the server, sorted.
func (s *Server) Ops() []string {
	ops := []string{OpPing}
	for k := range s.Handlers {
		ops = append(ops, k)
	}
	sort.Strings(ops)
	return ops
}

// Serve accepts connections until ctx ends or the listener fails.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		go func() {
			s.ServeConn(ctx, conn)
			s.mu.Lock()
			restart := s.restart
			s.mu.Unlock()
			if restart && s.AfterReply != nil {
				s.AfterReply()
			}
		}()
	}
}

// ServeConn serves the one request of conn.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	enc := json.NewEncoder(conn)
	var wmu sync.Mutex
	out := func(f Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return enc.Encode(f)
	}
	fail := func(err error) {
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Code: CodeFailed, Msg: err.Error()}
		}
		_ = out(Frame{Done: true, Err: e})
	}
	peer := s.Peer
	if peer == nil {
		peer = peerCaller
	}
	caller, err := peer(conn)
	if err != nil {
		log.Warn("refused a connection: no peer credentials", "err", err)
		fail(Errorf(CodeDenied, "the helper cannot read who you are: %v", err))
		return
	}
	log = log.With("uid", caller.UID)
	if caller.SID != "" {
		log = log.With("sid", caller.SID)
	}
	if !s.Config.Allowed(caller.UID, caller.SID) {
		log.Warn("refused a caller that the config does not allow")
		fail(Errorf(CodeDenied, "user %s may not use the Knoll root helper", callerName(caller)))
		return
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReaderSize(io.LimitReader(conn, maxRequest+1), 64<<10).ReadBytes('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		fail(Errorf(CodeBadArgs, "read the request: %v", err))
		return
	}
	conn.SetReadDeadline(time.Time{})
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		fail(Errorf(CodeBadArgs, "bad request: %v", err))
		return
	}
	log = log.With("op", req.Op)
	if req.V != ProtocolVersion {
		log.Warn("refused a request of another protocol", "v", req.V)
		fail(Errorf(CodeBadArgs, "protocol %d: this helper speaks %d", req.V, ProtocolVersion))
		return
	}
	if req.Op == OpPing {
		log.Debug("ping")
		res, _ := json.Marshal(PingResult{Version: s.Version, Ops: s.Ops(), UID: caller.UID, Binaries: s.Config.AllowedBinaries()})
		_ = out(Frame{Done: true, Result: res})
		return
	}
	h, ok := s.Handlers[req.Op]
	if !ok {
		log.Warn("refused an unknown operation")
		fail(Errorf(CodeUnknown, "the helper has no operation %q", req.Op))
		return
	}
	if u, err := user.LookupId(strconv.Itoa(caller.UID)); err == nil && caller.SID == "" {
		caller.Name, caller.Home = u.Username, u.HomeDir
	}
	log.Info("operation", "args", string(req.Args))
	start := time.Now()
	res, err := h(ctx, &Call{Caller: caller, Config: s.Config, Args: req.Args, Log: log, out: out, server: s})
	if err != nil {
		log.Warn("operation failed", "err", err, "took", time.Since(start).Round(time.Millisecond))
		fail(err)
		return
	}
	log.Info("operation done", "took", time.Since(start).Round(time.Millisecond))
	var raw json.RawMessage
	if res != nil {
		if raw, err = json.Marshal(res); err != nil {
			fail(err)
			return
		}
	}
	_ = out(Frame{Done: true, Result: raw})
}

// RunLocal runs handler h in this process for a caller that is root already (Knoll that runs as root).
func RunLocal(ctx context.Context, h Handler, cfg *Config, args, result any, line func(string)) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	c := &Call{Caller: Caller{UID: 0, Name: "root"}, Config: cfg, Args: raw, Log: slog.Default().With("component", "roothelper"),
		out: func(f Frame) error {
			if line != nil {
				line(f.Line)
			}
			return nil
		}}
	res, err := h(ctx, c)
	if err != nil || result == nil || res == nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, result)
}

func callerName(c Caller) string {
	if c.SID != "" {
		return c.SID
	}
	if u, err := user.LookupId(strconv.Itoa(c.UID)); err == nil {
		return fmt.Sprintf("%s (uid %d)", u.Username, c.UID)
	}
	return fmt.Sprintf("uid %d", c.UID)
}
