package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// portRunner is what the port endpoints need from the runner.
type portRunner interface {
	Ports(ctx context.Context, id string) ([]model.Port, error)
	SetPort(ctx context.Context, id string, port int, protocol string, req model.PortRequest, createdBy string) (model.Port, error)
	DeletePort(ctx context.Context, id string, port int, protocol string) error
	Listening(ctx context.Context, id string, all bool) ([]model.ListeningPort, error)
	CheckPort(ctx context.Context, id string, port int, protocol, kind string) error
	OpenPort(ctx context.Context, id string, port int, kind string, idle time.Duration) (runner.PortConn, error)
	OpenUDP(ctx context.Context, id string, port int, idle time.Duration) (runner.UDPConn, error)
}

// WebSocket close codes of a port tunnel that the node ends.
const (
	closePortDisabled websocket.StatusCode = 4001
	closePortIdle     websocket.StatusCode = 4002
	closePortStopped  websocket.StatusCode = 4003
)

// portHost is the transport host of a den port: the pool key of the HTTP proxy.
const portHost = ".den"

type ports struct {
	r         portRunner
	fail      func(w http.ResponseWriter, req *http.Request, err error)
	logEvent  func(e model.ActivityEvent, err error) // nil: no activity log
	transport *http.Transport
}

func newPorts(r portRunner, fail func(http.ResponseWriter, *http.Request, error)) *ports {
	p := &ports{r: r, fail: fail}
	p.transport = &http.Transport{
		Proxy:                 nil,
		DialContext:           p.dial,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
	}
	return p
}

func (p *ports) mount(mux *http.ServeMux) {
	mux.Handle("/api/v1/dens/{id}/ports", methods{http.MethodGet: p.list})
	mux.Handle("/api/v1/dens/{id}/ports/{port}", methods{http.MethodPut: p.put, http.MethodDelete: p.delete})
	mux.Handle("/api/v1/dens/{id}/ports/{port}/tunnel", methods{http.MethodGet: p.tunnel})
	mux.Handle("/api/v1/dens/{id}/ports/{port}/udp", methods{http.MethodGet: p.udp})
	mux.HandleFunc("/api/v1/dens/{id}/ports/{port}/http", func(w http.ResponseWriter, req *http.Request) {
		// Relative, so it works under every prefix of a hub or relay.
		w.Header().Set("Location", "http/")
		w.WriteHeader(http.StatusPermanentRedirect)
	})
	mux.HandleFunc("/api/v1/dens/{id}/ports/{port}/http/{rest...}", p.proxy)
	mux.Handle("/api/v1/dens/{id}/listening", methods{http.MethodGet: p.listening})
}

func portParam(req *http.Request) (int, error) {
	n, err := strconv.Atoi(req.PathValue("port"))
	if err != nil || n < 1 || n > 65535 {
		return 0, &runner.Error{Code: model.ErrBadRequest, Message: "port must be a number from 1 to 65535"}
	}
	return n, nil
}

// creator is the user of a request through a relay, else "local".
func creator(req *http.Request) string {
	if _, linked := runner.LinkFromContext(req.Context()); linked {
		if u := req.Header.Get("X-Knoll-User"); u != "" {
			return u
		}
	}
	return "local"
}

func (p *ports) list(w http.ResponseWriter, req *http.Request) {
	ps, err := p.r.Ports(req.Context(), req.PathValue("id"))
	if err != nil {
		p.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, ps)
}

func (p *ports) put(w http.ResponseWriter, req *http.Request) {
	port, err := portParam(req)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	var body model.PortRequest
	if err := decode(w, req, &body); err != nil {
		p.fail(w, req, err)
		return
	}
	id, proto := req.PathValue("id"), protocolParam(req)
	existed := false
	if before, err := p.r.Ports(req.Context(), id); err == nil {
		for _, b := range before {
			existed = existed || b.Port == port && b.Protocol == proto
		}
	}
	out, err := p.r.SetPort(req.Context(), id, port, proto, body, creator(req))
	name := portText(port, proto)
	action, text := "port.update", "Changed "+name
	switch {
	case body.Enabled != nil && !*body.Enabled:
		action, text = "port.disable", "Disabled "+name
	case !existed || body.Enabled != nil:
		action, text = "port.enable", "Enabled "+name
	}
	e := event(req, id, model.ActivityGroupPorts, action)
	e.Target, e.Text = strconv.Itoa(port), text
	e.Details = map[string]any{"port": port, "name": out.Name, "http": out.HTTP, "protocol": proto}
	p.log(e, err)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (p *ports) log(e model.ActivityEvent, err error) {
	if p.logEvent != nil && !runner.SkipEvent(err) {
		p.logEvent(e, err)
	}
}

func (p *ports) delete(w http.ResponseWriter, req *http.Request) {
	port, err := portParam(req)
	proto := protocolParam(req)
	if err == nil {
		err = p.r.DeletePort(req.Context(), req.PathValue("id"), port, proto)
	}
	if err == nil {
		e := event(req, req.PathValue("id"), model.ActivityGroupPorts, "port.delete")
		e.Target, e.Text = strconv.Itoa(port), "Removed "+portText(port, proto)
		e.Details = map[string]any{"port": port, "protocol": proto}
		p.log(e, err)
	}
	if err != nil {
		p.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// protocolParam is ?protocol= of a port call: "" is tcp. The runner
// refuses other values.
func protocolParam(req *http.Request) string {
	if p := req.URL.Query().Get("protocol"); p != "" {
		return p
	}
	return model.PortProtocolTCP
}

func portText(port int, proto string) string {
	if proto == model.PortProtocolUDP {
		return fmt.Sprintf("UDP port %d", port)
	}
	return fmt.Sprintf("port %d", port)
}

func (p *ports) listening(w http.ResponseWriter, req *http.Request) {
	all := false
	switch q := req.URL.Query().Get("protocol"); q {
	case "", model.PortProtocolTCP:
	case "all":
		all = true
	default:
		p.fail(w, req, &runner.Error{Code: model.ErrBadRequest, Message: fmt.Sprintf("protocol must be tcp or all (got %q)", q)})
		return
	}
	ls, err := p.r.Listening(req.Context(), req.PathValue("id"), all)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, ls)
}

// idleParam reads ?idle= (seconds, 1 to 86400); 0 when it is missing.
func idleParam(req *http.Request) (time.Duration, error) {
	s := req.URL.Query().Get("idle")
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 86400 {
		return 0, &runner.Error{Code: model.ErrBadRequest, Message: "idle must be a number of seconds from 1 to 86400"}
	}
	return time.Duration(n) * time.Second, nil
}

// udp carries one UDP flow to a den port over a WebSocket: each binary
// message is one datagram, both ways.
func (p *ports) udp(w http.ResponseWriter, req *http.Request) {
	port, err := portParam(req)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	idle, err := idleParam(req)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	// The flow opens before the upgrade so errors are plain HTTP errors.
	conn, err := p.r.OpenUDP(req.Context(), req.PathValue("id"), port, idle)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	defer conn.Close()
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(maxDatagram)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()

	up := make(chan error, 1)
	go func() {
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				up <- err
				return
			}
			if typ != websocket.MessageBinary {
				up <- errors.New("text message on a UDP flow")
				return
			}
			if err := conn.WriteDatagram(data); err != nil {
				up <- err
				return
			}
		}
	}()
	down := make(chan error, 1)
	go func() {
		buf := make([]byte, maxDatagram)
		for {
			n, err := conn.ReadDatagram(buf)
			if err != nil {
				down <- err
				return
			}
			if err := c.Write(ctx, websocket.MessageBinary, buf[:n]); err != nil {
				down <- err
				return
			}
		}
	}()
	select {
	case err := <-up:
		if reason := conn.Reason(); reason != "" {
			c.Close(closeCode(reason), reason)
		} else if err != nil && websocket.CloseStatus(err) == -1 && ctx.Err() == nil {
			c.Close(websocket.StatusUnsupportedData, err.Error())
		}
	case <-down:
		if reason := conn.Reason(); reason != "" {
			c.Close(closeCode(reason), reason)
		} else {
			c.Close(websocket.StatusInternalError, "UDP relay ended")
		}
	case <-conn.Done():
		reason := conn.Reason()
		c.Close(closeCode(reason), reason)
	}
}

type tunnelMsg struct {
	Type string `json:"type"`
}

var eofMsg = []byte(`{"type":"eof"}`)

// errClientEOF marks the eof message of the client: not an error.
var errClientEOF = errors.New("client sent eof")

func closeCode(reason string) websocket.StatusCode {
	switch reason {
	case runner.ReasonDisabled:
		return closePortDisabled
	case runner.ReasonIdle:
		return closePortIdle
	case runner.ReasonStopped:
		return closePortStopped
	}
	return websocket.StatusInternalError
}

// tunnel carries one TCP connection to a den port over a WebSocket:
// binary frames are bytes, a text frame {"type":"eof"} is a half-close.
func (p *ports) tunnel(w http.ResponseWriter, req *http.Request) {
	port, err := portParam(req)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	idle, err := idleParam(req)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	// The port opens before the upgrade so errors are plain HTTP errors.
	conn, err := p.r.OpenPort(req.Context(), req.PathValue("id"), port, runner.PortTunnel, idle)
	if err != nil {
		p.fail(w, req, err)
		return
	}
	defer conn.Close()
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(maxWSFrame)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()

	up := make(chan error, 2)
	go func() {
		buf := make([]byte, 32<<10)
		sawEOF := false
		for {
			typ, r, err := c.Reader(ctx)
			if err != nil {
				up <- err
				return
			}
			switch {
			case typ == websocket.MessageBinary && !sawEOF:
				if _, err := io.CopyBuffer(conn, r, buf); err != nil {
					up <- err
					return
				}
			case typ == websocket.MessageText:
				data, err := io.ReadAll(io.LimitReader(r, 1024))
				var m tunnelMsg
				if err == nil && json.Unmarshal(data, &m) == nil && m.Type == "eof" && !sawEOF {
					sawEOF = true
					_ = conn.CloseWrite()
					up <- errClientEOF
				}
			default:
				up <- errors.New("data after eof")
				return
			}
		}
	}()
	down := make(chan error, 1)
	go func() {
		buf := make([]byte, 64<<10)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				if werr := c.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					down <- werr
					return
				}
			}
			if errors.Is(err, io.EOF) {
				down <- c.Write(ctx, websocket.MessageText, eofMsg)
				return
			}
			if err != nil {
				down <- err
				return
			}
		}
	}()

	clientDone, portDone := false, false
	for !clientDone || !portDone {
		select {
		case err := <-up:
			if errors.Is(err, errClientEOF) {
				clientDone = true
				continue
			}
			if reason := conn.Reason(); reason != "" {
				c.Close(closeCode(reason), reason)
			}
			return // the client closed or failed
		case err := <-down:
			if err != nil {
				if reason := conn.Reason(); reason != "" {
					c.Close(closeCode(reason), reason)
				} else {
					c.Close(websocket.StatusInternalError, "port connection failed")
				}
				return
			}
			portDone = true
		case <-conn.Done():
			reason := conn.Reason()
			c.Close(closeCode(reason), reason)
			return
		}
	}
	c.Close(websocket.StatusNormalClosure, "")
}

// dial opens a connection to the den port named by addr (<id>.den:<port>).
func (p *ports) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, ps, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(ps)
	if err != nil {
		return nil, err
	}
	return p.r.OpenPort(ctx, strings.TrimSuffix(host, portHost), port, runner.PortHTTP, 0)
}

// proxy serves the app on an HTTP port. Paths after .../http go to the app
// as they are; the app sees Host localhost:<port>. WebSockets pass through.
func (p *ports) proxy(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	port, err := portParam(req)
	if err == nil {
		err = p.r.CheckPort(req.Context(), id, port, model.PortProtocolTCP, runner.PortHTTP)
	}
	if err != nil {
		p.fail(w, req, err)
		return
	}
	escaped := req.URL.EscapedPath()
	marker := "/ports/" + req.PathValue("port") + "/http"
	i := strings.Index(escaped, marker)
	if i < 0 {
		p.fail(w, req, &runner.Error{Code: model.ErrBadRequest, Message: "bad path"})
		return
	}
	rawPath := escaped[i+len(marker):]
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = id + portHost + ":" + strconv.Itoa(port)
			pr.Out.URL.RawPath = rawPath
			pr.Out.URL.Path = req.PathValue("rest")
			if !strings.HasPrefix(pr.Out.URL.Path, "/") {
				pr.Out.URL.Path = "/" + pr.Out.URL.Path
			}
			pr.Out.Host = "localhost:" + strconv.Itoa(port)
			for k := range pr.Out.Header {
				if strings.HasPrefix(k, "X-Knoll-") {
					pr.Out.Header.Del(k)
				}
			}
			for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := pr.In.Header.Get(k); v != "" {
					pr.Out.Header.Set(k, v)
				}
			}
		},
		Transport:     p.transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var re *runner.Error
			if errors.As(err, &re) {
				p.fail(w, r, re)
				return
			}
			if r.Context().Err() != nil {
				return
			}
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the app on port "+strconv.Itoa(port)+" did not answer: "+err.Error())
		},
	}
	rp.ServeHTTP(w, req)
}
