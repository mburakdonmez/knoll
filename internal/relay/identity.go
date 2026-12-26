package relay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

const maxIdentityBody = 8 << 10

// handleIdentity is POST /api/v1/relay/identity: it proves to a node that this
// is the relay of its registration, before the node sends its token to a new
// URL (docs/ARCHITECTURE.md, "Relay identity check").
func (rl *Relay) handleIdentity(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxIdentityBody)
	var rq model.RelayIdentityRequest
	if !decodeJSON(w, r, &rq) {
		return
	}
	if rq.TeamID == "" || len(rq.TeamID) > 64 || !model.ValidNodeID(rq.NodeID) || len(rq.Nonce) < 16 || len(rq.Nonce) > 64 ||
		len(rq.MAC) != sha256.Size || rq.URL == "" || len(rq.URL) > 2048 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "team_id, node_id, nonce, url or mac is not valid")
		return
	}
	key, err := rl.store.nodeTokenHash(r.Context(), rq.TeamID, rq.NodeID)
	known := err == nil
	if errors.Is(err, errNotFound) {
		key = make([]byte, sha256.Size) // do the same work as for a known node
	} else if err != nil {
		rl.internal(w, err)
		return
	}
	// One answer for an unknown team, an unknown node and a wrong token.
	if !hmac.Equal(rq.MAC, tunnel.NodeIdentityMAC(key, rq)) || !known {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "this relay does not know this node with this token in this team")
		return
	}
	// The configured URL only, never the Host header: the request can come from a server that forwards it.
	if !tunnel.VouchesFor(rl.cfg.PublicURL, rq.URL) {
		rl.log.Warn("a node asked for a proof for a URL that is not the public URL (--public-url)", "team", rq.TeamID, "node", rq.NodeID, "url", rq.URL)
		writeJSON(w, http.StatusConflict, model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailURLNotVouched,
			Message: "this URL is not the public URL of the relay (--public-url)"}})
		return
	}
	writeJSON(w, http.StatusOK, model.RelayIdentityResponse{MAC: tunnel.RelayIdentityMAC(key, rq)})
}

// nodeTokenHash is the SHA-256 of the current node token of a registration.
func (s *store) nodeTokenHash(ctx context.Context, teamID, nodeID string) ([]byte, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT token_hash FROM nodes WHERE team_id = ? AND node_id = ?`, teamID, nodeID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(h)
}
