package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// proxyTransport is shared by all relay calls so connections are reused.
var proxyTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 16
	t.ResponseHeaderTimeout = 0
	return t
}()

// relayTimeout bounds one relay call made to build a hub answer.
const relayTimeout = 10 * time.Second

// loginClient names this hub on relay session lists and approval pages.
const loginClient = "Knoll local hub"

func (h *Hub) api(relayURL, token string) (*tunnel.API, error) {
	api, err := tunnel.NewAPI(relayURL, token, h.insecure)
	if err != nil {
		return nil, BadRequest("%v", err)
	}
	api.HTTP = &http.Client{Transport: proxyTransport, Timeout: 30 * time.Second}
	return api, nil
}

// proxyRelay forwards r to relPath (escaped, "/api/v1/...") on the relay of
// e with its session in place of the local token. team, when set, becomes
// X-Knoll-Team. WebSocket upgrades pass through.
func (h *Hub) proxyRelay(w http.ResponseWriter, r *http.Request, e profiles.Entry, team, relPath string) {
	base, err := tunnel.CheckRelayURL(e.RelayURL, h.insecure)
	if err != nil {
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, err.Error())
		return
	}
	rawPath := base.Path + relPath
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "bad path")
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = base.Scheme
			pr.Out.URL.Host = base.Host
			pr.Out.Host = base.Host
			pr.Out.URL.Path = path
			pr.Out.URL.RawPath = rawPath
			q := pr.Out.URL.Query()
			if q.Has("token") {
				q.Del("token")
				pr.Out.URL.RawQuery = q.Encode()
			}
			pr.Out.Header.Set("Authorization", "Bearer "+e.Session)
			if team != "" {
				pr.Out.Header.Set("X-Knoll-Team", team)
			}
			if !isPortHTTP(r.Method, relPath) {
				pr.Out.Header.Del("Cookie")
			}
			// The local token already authenticated the caller.
			pr.Out.Header.Del("Origin")
		},
		Transport:     proxyTransport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			writeError(w, http.StatusBadGateway, model.ErrUnavailable, "relay did not answer: "+err.Error())
		},
	}
	rp.ServeHTTP(w, r)
}

// handleProfileRelay passes /api/v1/profiles/{name}/relay/api/v1/... to the
// profile's relay.
func (h *Hub) handleProfileRelay(w http.ResponseWriter, r *http.Request) {
	e, err := h.profiles.Get(r.PathValue("name"))
	if err != nil {
		h.writeErr(w, err)
		return
	}
	// The name is one segment: a profile can have the name "relay".
	_, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/profiles/"), "/")
	rest = strings.TrimPrefix(rest, "relay")
	if !strings.HasPrefix(rest, "/api/v1/") {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
		return
	}
	if rel := h.b.Releases(); rel != nil && r.Method == http.MethodPost && strings.TrimSuffix(rest, "/") == "/api/v1/admin/upgrade" {
		h.upgradeRemote(w, r, rel, h.relayRemote(e))
		return
	}
	if strings.HasPrefix(rest, "/api/v1/nodes/") {
		done, err := h.takePort(r, nodeRest(rest))
		if err != nil {
			h.writeErr(w, err)
			return
		}
		defer done()
	}
	defer h.holdEnded(r, rest)
	h.proxyRelay(w, r, e, r.Header.Get("X-Knoll-Team"), rest)
}

// profileMe asks the relay of e who the session belongs to.
func (h *Hub) profileMe(ctx context.Context, e profiles.Entry) (model.Me, error) {
	api, err := h.api(e.RelayURL, e.Session)
	if err != nil {
		return model.Me{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, relayTimeout)
	defer cancel()
	return api.Me(ctx)
}

type profileState struct {
	entry profiles.Entry
	me    model.Me
	err   error
}

// profileStates asks every profile's relay for its session state, in parallel.
func (h *Hub) profileStates(ctx context.Context) ([]profileState, error) {
	entries, err := h.profiles.List()
	if err != nil {
		return nil, err
	}
	out := make([]profileState, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		out[i].entry = e
		wg.Go(func() { out[i].me, out[i].err = h.profileMe(ctx, e) })
	}
	wg.Wait()
	return out, nil
}

// relayNodes lists the nodes of every valid profile and team. A profile or
// a team whose list fails is in missing, which is never nil.
func (h *Hub) relayNodes(ctx context.Context) (out []model.NodeSummary, missing []model.MissingNodes) {
	missing = []model.MissingNodes{}
	states, err := h.profileStates(ctx)
	if err != nil {
		h.log.Warn("read profiles", "err", err)
		return nil, append(missing, model.MissingNodes{Ref: model.AllProfiles, Profile: model.AllProfiles, Error: err.Error()})
	}
	type job struct {
		entry profiles.Entry
		team  model.Team
		nodes []model.NodeSummary
		err   error
	}
	var jobs []*job
	for _, st := range states {
		if st.err != nil {
			h.log.Warn("profile is not usable", "profile", st.entry.Name, "err", st.err)
			missing = append(missing, model.MissingNodes{Ref: st.entry.Name, Profile: st.entry.Name, Error: missingError(st.err)})
			continue
		}
		for _, t := range st.me.Teams {
			jobs = append(jobs, &job{entry: st.entry, team: t})
		}
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Go(func() {
			api, err := h.api(j.entry.RelayURL, j.entry.Session)
			if err != nil {
				j.err = err
				return
			}
			cctx, cancel := context.WithTimeout(ctx, relayTimeout)
			defer cancel()
			if j.nodes, j.err = api.WithTeam(j.team.ID).Nodes(cctx); j.err != nil {
				h.log.Warn("list team nodes", "profile", j.entry.Name, "team", j.team.ID, "err", j.err)
			}
		})
	}
	wg.Wait()
	for _, j := range jobs {
		if j.err != nil {
			missing = append(missing, model.MissingNodes{Ref: j.entry.Name + ":" + j.team.ID, Profile: j.entry.Name,
				TeamID: j.team.ID, TeamName: j.team.Name, Error: missingError(j.err)})
			continue
		}
		for _, n := range j.nodes {
			n.Ref = NodeRef(j.entry.Name, j.team.ID, n.ID)
			n.Profile, n.TeamID, n.TeamName = j.entry.Name, j.team.ID, j.team.Name
			n.Local = false
			n.Via, n.Link = "relay", ""
			out = append(out, n)
		}
	}
	return out, missing
}

// missingError is the short text of a relay error in model.MissingNodes.
func missingError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("the relay did not answer in %s", relayTimeout)
	}
	return listError(err, 0)
}

func (h *Hub) handleProfiles(w http.ResponseWriter, r *http.Request) {
	states, err := h.profileStates(r.Context())
	if err != nil {
		h.writeErr(w, err)
		return
	}
	out := make([]model.Profile, 0, len(states))
	for _, st := range states {
		p := st.entry.Profile
		p.Valid = st.err == nil
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req model.ProfileLoginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	h.respond(w, func() (any, error) { return h.login(r.Context(), req) })
}

func (h *Hub) login(ctx context.Context, req model.ProfileLoginRequest) (model.ProfileLoginResponse, error) {
	api, err := h.api(req.RelayURL, "")
	if err != nil {
		return model.ProfileLoginResponse{}, err
	}
	var sess model.Session
	switch req.Method {
	case "password":
		if strings.TrimSpace(req.Email) == "" || req.Password == "" {
			return model.ProfileLoginResponse{}, BadRequest("email and password are required")
		}
		creds := model.Credentials{Email: strings.TrimSpace(req.Email), Password: req.Password, Client: loginClient, SetupCode: strings.TrimSpace(req.SetupCode)}
		if req.Signup {
			sess, err = api.Signup(ctx, creds)
		} else {
			sess, err = api.Login(ctx, creds)
		}
	case "token":
		tok := strings.TrimSpace(req.Token)
		switch {
		case tok == "":
			return model.ProfileLoginResponse{}, BadRequest("token is required")
		case strings.HasPrefix(tok, "wt_"):
			// API tokens are bearers themselves.
			sess.Token = tok
		default:
			sess, err = api.TokenLogin(ctx, tok, loginClient)
		}
	case "device":
		da, err := api.DeviceStart(ctx, loginClient)
		if err != nil {
			return model.ProfileLoginResponse{}, err
		}
		return model.ProfileLoginResponse{Device: &da}, nil
	default:
		return model.ProfileLoginResponse{}, BadRequest("method must be password, device or token")
	}
	if err != nil {
		return model.ProfileLoginResponse{}, err
	}
	p, err := h.saveProfile(ctx, api.BaseURL, req.Name, sess)
	if err != nil {
		return model.ProfileLoginResponse{}, err
	}
	return model.ProfileLoginResponse{Profile: &p}, nil
}

func (h *Hub) handlePoll(w http.ResponseWriter, r *http.Request) {
	var req model.ProfileLoginPollRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	h.respond(w, func() (any, error) {
		if strings.TrimSpace(req.DeviceCode) == "" {
			return nil, BadRequest("device_code is required")
		}
		api, err := h.api(req.RelayURL, "")
		if err != nil {
			return nil, err
		}
		sess, err := api.DeviceToken(r.Context(), req.DeviceCode)
		if err != nil {
			return nil, err // 428 authorization_pending passes through
		}
		p, err := h.saveProfile(r.Context(), api.BaseURL, req.Name, sess)
		if err != nil {
			return nil, err
		}
		return model.ProfileLoginResponse{Profile: &p}, nil
	})
}

// saveProfile stores a new session as a profile: name or the default name,
// the relay's default team.
func (h *Hub) saveProfile(ctx context.Context, relayURL, name string, sess model.Session) (model.Profile, error) {
	api, err := h.api(relayURL, sess.Token)
	if err != nil {
		return model.Profile{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, relayTimeout)
	me, err := api.Me(cctx)
	cancel()
	if err != nil {
		return model.Profile{}, err
	}
	user := sess.User
	if me.User != nil {
		user = *me.User
	}
	if name == "" {
		name = profiles.DefaultName(user.Email, relayURL)
	}
	e := profiles.Entry{
		Profile: model.Profile{Name: name, RelayURL: relayURL, User: user, ExpiresAt: sess.ExpiresAt},
		Session: sess.Token,
	}
	switch {
	case me.Team != nil:
		e.Team = me.Team.ID
	case len(me.Teams) > 0:
		e.Team = me.Teams[0].ID
	}
	if err := h.profiles.Put(e); err != nil {
		return model.Profile{}, BadRequest("%v", err)
	}
	saved, err := h.profiles.Get(name)
	if err != nil {
		return model.Profile{}, err
	}
	saved.Valid = true
	return saved.Profile, nil
}

func (h *Hub) handleUse(w http.ResponseWriter, r *http.Request) {
	h.respond(w, func() (any, error) {
		name := r.PathValue("name")
		if err := h.profiles.Use(name); err != nil {
			return nil, err
		}
		e, err := h.profiles.Get(name)
		if err != nil {
			return nil, err
		}
		_, err = h.profileMe(r.Context(), e)
		e.Valid = err == nil
		return e.Profile, nil
	})
}

// countedDens is the query dens=<id>,<id> of a removal: the dens that the client counted. Empty: no den. nil:
// without the query, the client did not count.
func countedDens(r *http.Request) ([]string, error) {
	q, err := url.ParseQuery(r.URL.RawQuery) // r.URL.Query drops a bad list, and then all dens would go
	if err != nil {
		return nil, BadRequest("nothing is removed: the query of the request is not valid: %v", err)
	}
	if !q.Has("dens") {
		return nil, nil
	}
	return strings.Split(q.Get("dens"), ","), nil // [""] for no den
}

// handleDeleteProfile logs out on the relay, deletes the links the profile
// created and forgets it.
func (h *Hub) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	e, err := h.profiles.Get(name)
	if err != nil {
		h.writeErr(w, err)
		return
	}
	counted, err := countedDens(r)
	if err == nil {
		err = h.b.DeleteProfileLinks(r.Context(), name, counted)
	}
	if err != nil {
		h.writeErr(w, err)
		return
	}
	if !strings.HasPrefix(e.Session, "wt_") {
		if api, err := h.api(e.RelayURL, e.Session); err == nil {
			// The links are gone: a client that leaves now must not keep the session alive.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), relayTimeout)
			var ae *tunnel.APIError
			if err := api.Logout(ctx); err != nil && !(errors.As(err, &ae) && ae.Status == http.StatusUnauthorized) {
				h.log.Warn("relay logout", "profile", name, "err", err)
			}
			cancel()
		}
	}
	// The deletes of the dens can take long: the user can have signed in again with the same name.
	if err := h.profiles.RemoveSignIn(e); err != nil {
		h.writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
