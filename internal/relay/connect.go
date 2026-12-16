package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/entrance"
	"github.com/mburakdonmez/knoll/internal/model"
)

// handleEntranceConnect is GET /api/v1/teams/{team}/entrances/{name}/connect:
// one WebSocket is one TCP connection (tunnel protocol) or one UDP flow (one
// message is one datagram) to the target of a connect entrance.
func (rl *Relay) handleEntranceConnect(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	ctx := r.Context()
	name := r.PathValue("name")
	e, err := rl.entranceNamed(ctx, tc.Team.ID, name)
	if errors.Is(err, errNotFound) && strings.HasPrefix(name, "re_") {
		if e, err = rl.entranceByID(ctx, name); err == nil && e.TeamID != tc.Team.ID {
			err = errNotFound
		}
	}
	if err == nil && e.Kind != model.EntranceConnect {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no connect entrance "+name+" in the team")
		return
	}
	switch {
	case !e.Running:
		writeError(w, http.StatusConflict, model.ErrConflict, "the entrance "+e.Name+" is stopped")
		return
	case e.Access.ExpiresAt != nil && !rl.cfg.Now().Before(*e.Access.ExpiresAt):
		writeError(w, http.StatusConflict, model.ErrConflict, "the entrance "+e.Name+" expired")
		return
	case !rl.modeAllowed(e.Kind, e.Access.Who):
		entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailModeOff, "", modeOffMessage(e.Kind, e.Access.Who))
		return
	}
	ok, err := rl.mayVisit(ctx, tc.user.ID, e, tc.Team)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "the entrance "+e.Name+" is shared with other people of the team only")
		return
	}
	t, ok := rl.targetFor(w, ctx, tc, e.NodeID, e.DenID)
	if !ok {
		return
	}
	if !t.acc.can(denResource(t.node, e.DenID, t.meta), model.ActionConnect) {
		entranceErr(w, http.StatusForbidden, model.ErrForbidden, model.DetailMissingPermission, model.ActionConnect,
			fmt.Sprintf("you may not connect to den %s (missing permission %s)", e.DenID, model.ActionConnect))
		return
	}
	run := rl.runOf(e.ID)
	if !rl.noOwnerCheck {
		msg, err := rl.ownerMay(ctx, e, tc.Team)
		if err != nil {
			rl.internal(w, err)
			return
		}
		run.setError(msg)
		if msg != "" {
			writeError(w, http.StatusForbidden, model.ErrForbidden, msg)
			return
		}
	}
	if !entrance.IPAllowed(e.Access.AllowIPs, clientIP(r)) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "the entrance "+e.Name+" does not accept connections from your address")
		return
	}
	hc, u, h, err := rl.nodeDialArgs(e, "connect")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, err.Error())
		return
	}
	node, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: hc, HTTPHeader: h})
	if err != nil {
		var eb model.ErrorBody
		if resp != nil && resp.StatusCode >= 300 && resp.Body != nil && json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb) == nil && eb.Error.Message != "" {
			writeJSON(w, resp.StatusCode, eb)
			return
		}
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the node did not open the port: "+err.Error())
		return
	}
	defer node.CloseNow()
	client, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer client.CloseNow()
	counter := &run.inflight
	if e.Protocol == model.PortProtocolUDP {
		counter = &run.flows
	}
	counter.Add(1)
	defer counter.Add(-1)
	bridge(rl.ctx, client, node, &run.bytesIn, &run.bytesOut)
}

// bridge copies the messages of two WebSockets both ways, with their type,
// until one side ends. The close code and reason of one side go to the other.
func bridge(ctx context.Context, a, b *websocket.Conn, aToB, bToA *atomic.Int64) {
	a.SetReadLimit(-1)
	b.SetReadLimit(-1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{}, 2)
	half := func(src, dst *websocket.Conn, n *atomic.Int64) {
		defer func() { done <- struct{}{} }()
		defer cancel()
		for {
			typ, r, err := src.Reader(ctx)
			if err != nil {
				var ce websocket.CloseError
				if errors.As(err, &ce) {
					_ = dst.Close(ce.Code, ce.Reason)
				} else {
					_ = dst.Close(websocket.StatusGoingAway, "the other side ended")
				}
				return
			}
			wr, err := dst.Writer(ctx, typ)
			if err != nil {
				return
			}
			k, err := io.Copy(wr, r)
			n.Add(k)
			if err != nil || wr.Close() != nil {
				return
			}
		}
	}
	go half(a, b, aToB)
	go half(b, a, bToA)
	<-done
	cancel()
	<-done
}
