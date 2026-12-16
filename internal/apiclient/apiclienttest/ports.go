package apiclienttest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/mburakdonmez/knoll/internal/model"
)

// portState keeps the forwarded ports, listening sockets and open tunnels.
type portState struct {
	ports     map[string]map[int]*model.Port // den id -> port
	udpPorts  map[string]map[int]*model.Port // den id -> UDP port
	listening map[string][]model.ListeningPort
	tunnels   map[string]map[*websocket.Conn]struct{} // den id/port -> open tunnels
	putReqs   []model.PortRequest
}

// SetListening sets what GET .../listening answers for a den.
func (h *Hub) SetListening(den string, ports []model.ListeningPort) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ports.listening[den] = slices.Clone(ports)
}

// Ports returns the forwarded ports of a den, ascending.
func (h *Hub) Ports(den string) []model.Port {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.portList(den)
}

// PortRequests returns the PUT .../ports/{port} bodies received so far.
func (h *Hub) PortRequests() []model.PortRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ports.putReqs)
}

func (h *Hub) portList(den string) []model.Port {
	out := []model.Port{}
	for _, p := range h.ports.ports[den] {
		out = append(out, *p)
	}
	slices.SortFunc(out, func(a, b model.Port) int { return a.Port - b.Port })
	n := len(out)
	for _, p := range h.ports.udpPorts[den] {
		out = append(out, *p)
	}
	slices.SortFunc(out[n:], func(a, b model.Port) int { return a.Port - b.Port })
	return out
}

// portTable is the port map of the ?protocol= of r.
func (h *Hub) portTable(r *http.Request) map[string]map[int]*model.Port {
	if r.URL.Query().Get("protocol") == model.PortProtocolUDP {
		return h.ports.udpPorts
	}
	return h.ports.ports
}

func udpKey(den string, port int) string { return "udp:" + tunnelKey(den, port) }

func tunnelKey(den string, port int) string { return den + "/" + strconv.Itoa(port) }

// syncPorts sets b.Ports and closes the tunnels of ports that are not enabled.
func (h *Hub) syncPorts(b *model.Den) {
	b.Ports, b.UDPPorts = nil, nil
	for _, p := range h.portList(b.ID) {
		udp := p.Protocol == model.PortProtocolUDP
		switch {
		case p.Enabled && udp:
			b.UDPPorts = append(b.UDPPorts, p.Port)
		case p.Enabled:
			b.Ports = append(b.Ports, p.Port)
		case udp:
			h.closeKey(udpKey(b.ID, p.Port), 4001, "port disabled")
		default:
			h.closeTunnels(b.ID, p.Port, 4001, "port disabled")
		}
	}
}

func (h *Hub) closeTunnels(den string, port int, code websocket.StatusCode, reason string) {
	h.closeKey(tunnelKey(den, port), code, reason)
}

func (h *Hub) closeKey(key string, code websocket.StatusCode, reason string) {
	for c := range h.ports.tunnels[key] {
		go func() { _ = c.Close(code, reason) }()
	}
	delete(h.ports.tunnels, key)
}

func (h *Hub) portRoutes(mux *http.ServeMux) {
	h.ports = portState{
		ports:     map[string]map[int]*model.Port{},
		udpPorts:  map[string]map[int]*model.Port{},
		listening: map[string][]model.ListeningPort{},
		tunnels:   map[string]map[*websocket.Conn]struct{}{},
	}
	const base = "/api/v1/nodes/{node}/api/v1/dens/{id}"
	mux.HandleFunc("GET "+base+"/ports", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		writeJSON(w, 200, h.portList(b.ID))
	}))
	mux.HandleFunc("PUT "+base+"/ports/{port}", h.withDen(h.putPort))
	mux.HandleFunc("DELETE "+base+"/ports/{port}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		port, ok := portValue(w, r)
		if !ok {
			return
		}
		table := h.portTable(r)
		if table[b.ID][port] == nil {
			writeError(w, 404, model.ErrNotFound, "port "+strconv.Itoa(port)+" not found")
			return
		}
		delete(table[b.ID], port)
		if r.URL.Query().Get("protocol") == model.PortProtocolUDP {
			h.closeKey(udpKey(b.ID, port), 4001, "port disabled")
		} else {
			h.closeTunnels(b.ID, port, 4001, "port disabled")
		}
		h.syncPorts(b)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET "+base+"/listening", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if b.State != model.StateRunning {
			writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State))
			return
		}
		out := []model.ListeningPort{}
		for _, l := range h.ports.listening[b.ID] {
			if l.Protocol != model.PortProtocolUDP || r.URL.Query().Get("protocol") == "all" {
				out = append(out, l)
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("GET "+base+"/ports/{port}/tunnel", h.tunnel)
	mux.HandleFunc("GET "+base+"/ports/{port}/udp", h.udp)
	mux.HandleFunc("POST /api/v1/port-urls", h.portURL)
}

func portValue(w http.ResponseWriter, r *http.Request) (int, bool) {
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		writeError(w, 400, model.ErrBadRequest, "port must be 1-65535")
		return 0, false
	}
	return port, true
}

func (h *Hub) putPort(w http.ResponseWriter, r *http.Request, b *model.Den) {
	port, ok := portValue(w, r)
	if !ok {
		return
	}
	var req model.PortRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	h.ports.putReqs = append(h.ports.putReqs, req)
	table, proto := h.portTable(r), model.PortProtocolTCP
	if r.URL.Query().Get("protocol") == model.PortProtocolUDP {
		proto = model.PortProtocolUDP
	}
	if table[b.ID] == nil {
		table[b.ID] = map[int]*model.Port{}
	}
	p := table[b.ID][port]
	if p == nil {
		p = &model.Port{Port: port, Protocol: proto, Enabled: true, CreatedBy: "local", CreatedAt: time.Now().UTC()}
		table[b.ID][port] = p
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
	h.syncPorts(b)
	writeJSON(w, 200, p)
}

// tunnel echoes binary frames. An eof text frame is answered with eof and
// a normal close, after the echo of every byte before it.
func (h *Hub) tunnel(w http.ResponseWriter, r *http.Request) {
	port, ok := portValue(w, r)
	if !ok {
		return
	}
	h.mu.Lock()
	b, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
	switch {
	case b == nil:
		h.mu.Unlock()
		writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
		return
	case b.State != model.StateRunning:
		h.mu.Unlock()
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State))
		return
	case h.ports.ports[b.ID][port] == nil || !h.ports.ports[b.ID][port].Enabled:
		h.mu.Unlock()
		writeError(w, 409, model.ErrConflict, "port "+strconv.Itoa(port)+" is not enabled")
		return
	}
	den := b.ID
	h.mu.Unlock()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(-1)
	key := tunnelKey(den, port)
	h.mu.Lock()
	if h.ports.tunnels[key] == nil {
		h.ports.tunnels[key] = map[*websocket.Conn]struct{}{}
	}
	h.ports.tunnels[key][c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.ports.tunnels[key], c)
		h.mu.Unlock()
	}()
	ctx := context.Background()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			if strings.Contains(string(data), `"eof"`) {
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"eof"}`))
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
			continue
		}
		if err := c.Write(ctx, websocket.MessageBinary, data); err != nil {
			return
		}
	}
}

func (h *Hub) portURL(w http.ResponseWriter, r *http.Request) {
	var req model.PortURLRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	b, _ := h.lookup(req.Node, req.Den)
	if b == nil {
		writeError(w, 404, model.ErrNotFound, "den "+req.Den+" not found")
		return
	}
	p := h.ports.ports[b.ID][req.Port]
	if p == nil || !p.Enabled || !p.HTTP {
		writeError(w, 409, model.ErrConflict, "port "+strconv.Itoa(req.Port)+" is not an enabled HTTP port")
		return
	}
	token := "t-" + b.ID + "-" + strconv.Itoa(req.Port)
	u := h.Server.URL + "/p/" + token + "/"
	writeJSON(w, 200, model.PortURL{URL: u, BrowserURL: u, ExpiresAt: time.Now().Add(24 * time.Hour).UTC()})
}

// NodeAPI serves the Node API of one node ("/api/v1/dens/..."), as the
// local Node API of a hub: it calls the hub paths of node with the token.
func (h *Hub) NodeAPI(node string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/api/v1/nodes/" + node + r.URL.Path
		r2.URL.RawPath = ""
		r2.RequestURI = r2.URL.RequestURI()
		r2.Header.Set("Authorization", "Bearer "+h.Token)
		h.Server.Config.Handler.ServeHTTP(w, r2)
	})
}

// udp echoes each datagram message of a UDP flow.
func (h *Hub) udp(w http.ResponseWriter, r *http.Request) {
	port, ok := portValue(w, r)
	if !ok {
		return
	}
	h.mu.Lock()
	b, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
	switch {
	case b == nil:
		h.mu.Unlock()
		writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
		return
	case b.State != model.StateRunning:
		h.mu.Unlock()
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State))
		return
	case h.ports.udpPorts[b.ID][port] == nil || !h.ports.udpPorts[b.ID][port].Enabled:
		h.mu.Unlock()
		writeError(w, 409, model.ErrConflict, "UDP port "+strconv.Itoa(port)+" is not enabled")
		return
	}
	key := udpKey(b.ID, port)
	h.mu.Unlock()
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	h.mu.Lock()
	if h.ports.tunnels[key] == nil {
		h.ports.tunnels[key] = map[*websocket.Conn]struct{}{}
	}
	h.ports.tunnels[key][c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.ports.tunnels[key], c)
		h.mu.Unlock()
	}()
	ctx := context.Background()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if err := c.Write(ctx, typ, data); err != nil {
			return
		}
	}
}
