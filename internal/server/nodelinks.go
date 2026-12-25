package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/runner"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// linkCaller is who calls the Node API links endpoints. Through a link, the
// identity comes from the X-Knoll-* headers that the relay sets (the relay
// drops any client copy); the link id comes from the tunnel, never a header.
type linkCaller struct {
	local bool
	link  string      // the link the request came through
	cur   *StoredLink // nil for the host link
	user  string
	owner bool
	// noOwner: the link has no owner (a pairing code before 0.2.25), and
	// nobody can become it through the relay.
	noOwner bool
	team    bool // owner or manager of the link's team
}

func (s *Server) linkCaller(r *http.Request) linkCaller {
	id, viaLink := runner.LinkFromContext(r.Context())
	if !viaLink {
		return linkCaller{local: true}
	}
	c := linkCaller{link: id, user: r.Header.Get("X-Knoll-User")}
	role := model.Role(r.Header.Get("X-Knoll-Role"))
	c.team = c.user != "" && (role == model.RoleOwner || role == model.RoleManager)
	s.mu.Lock()
	for _, l := range s.links {
		if l.ID == id {
			cp := l
			c.cur = &cp
		}
	}
	s.mu.Unlock()
	if c.user == "" {
		return c
	}
	if o := r.Header.Get("X-Knoll-Link-Owner"); o != "" && o == c.user {
		c.owner = true
	} else if c.cur != nil {
		own := linkOwner(s.home, *c.cur)
		c.owner, c.noOwner = own == c.user, o == "" && own == ""
	}
	return c
}

// notOwner is the 403 for a caller who is not the owner of the link. A link
// without an owner gets one when the node links again with a new code.
func (c linkCaller) notOwner(msg string) *nodeErr {
	if c.noOwner {
		msg += ". This link has no owner: make a pairing code in this team, then run `knoll link add --relay " +
			c.cur.RelayURL + " --code <code>` on the node. The creator of the code then owns the link"
	}
	return &nodeErr{http.StatusForbidden, model.ErrForbidden, msg}
}

// linkOwner is the relay user who owns l: from the registration, else (a
// link made before owners were recorded) the user of the profile that made it.
func linkOwner(home string, l StoredLink) string {
	if l.OwnerID != "" || l.Profile == "" {
		return l.OwnerID
	}
	ps, err := profiles.Open(home)
	if err != nil {
		return ""
	}
	e, err := ps.Get(l.Profile)
	if err != nil || !tunnel.SameRelay(e.RelayURL, l.RelayURL) {
		return ""
	}
	return e.User.ID
}

// canRemove reports whether c may remove link l: on the local machine any
// link; through a relay the link it came through and the owner's other
// links on the same relay (user ids are per relay).
func (s *Server) canRemove(c linkCaller, l StoredLink) bool {
	switch {
	case c.local:
		return true
	case !c.owner:
		return false
	case l.ID == c.link:
		return true
	case c.cur == nil:
		return false
	}
	return tunnel.SameRelay(l.RelayURL, c.cur.RelayURL) && linkOwner(s.home, l) == c.user
}

// serveLinks is GET/POST/DELETE /api/v1/links of the Node API
// (docs/ARCHITECTURE.md, "Who sees where a node is shared").
func (s *Server) serveLinks(w http.ResponseWriter, r *http.Request) {
	c := s.linkCaller(r)
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/links"), "/")
	switch {
	case r.Method == http.MethodGet && id == "":
		writeNodeJSON(w, http.StatusOK, s.nodeLinks(c))
	case r.Method == http.MethodPost && id == "":
		var req model.LinkRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeNodeErr(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
			return
		}
		l, err := s.shareFrom(r.Context(), c, req)
		if err != nil {
			writeNodeError(w, err)
			return
		}
		writeNodeJSON(w, http.StatusOK, l)
	case r.Method == http.MethodDelete && id != "" && !strings.Contains(id, "/"):
		s.unshareFrom(w, c, id)
	default:
		writeNodeErr(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
	}
}

func (s *Server) nodeLinks(c linkCaller) model.NodeLinks {
	all := s.Links()
	switch {
	case c.local || c.owner:
		s.mu.Lock()
		stored := map[string]StoredLink{}
		for _, l := range s.links {
			stored[l.ID] = l
		}
		s.mu.Unlock()
		out := model.NodeLinks{Scope: model.LinksFull, Current: c.link, Links: make([]model.NodeLink, 0, len(all))}
		for _, l := range all {
			if !c.local {
				l.Profile = "" // a name on this machine
			}
			l.CanRemove = s.canRemove(c, stored[l.ID])
			out.Links = append(out.Links, l)
		}
		return out
	case c.team:
		other := 0
		for _, l := range all {
			if l.ID != c.link {
				other++
			}
		}
		return model.NodeLinks{Scope: model.LinksTeam, Current: c.link, OtherTeams: other}
	}
	return model.NodeLinks{Scope: model.LinksNone}
}

const notLinkOwnerMsg = "only the user who shared this node with the team may change where it is shared"

// lockLinksFor takes linkMu for a call of the Node API. A caller of a relay does not wait for it: the queue is
// for the user of this machine.
func (s *Server) lockLinksFor(c linkCaller) error {
	if c.local {
		s.linkMu.Lock()
	} else if !s.linkMu.TryLock() {
		return hub.Conflict("another change of the links runs. Try again")
	}
	return nil
}

// shareFrom adds a link. Locally with a profile or a pairing code. Through
// a relay only the owner, only with a pairing code (never with a profile of
// this machine), and the code's creator owns the new registration.
func (s *Server) shareFrom(ctx context.Context, c linkCaller, req model.LinkRequest) (model.NodeLink, error) {
	if c.local {
		return s.CreateLink(ctx, req)
	}
	if !c.owner {
		return model.NodeLink{}, c.notOwner(notLinkOwnerMsg)
	}
	if req.Profile != "" || req.Team != "" || strings.TrimSpace(req.Code) == "" {
		return model.NodeLink{}, &nodeErr{http.StatusBadRequest, model.ErrBadRequest, "through a relay, share with a pairing code of the other team"}
	}
	if strings.TrimSpace(req.RelayURL) == "" {
		if c.cur == nil {
			return model.NodeLink{}, &nodeErr{http.StatusBadRequest, model.ErrBadRequest, "relay_url is required"}
		}
		req.RelayURL = c.cur.RelayURL
	}
	if err := s.lockLinksFor(c); err != nil {
		return model.NodeLink{}, err
	}
	defer s.linkMu.Unlock()
	l, err := s.createLink(ctx, req)
	if err != nil {
		return model.NodeLink{}, err
	}
	l.Profile = ""
	return l, nil
}

// answerTimeout is how long the removal of the link of a request waits until its answer went out. Tests shorten it.
var answerTimeout = 5 * time.Second

// unshareFrom removes a link. It never reads or writes the stream of the caller while it holds linkMu. Flush also
// reads: net/http takes the rest of the request body before it sends the headers.
func (s *Server) unshareFrom(w http.ResponseWriter, c linkCaller, id string) {
	if !c.local && !c.owner {
		writeNodeError(w, c.notOwner(notLinkOwnerMsg))
		return
	}
	s.mu.Lock()
	var target *StoredLink
	for _, l := range s.links {
		if l.ID == id {
			cp := l
			target = &cp
		}
	}
	s.mu.Unlock()
	if target == nil {
		writeNodeErr(w, http.StatusNotFound, model.ErrNotFound, "no such link")
		return
	}
	if !s.canRemove(c, *target) {
		writeNodeError(w, c.notOwner(notLinkOwnerMsg))
		return
	}
	if err := s.lockLinksFor(c); err != nil {
		writeNodeError(w, err)
		return
	}
	rm, err := s.beginKnownRemoval(id) // before the answer: no den can come while it goes out
	if err != nil {
		s.linkMu.Unlock()
		writeNodeError(w, err)
		return
	}
	finish := func() error {
		gone, err := s.finishRemoval(rm)
		s.linkMu.Unlock()
		return errors.Join(err, s.deleteDens(gone))
	}
	if id != c.link {
		if err := finish(); err != nil {
			writeNodeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Removing the link the request came through closes this tunnel: answer first, but do not wait long for it.
	answered := make(chan struct{})
	go func() {
		select {
		case <-answered:
		case <-time.After(answerTimeout):
		case <-s.removeCtx.Done():
		}
		if err := finish(); err != nil {
			s.log.Warn("remove the link a relay user asked to remove", "link", id, "err", err)
		}
	}()
	defer close(answered)
	w.WriteHeader(http.StatusNoContent)
	_ = http.NewResponseController(w).Flush()
}

type nodeErr struct {
	status  int
	code    string
	message string
}

func (e *nodeErr) Error() string     { return e.message }
func (e *nodeErr) HTTPStatus() int   { return e.status }
func (e *nodeErr) ErrorCode() string { return e.code }

func writeNodeError(w http.ResponseWriter, err error) {
	var se interface {
		HTTPStatus() int
		ErrorCode() string
	}
	if errors.As(err, &se) && se.HTTPStatus() >= 400 {
		code := se.ErrorCode()
		if code == "" {
			code = model.ErrInternal
		}
		writeNodeErr(w, se.HTTPStatus(), code, err.Error())
		return
	}
	writeNodeErr(w, http.StatusInternalServerError, model.ErrInternal, err.Error())
}

func writeNodeErr(w http.ResponseWriter, status int, code, msg string) {
	writeNodeJSON(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
}

func writeNodeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
