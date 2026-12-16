package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// entranceRelay is the runner.EntranceRelay of this process: it reaches the
// targets of den entrances on other nodes, and asks for their permission
// checks, at the relay of a link.
type entranceRelay struct{ s *Server }

func (r entranceRelay) Dial(ctx context.Context, linkID, eid string, idleSec int) (backend.Conn, error) {
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return nil, err
		}
		c, err := h.relay.DialEntranceLocal(ctx, r.s.nodeID, eid, idleSec)
		if err != nil {
			return nil, relayRefusal(err)
		}
		return c, nil
	}
	u, h, err := r.dialURL(linkID, eid, model.PortProtocolTCP, idleSec)
	if err != nil {
		return nil, err
	}
	c, err := apiclient.DialPortURL(ctx, http.DefaultClient, u, h)
	if err != nil {
		return nil, relayRefusal(err)
	}
	return c, nil
}

func (r entranceRelay) DialUDP(ctx context.Context, linkID, eid string, idleSec int) (backend.DatagramConn, error) {
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return nil, err
		}
		c, err := h.relay.DialEntranceUDPLocal(ctx, r.s.nodeID, eid, idleSec)
		if err != nil {
			return nil, relayRefusal(err)
		}
		return c, nil
	}
	u, h, err := r.dialURL(linkID, eid, model.PortProtocolUDP, idleSec)
	if err != nil {
		return nil, err
	}
	c, err := apiclient.DialUDPURL(ctx, http.DefaultClient, u, h)
	if err != nil {
		return nil, relayRefusal(err)
	}
	return c, nil
}

func (r entranceRelay) Check(ctx context.Context, linkID string, ids []string) (model.EntranceCheckResponse, error) {
	if linkID == HostLinkID {
		h, err := secretResolver(r).host()
		if err != nil {
			return model.EntranceCheckResponse{}, err
		}
		return h.relay.CheckEntrancesLocal(ctx, r.s.nodeID, ids)
	}
	api, nodeID, err := secretResolver(r).api(linkID)
	if err != nil {
		return model.EntranceCheckResponse{}, err
	}
	return api.CheckEntrances(ctx, nodeID, ids)
}

// dialURL is the WebSocket URL of the entrance dial at the relay of the
// link, with the node token of the link.
func (r entranceRelay) dialURL(linkID, eid, protocol string, idleSec int) (string, http.Header, error) {
	s := r.s
	s.mu.Lock()
	var link *StoredLink
	for _, l := range s.links {
		if l.ID == linkID {
			cp := l
			link = &cp
		}
	}
	insecure := s.cfg.InsecureRelay
	s.mu.Unlock()
	if link == nil {
		return "", nil, fmt.Errorf("no link %q on this node", linkID)
	}
	u, err := tunnel.CheckRelayURL(link.RelayURL, insecure)
	if err != nil {
		return "", nil, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u = u.JoinPath("api/v1/nodes", link.NodeID, "entrances", eid, "dial")
	q := url.Values{"protocol": {protocol}}
	if idleSec > 0 {
		q.Set("idle", strconv.Itoa(idleSec))
	}
	u.RawQuery = q.Encode()
	return u.String(), http.Header{"Authorization": {"Bearer " + link.NodeToken}}, nil
}
