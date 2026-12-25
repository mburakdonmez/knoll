package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/model"
)

// PortOpener is an optional part of Backend: it opens a den port of the
// local node in the process, without a WebSocket.
type PortOpener interface {
	OpenLocalPort(ctx context.Context, den string, port int) (forward.Conn, error)
	OpenLocalUDP(ctx context.Context, den string, port, idleSec int) (forward.DatagramConn, error)
}

// Times of forward.Config, 0 for the default. Tests shorten them.
var forwardPoll, forwardPortRetry time.Duration

func (h *Hub) forwardRoutes() {
	h.mux.HandleFunc("GET /api/v1/local/forwards", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		writeJSON(w, http.StatusOK, h.forwards.List(q.Get("node"), q.Get("den")))
	})
	h.mux.HandleFunc("POST /api/v1/local/forwards", func(w http.ResponseWriter, r *http.Request) {
		var req model.ForwardRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		f, err := h.forwards.Create(withClient(r.Context(), r), req)
		if err != nil {
			h.writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, f)
	})
	h.mux.HandleFunc("GET /api/v1/local/forwards/{id}", func(w http.ResponseWriter, r *http.Request) {
		h.respond(w, func() (any, error) { return h.forwards.Get(r.PathValue("id")) })
	})
	h.mux.HandleFunc("PATCH /api/v1/local/forwards/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p model.ForwardPatch
		if !decodeJSON(w, r, &p) {
			return
		}
		h.respond(w, func() (any, error) { return h.forwards.Update(withClient(r.Context(), r), r.PathValue("id"), p) })
	})
	h.mux.HandleFunc("DELETE /api/v1/local/forwards/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := h.forwards.Remove(withClient(r.Context(), r), r.PathValue("id")); err != nil {
			h.writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// hubNode is the forward.Node of the hub: the local Node API, or the relay
// of a profile for the other node refs.
type hubNode struct{ h *Hub }

func denRest(den string) string { return "/api/v1/dens/" + url.PathEscape(den) }

func (n hubNode) Den(ctx context.Context, node, den string) (*model.Den, error) {
	var b model.Den
	if err := n.h.nodeJSON(ctx, http.MethodGet, node, denRest(den), nil, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

func (n hubNode) Ports(ctx context.Context, node, den string) ([]model.Port, error) {
	var ps []model.Port
	err := n.h.nodeJSON(ctx, http.MethodGet, node, denRest(den)+"/ports", nil, &ps)
	return ps, err
}

func (n hubNode) SetPort(ctx context.Context, node, den string, port int, protocol string, req model.PortRequest) (p model.Port, err error) {
	path, err := n.portPath(ctx, node, den, port, protocol)
	if err != nil {
		return p, err
	}
	err = n.h.nodeJSON(context.WithValue(ctx, ownCall{}, true), http.MethodPut, node, path, req, &p)
	return p, err
}

func (n hubNode) DeletePort(ctx context.Context, node, den string, port int, protocol string) error {
	path, err := n.portPath(ctx, node, den, port, protocol)
	if err != nil {
		return err
	}
	return n.h.nodeJSON(ctx, http.MethodDelete, node, path, nil, nil)
}

// portPath is the Node API path of a port. An old node ignores
// ?protocol=udp and acts on the TCP port, so udp needs the node feature.
func (n hubNode) portPath(ctx context.Context, node, den string, port int, protocol string) (string, error) {
	path := denRest(den) + "/ports/" + strconv.Itoa(port)
	if protocol != model.PortProtocolUDP {
		return path, nil
	}
	if err := n.requireUDP(ctx, node); err != nil {
		return "", err
	}
	return path + "?protocol=udp", nil
}

// requireUDP is a 409 needs_upgrade error for a node without UDP ports.
func (n hubNode) requireUDP(ctx context.Context, node string) error {
	var info model.NodeInfo
	if err := n.h.nodeJSON(ctx, http.MethodGet, node, "/api/v1/node", nil, &info); err != nil {
		return err
	}
	if model.HasFeature(info.Version, info.APIFeatures, model.FeatureUDP) {
		return nil
	}
	since := model.NodeFeatureSince[model.FeatureUDP]
	return &forward.Error{Status: http.StatusConflict, ErrorDetail: model.ErrorDetail{
		Code: model.ErrConflict, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("node %s needs Knoll v%s for UDP (it runs %s)", info.Name, since, info.Version),
	}}
}

// Dial opens the local node port in the process, and a relay node port
// through a tunnel to the relay of its profile.
func (n hubNode) Dial(ctx context.Context, node, den string, port int) (forward.Conn, error) {
	if id, local := n.h.b.LocalNode(); local != nil && node == id {
		po, ok := n.h.b.(PortOpener)
		if !ok {
			return nil, &Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "this process cannot open local ports"}
		}
		return po.OpenLocalPort(ctx, den, port)
	}
	c, nodeID, err := n.relayClient(node)
	if err != nil {
		return nil, err
	}
	// The same tunnel dial as `knoll den forward` of the CLI.
	return c.DialPort(ctx, nodeID, den, port)
}

// DialUDP opens one UDP flow: in the process on the local node, else
// through the relay of the profile.
func (n hubNode) DialUDP(ctx context.Context, node, den string, port, idleSec int) (forward.DatagramConn, error) {
	if id, local := n.h.b.LocalNode(); local != nil && node == id {
		po, ok := n.h.b.(PortOpener)
		if !ok {
			return nil, &Error{Status: http.StatusServiceUnavailable, Code: model.ErrUnavailable, Message: "this process cannot open local ports"}
		}
		return po.OpenLocalUDP(ctx, den, port, idleSec)
	}
	c, nodeID, err := n.relayClient(node)
	if err != nil {
		return nil, err
	}
	u, err := c.DialUDP(ctx, nodeID, den, port, idleSec)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// relayClient is the client of the relay of a node ref and the node id there.
func (n hubNode) relayClient(node string) (*apiclient.Client, string, error) {
	profile, team, nodeID, ok := ParseRef(node)
	if !ok {
		return nil, "", NotFound("no such node")
	}
	e, err := n.h.profiles.Get(profile)
	if err != nil {
		return nil, "", err
	}
	return apiclient.New(e.RelayURL, e.Session).WithTeam(team), nodeID, nil
}

// nodeJSON calls the Node API of a hub node ref with a JSON body and reads
// a JSON answer into out (nil: none). A node error keeps its status and code.
func (h *Hub) nodeJSON(ctx context.Context, method, node, path string, in, out any) error {
	var body io.Reader
	var size int64
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(data), int64(len(data))
	}
	resp, err := h.nodeSend(ctx, method, url.PathEscape(node), path, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var eb model.ErrorBody
		if json.Unmarshal(raw, &eb) == nil && eb.Error.Code != "" {
			return &Error{Status: resp.StatusCode, Code: eb.Error.Code, Message: eb.Error.Message}
		}
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return &Error{Status: resp.StatusCode, Code: model.ErrUnavailable, Message: fmt.Sprintf("node %s: %s", node, msg)}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}
