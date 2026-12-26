// Package hub is the Hub API of the local listener: it lists the local node
// and the nodes of every profile's teams, routes /api/v1/nodes/{ref}/... to
// the local Node API or to the right relay, and serves settings, profiles
// and node links.
package hub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/forward"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/portlink"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/recording"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// LinkProof is what connects the URL of a profile with a link. A larger one is better.
type LinkProof int

const (
	NoProof       LinkProof = iota
	ProofPastURL            // the link had this URL before
	ProofOtherURL           // the relay of the link confirms this URL
	ProofLinkURL            // the link uses this URL
)

// Backend is the process state the hub reads and changes.
type Backend interface {
	Settings() model.Settings
	// UpdateSettings applies s; nil pointers and empty strings keep the value.
	UpdateSettings(ctx context.Context, s model.Settings) (model.Settings, error)
	// LocalNode returns the local Node API; h is nil when the runner is off.
	LocalNode() (id string, h http.Handler)
	// LinkOn returns the id of the link (label knoll.link of its dens) that proves that this node
	// is the one with its id in team on the relay of profile p, or "" and NoProof.
	LinkOn(ctx context.Context, p profiles.Entry, team string) (link string, proof LinkProof)
	// HostLink returns the id of the link of the relay in this process, also while that relay is off:
	// it is never a lost link. team is the one of its node when p is a profile of that relay, else "".
	HostLink(ctx context.Context, p profiles.Entry) (link, team string)
	Links() []model.NodeLink
	// HostTeam is the team of this node on the relay in this process, or nil, also when ctx ends first. It is no link.
	HostTeam(ctx context.Context) *model.HostTeam
	CreateLink(ctx context.Context, req model.LinkRequest) (model.NodeLink, error)
	// SetLinkURL moves a link to a new URL of its relay and keeps its dens.
	SetLinkURL(ctx context.Context, id, relayURL string) (model.NodeLink, error)
	// DeleteLink removes a link and deletes its dens. For a lost link it deletes only the dens. counted are the
	// ids of the dens that the caller counted: with another den it changes nothing. nil: the caller did not count.
	DeleteLink(ctx context.Context, id string, counted []string) error
	// LostLinks are the link ids that dens have and config.json does not have.
	LostLinks(ctx context.Context) ([]model.LostLink, error)
	// MoveLinkDens moves all dens of a lost link and returns their number.
	MoveLinkDens(ctx context.Context, id string, req model.MoveDensRequest) (int, error)
	// DeleteProfileLinks deletes the links that the profile created. counted: as for DeleteLink.
	DeleteProfileLinks(ctx context.Context, profile string, counted []string) error
	// Updater serves /api/v1/updates; nil when this process does not update.
	Updater() Updater
	// Releases reads the releases for nodes that cannot; nil when this process does not update.
	Releases() Releases
}

// Updater is the update manager of the process (internal/update).
type Updater interface {
	Status() model.UpdateStatus
	Check(ctx context.Context) (model.UpdateStatus, error)
	Apply(ctx context.Context) (model.UpdateStatus, error)
}

// Releases reads the Knoll releases with the hub's own token.
type Releases interface {
	// Latest is the newest version of each channel (cached).
	Latest(ctx context.Context) model.LatestReleases
	// Files reads the SHA256SUMS of version and checks its signature.
	Files(ctx context.Context, version string) (ReleaseFiles, error)
}

// ReleaseFiles are the files of one release whose SHA256SUMS signature verified.
type ReleaseFiles interface {
	// Open gives SHA256SUMS, SHA256SUMS.sig, or a release file that matches its checksum.
	Open(ctx context.Context, name string) (rc io.ReadCloser, size int64, err error)
}

// Config of a Hub.
type Config struct {
	Backend  Backend
	Home     string // $KNOLL_HOME with profiles.json
	Insecure bool   // allow http:// relay URLs that are not loopback
	Logger   *slog.Logger
}

// Error is an error with an HTTP status and a model error code.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// HTTPStatus is the response status.
func (e *Error) HTTPStatus() int { return e.Status }

// ErrorCode is the model.Err* code.
func (e *Error) ErrorCode() string { return e.Code }

// BadRequest returns a 400 error.
func BadRequest(format string, args ...any) error {
	return &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: fmt.Sprintf(format, args...)}
}

// Conflict returns a 409 error.
func Conflict(format string, args ...any) error {
	return &Error{Status: http.StatusConflict, Code: model.ErrConflict, Message: fmt.Sprintf(format, args...)}
}

// NotFound returns a 404 error.
func NotFound(format string, args ...any) error {
	return &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: fmt.Sprintf(format, args...)}
}

type statusError interface {
	error
	HTTPStatus() int
	ErrorCode() string
}

// Hub serves the Hub API. Paths are absolute ("/api/v1/...").
type Hub struct {
	b             Backend
	instance      string // Me.Instance
	profiles      *profiles.Store
	insecure      bool
	log           *slog.Logger
	mux           *http.ServeMux
	ports         portlink.Tokens[portGrant]
	denTimeout    time.Duration // per node in GET /api/v1/dens
	local         *recording.Local
	forwards      *forward.Manager
	reports       sync.WaitGroup // activity reports in flight
	activityMu    sync.Mutex
	activityNodes map[string]activityNode // node ref → version and features
	all           *allRunner              // the upgrade of all
	waitsMu       sync.Mutex
	waits         map[string]jobs.UpdateWait // node ref → the wait of an upgrade that the hub refuses for an old node
}

// hostTeamTimeout bounds the wait for the team of the relay in this process: its database can be slow, and the links
// must not wait for it.
const hostTeamTimeout = 2 * time.Second

// New returns the Hub API handler.
func New(cfg Config) (*Hub, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	ps, err := profiles.Open(cfg.Home)
	if err != nil {
		return nil, err
	}
	h := &Hub{b: cfg.Backend, instance: rand.Text(), profiles: ps, insecure: cfg.Insecure, log: cfg.Logger.With("component", "hub"), mux: http.NewServeMux(),
		denTimeout: defaultDenTimeout, activityNodes: map[string]activityNode{}, waits: map[string]jobs.UpdateWait{}}
	h.mux.HandleFunc("GET /api/v1/nodes", h.handleNodes)
	h.mux.HandleFunc("GET /api/v1/dens", h.handleDens)
	h.mux.HandleFunc("GET /api/v1/metrics/current", h.handleMetrics)
	h.mux.HandleFunc("/api/v1/nodes/{ref}/{rest...}", h.handleNode)
	h.mux.HandleFunc("GET /api/v1/me", h.handleMe)
	h.mux.HandleFunc("POST /api/v1/port-urls", h.handlePortURL)
	h.mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, h.b.Settings())
	})
	h.mux.HandleFunc("PUT /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		var s model.Settings
		if !decodeJSON(w, r, &s) {
			return
		}
		h.respond(w, func() (any, error) { return h.b.UpdateSettings(r.Context(), s) })
	})
	h.mux.HandleFunc("GET /api/v1/links", func(w http.ResponseWriter, r *http.Request) {
		links := nonNilLinks(h.b.Links())
		if r.URL.Query().Get("host") == "true" {
			ctx, cancel := context.WithTimeout(r.Context(), hostTeamTimeout)
			defer cancel()
			writeJSON(w, http.StatusOK, model.LinkList{Links: links, Host: h.b.HostTeam(ctx)})
			return
		}
		writeJSON(w, http.StatusOK, links)
	})
	h.mux.HandleFunc("POST /api/v1/links", func(w http.ResponseWriter, r *http.Request) {
		var req model.LinkRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) { return h.b.CreateLink(r.Context(), req) })
	})
	h.mux.HandleFunc("PATCH /api/v1/links/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p model.LinkPatch
		if !decodeJSON(w, r, &p) {
			return
		}
		h.respond(w, func() (any, error) { return h.b.SetLinkURL(r.Context(), r.PathValue("id"), p.RelayURL) })
	})
	h.mux.HandleFunc("DELETE /api/v1/links/{id}", func(w http.ResponseWriter, r *http.Request) {
		counted, err := countedDens(r)
		if err == nil {
			err = h.b.DeleteLink(r.Context(), r.PathValue("id"), counted)
		}
		if err != nil {
			h.writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h.mux.HandleFunc("GET /api/v1/lost-links", func(w http.ResponseWriter, r *http.Request) {
		h.respond(w, func() (any, error) {
			lost, err := h.b.LostLinks(r.Context())
			if lost == nil {
				lost = []model.LostLink{}
			}
			return lost, err
		})
	})
	h.mux.HandleFunc("POST /api/v1/lost-links/{id}/move", func(w http.ResponseWriter, r *http.Request) {
		var req model.MoveDensRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		h.respond(w, func() (any, error) {
			n, err := h.b.MoveLinkDens(r.Context(), r.PathValue("id"), req)
			return model.MoveDensResult{Dens: n}, err
		})
	})
	h.mux.HandleFunc("GET /api/v1/updates", h.handleUpdates(func(u Updater, _ *http.Request) (any, error) { return u.Status(), nil }))
	h.mux.HandleFunc("POST /api/v1/updates/check", h.handleUpdates(func(u Updater, r *http.Request) (any, error) { return u.Check(r.Context()) }))
	h.mux.HandleFunc("POST /api/v1/updates/apply", h.handleUpdates(func(u Updater, r *http.Request) (any, error) { return u.Apply(r.Context()) }))
	h.mux.HandleFunc("GET /api/v1/updates/releases", h.handleReleases)
	h.mux.HandleFunc("GET /api/v1/profiles", h.handleProfiles)
	h.mux.HandleFunc("POST /api/v1/profiles/login", h.handleLogin)
	h.mux.HandleFunc("POST /api/v1/profiles/login/poll", h.handlePoll)
	h.mux.HandleFunc("POST /api/v1/profiles/{name}/use", h.handleUse)
	h.mux.HandleFunc("DELETE /api/v1/profiles/{name}", h.handleDeleteProfile)
	h.mux.HandleFunc("/api/v1/profiles/{name}/relay/{rest...}", h.handleProfileRelay)
	h.local = recording.NewLocal(cfg.Home, h.nodeDo, cfg.Logger)
	h.recordingRoutes()
	h.forwards = forward.New(forward.Config{Home: cfg.Home, Node: hubNode{h}, Logger: cfg.Logger, Events: h.forwardEvent,
		Poll: forwardPoll, PortRetry: forwardPortRetry})
	h.forwardRoutes()
	h.entranceRoutes()
	h.agentRoutes()
	h.upgradeAllRoutes(cfg.Home)
	h.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
	})
	return h, nil
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

func (h *Hub) respond(w http.ResponseWriter, fn func() (any, error)) {
	v, err := fn()
	if err != nil {
		h.writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleUpdates serves an /api/v1/updates endpoint; 404 when the process has no updater.
func (h *Hub) handleUpdates(fn func(Updater, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := h.b.Updater()
		if u == nil {
			writeError(w, http.StatusNotFound, model.ErrNotFound, "this process does not update itself")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		h.respond(w, func() (any, error) { return fn(u, r) })
	}
}

func (h *Hub) writeErr(w http.ResponseWriter, err error) {
	var se statusError
	var full interface{ APIError() model.ErrorDetail }
	switch {
	case errors.As(err, &full) && errors.As(err, &se) && se.HTTPStatus() >= 400:
		writeJSON(w, se.HTTPStatus(), model.ErrorBody{Error: full.APIError()})
	case errors.As(err, &se) && se.HTTPStatus() >= 400:
		code := se.ErrorCode()
		if code == "" {
			code = model.ErrInternal
		}
		writeError(w, se.HTTPStatus(), code, err.Error())
	case errors.Is(err, profiles.ErrNotFound):
		writeError(w, http.StatusNotFound, model.ErrNotFound, err.Error())
	case errors.Is(err, profiles.ErrNoProfile):
		writeError(w, http.StatusConflict, model.ErrConflict, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, model.ErrUnavailable, err.Error())
	default:
		h.log.Error("request failed", "err", err)
		writeError(w, http.StatusInternalServerError, model.ErrInternal, err.Error())
	}
}

// localSummary asks the local Node API for GET /api/v1/node.
func localSummary(ctx context.Context, h http.Handler) (model.NodeSummary, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/node", nil)
	if err != nil {
		return model.NodeSummary{}, err
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	h.ServeHTTP(rec, req)
	if rec.status != http.StatusOK {
		return model.NodeSummary{}, fmt.Errorf("local node: status %d: %s", rec.status, strings.TrimSpace(rec.body.String()))
	}
	var info model.NodeInfo
	if err := json.Unmarshal(rec.body.Bytes(), &info); err != nil {
		return model.NodeSummary{}, fmt.Errorf("local node: %w", err)
	}
	s := model.NodeSummary{
		ID: info.ID, Ref: info.ID, Name: info.Name, OS: info.OS, Arch: info.Arch,
		Online: true, Local: true, Via: "local", LastSeen: time.Now().UTC(),
	}
	s.CopyInfo(info)
	return s, nil
}

// handleNodes serves GET /api/v1/nodes: the nodes, or a model.NodeList with ?missing=true.
func (h *Hub) handleNodes(w http.ResponseWriter, r *http.Request) {
	nodes, missing := h.nodeList(r.Context())
	if r.URL.Query().Get("missing") == "true" {
		writeJSON(w, http.StatusOK, model.NodeList{Nodes: nodes, Missing: missing})
		return
	}
	writeJSON(w, http.StatusOK, nodes)
}

// nodeList is the answer of GET /api/v1/nodes: the local node first, then
// the nodes of every valid profile and team. missing are the profiles and
// teams whose nodes are not in it.
func (h *Hub) nodeList(ctx context.Context) (out []model.NodeSummary, missing []model.MissingNodes) {
	out = []model.NodeSummary{}
	localID, local := h.b.LocalNode()
	if local != nil {
		s, err := localSummary(ctx, local)
		if err != nil {
			h.log.Warn("local node summary", "err", err)
			s = model.NodeSummary{ID: localID, Name: localID, Local: true, Via: "local"}
		}
		if s.ID == "" {
			s.ID = localID
		}
		s.Ref = s.ID
		out = append(out, s)
	}
	remote, missing := h.relayNodes(ctx)
	for _, n := range remote {
		h.showWait(&n)
		if local != nil && n.ID == localID {
			if link, _ := h.linkOf(ctx, n); link != "" {
				n.Via, n.Link = "self", link
			}
		}
		out = append(out, n)
	}
	for i := range out {
		out[i].Normalize()
	}
	return out, missing
}

// linkOf is the id of the link that makes the relay node n this machine, or "". An equal
// node id proves nothing: the owner of a node chooses its id.
func (h *Hub) linkOf(ctx context.Context, n model.NodeSummary) (link string, proof LinkProof) {
	e, err := h.profiles.Get(n.Profile)
	if err != nil {
		return "", NoProof
	}
	return h.b.LinkOn(ctx, e, n.TeamID)
}

// ownDens are the dens of this machine for listCopies, when nodes has this machine
// through a relay too.
func (h *Hub) ownDens(ctx context.Context, nodes []model.NodeSummary) []model.Den {
	_, local := h.b.LocalNode()
	if local == nil || !slices.ContainsFunc(nodes, func(n model.NodeSummary) bool { return n.Via == "self" }) {
		return nil
	}
	list, err := h.localDens(ctx, local)
	if err != nil {
		h.log.Warn("list the local dens", "err", err)
	}
	return list
}

// copies tells which copy of an item shows, when more than one node of a list has the item:
// a den, or something of a den.
type copies struct {
	nodes   []model.NodeSummary
	localID string
	place   []string          // of nodes[i]: equal for two profiles that see the same node
	own     map[string]string // items of this machine, with the place whose copy shows
	order   []int             // indexes of nodes: of one place, the node with the best proof is first
}

// listCopies compares the items of nodes. own are the dens of this machine; each yields the id and the
// den id of every item of nodes[i]. A relay copy of a local den shows only with the proof of its link.
func (h *Hub) listCopies(ctx context.Context, nodes []model.NodeSummary, own []model.Den, each func(i int, yield func(id, den string))) copies {
	c := copies{nodes: nodes, place: make([]string, len(nodes)), own: map[string]string{}}
	c.localID, _ = h.b.LocalNode()
	entries, err := h.profiles.List()
	if err != nil {
		h.log.Warn("read profiles", "err", err)
	}
	relays := make(map[string]string, len(entries))
	for _, e := range entries {
		relays[e.Name] = tunnel.RelayKey(e.RelayURL)
	}
	links, proofs, ofLink := make([]string, len(nodes)), make([]LinkProof, len(nodes)), map[string][]int{}
	for i, n := range nodes {
		c.order = append(c.order, i)
		c.place[i] = relays[n.Profile] + "\x00" + n.TeamID + "\x00" + n.ID
		switch n.Via {
		case "local":
			each(i, func(id, _ string) { c.own[id] = c.place[i] })
		case "self":
			if links[i], proofs[i] = h.linkOf(ctx, n); links[i] != "" {
				c.place[i] = "link\x00" + links[i]
				ofLink[links[i]] = append(ofLink[links[i]], i)
			}
		}
	}
	for _, at := range ofLink {
		best := slices.Clone(at)
		slices.SortStableFunc(best, func(a, b int) int { return cmp.Compare(proofs[b], proofs[a]) })
		for j, i := range at {
			c.order[i] = best[j]
		}
	}
	linkOfDen := make(map[string]string, len(own))
	for _, b := range own {
		linkOfDen[b.ID] = b.Labels[backend.LabelLink]
	}
	for i, link := range links {
		if link == "" {
			continue
		}
		each(i, func(id, den string) {
			if _, mine := c.own[id]; mine && linkOfDen[den] == link {
				c.own[id] = c.place[i]
			}
		})
	}
	return c
}

// key is the key of the item id of nodes[i] in its list: equal for equal copies. ok is false
// when another copy of it shows.
func (c copies) key(i int, id string) (key string, ok bool) {
	if at, mine := c.own[id]; mine && c.nodes[i].ID == c.localID && at != c.place[i] {
		return "", false
	}
	return c.place[i] + "\x00" + id, true
}

// handleNode routes /api/v1/nodes/{ref}/api/v1/... by ref.
func (h *Hub) handleNode(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	rest := nodeRest(r.URL.EscapedPath())
	if !strings.HasPrefix(rest, "/api/v1/") {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
		return
	}
	done, err := h.takePort(r, rest)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	defer done()
	defer h.holdEnded(r, rest)
	if localID, local := h.b.LocalNode(); local != nil && ref == localID {
		serveLocal(w, r, local, rest)
		return
	}
	profile, team, node, ok := ParseRef(ref)
	if !ok {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such node")
		return
	}
	e, err := h.profiles.Get(profile)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	if rel := h.b.Releases(); rel != nil && r.Method == http.MethodPost && strings.TrimSuffix(rest, "/") == "/api/v1/upgrade" {
		h.upgradeRemote(w, r, rel, h.nodeRemote(e, team, node, ref))
		return
	}
	h.proxyRelay(w, r, e, team, "/api/v1/nodes/"+url.PathEscape(node)+rest)
}

// nodeRest is the escaped path after /api/v1/nodes/{ref}.
func nodeRest(escaped string) string {
	after := strings.TrimPrefix(escaped, "/api/v1/nodes/")
	if i := strings.IndexByte(after, '/'); i >= 0 {
		return after[i:]
	}
	return ""
}

// NodeRef is the path segment of a relay node seen through a profile.
func NodeRef(profile, teamID, nodeID string) string {
	return url.PathEscape(profile + ":" + teamID + ":" + nodeID)
}

// ParseRef splits an unescaped node ref <profile>:<team id>:<node id>. The
// profile may contain ':' (a relay port), so it splits from the right.
func ParseRef(ref string) (profile, teamID, nodeID string, ok bool) {
	i := strings.LastIndexByte(ref, ':')
	if i <= 0 {
		return "", "", "", false
	}
	j := strings.LastIndexByte(ref[:i], ':')
	if j <= 0 {
		return "", "", "", false
	}
	profile, teamID, nodeID = ref[:j], ref[j+1:i], ref[i+1:]
	return profile, teamID, nodeID, teamID != "" && nodeID != ""
}

// serveLocal calls the local Node API with the hub prefix stripped.
func serveLocal(w http.ResponseWriter, r *http.Request, h http.Handler, rest string) {
	path, err := url.PathUnescape(rest)
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = path
	r2.URL.RawPath = rest
	r2.RequestURI = r2.URL.RequestURI()
	r2.Header.Del("Authorization")
	q := r2.URL.Query()
	if q.Has("token") {
		q.Del("token")
		r2.URL.RawQuery = q.Encode()
	}
	h.ServeHTTP(w, r2)
}

func (h *Hub) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, model.Me{Context: "local", Version: buildinfo.Version, APIFeatures: model.HubFeatures(), Instance: h.instance, PID: os.Getpid()})
}

func nonNilLinks(l []model.NodeLink) []model.NodeLink {
	if l == nil {
		return []model.NodeLink{}
	}
	return l
}

// recorder is a minimal in-memory ResponseWriter.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	if r.body.Len() > 1<<20 {
		return 0, errors.New("response too large")
	}
	return r.body.Write(b)
}

// copyTo writes the recorded answer to w.
func (r *recorder) copyTo(w http.ResponseWriter) {
	for k, v := range r.header {
		w.Header()[k] = v
	}
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body.Bytes())
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
