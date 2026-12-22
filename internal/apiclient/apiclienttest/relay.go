package apiclienttest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The relay half of the fake hub. Role checks follow ARCHITECTURE.md; rules are stored, not evaluated.

type fakeUser struct {
	model.User
	password string
}

type fakeTeam struct {
	model.Team
	members map[string]model.Role // user id -> role
	joined  map[string]time.Time
	groups  []*model.Group
	rules   []*model.Rule
	invites []*model.Invite
	billing model.BillingInfo
}

type fakeSession struct {
	id      string
	userID  string
	client  string
	created time.Time
	expires time.Time
}

type fakeAPIToken struct {
	model.APIToken
	userID string
}

type fakeDevice struct {
	auth     model.DeviceAuth
	userID   string // set when approved
	denied   bool
	expires  time.Time
	lastPoll time.Time
	done     bool
}

type relayState struct {
	users       []*fakeUser
	sessions    map[string]*fakeSession  // token -> session
	apiTokens   map[string]*fakeAPIToken // token -> token
	loginTokens map[string]string        // wl_ token -> user id
	devices     map[string]*fakeDevice   // device code -> device
	teams       []*fakeTeam
	pairings    []model.Pairing
	tagUpdates  []model.TagsRequest

	// DeviceInterval and DeviceExpiresIn are what device logins announce.
	deviceInterval  int
	deviceExpiresIn int
	strictPolling   bool // answer slow_down when polled faster than the interval
	plansOff        bool // every team has the unlimited plan, like a relay with --plans off
}

type ctxKey struct{}

func token(prefix string) string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func newRelayState() relayState {
	return relayState{
		sessions:        map[string]*fakeSession{},
		apiTokens:       map[string]*fakeAPIToken{},
		loginTokens:     map[string]string{},
		devices:         map[string]*fakeDevice{},
		deviceInterval:  1,
		deviceExpiresIn: 600,
	}
}

// AddUser creates a relay user with a first team named "<local part>'s team"
// that the user owns. It returns the user id.
func (h *Hub) AddUser(email, password string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	u := h.addUserLocked(email, password)
	h.addTeamLocked(strings.SplitN(email, "@", 2)[0]+"s-team", u.ID)
	return u.ID
}

func (h *Hub) addUserLocked(email, password string) *fakeUser {
	h.nextID++
	u := &fakeUser{User: model.User{ID: fmt.Sprintf("u%d", h.nextID), Email: email, Name: strings.SplitN(email, "@", 2)[0], EmailVerified: true, CreatedAt: time.Now().UTC()}, password: password}
	h.relay.users = append(h.relay.users, u)
	return u
}

func (h *Hub) addTeamLocked(slug, owner string) *fakeTeam {
	t := &fakeTeam{
		Team: model.Team{
			ID: token("")[:16], Slug: slug, Name: slug, // 16 random hex characters, as on a real relay
			Plan:     model.TeamPlan{Name: "free", MaxMembers: 2, MaxNodes: 3, MaxDens: 5, BillingStatus: "none"},
			Settings: model.TeamSettings{MemberNodeActions: []string{"view", "create"}, MemberDenActions: []string{"view"}},
		},
		members: map[string]model.Role{owner: model.RoleOwner},
		joined:  map[string]time.Time{owner: time.Now().UTC()},
	}
	h.relay.teams = append(h.relay.teams, t)
	return t
}

// AddTeam creates a team owned by the user with this email and returns its id.
func (h *Hub) AddTeam(slug, ownerEmail string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.addTeamLocked(slug, h.userByEmail(ownerEmail).ID).ID
}

// SetTeamID gives a team another id, as only a modified relay does.
func (h *Hub) SetTeamID(team, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.teamByRef(team).ID = id
}

// SetPlansOff makes the relay act like one with --plans off: every team is unlimited.
func (h *Hub) SetPlansOff() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.relay.plansOff = true
}

// AddMember puts a user in a team with a role.
func (h *Hub) AddMember(teamID, email string, role model.Role) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.teamByRef(teamID)
	u := h.userByEmail(email)
	t.members[u.ID] = role
	t.joined[u.ID] = time.Now().UTC()
}

// Session returns a new session token of a user.
func (h *Hub) Session(email string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newSessionLocked(h.userByEmail(email).ID, "test").Token
}

// SessionCount is the number of live sessions.
func (h *Hub) SessionCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.relay.sessions)
}

// ApproveDevice answers a pending device login as the user with this email.
func (h *Hub) ApproveDevice(userCode, email string, approve bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range h.relay.devices {
		if d.auth.UserCode == userCode {
			if approve {
				d.userID = h.userByEmail(email).ID
			} else {
				d.denied = true
			}
			return nil
		}
	}
	return fmt.Errorf("no device login with code %s", userCode)
}

// PendingDeviceCodes returns the user codes of device logins not yet answered.
func (h *Hub) PendingDeviceCodes() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, d := range h.relay.devices {
		if d.userID == "" && !d.denied && !d.done {
			out = append(out, d.auth.UserCode)
		}
	}
	sort.Strings(out)
	return out
}

// SetDeviceTiming sets the poll interval and lifetime that device logins
// announce, and whether polls faster than the interval get slow_down.
func (h *Hub) SetDeviceTiming(interval, expiresIn int, strict bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.relay.deviceInterval, h.relay.deviceExpiresIn, h.relay.strictPolling = interval, expiresIn, strict
}

// Rules returns the rules of a team.
func (h *Hub) Rules(teamID string) []model.Rule {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []model.Rule
	for _, r := range h.teamByRef(teamID).rules {
		out = append(out, *r)
	}
	return out
}

// TagUpdates returns the node and den PATCH bodies received so far.
func (h *Hub) TagUpdates() []model.TagsRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.relay.tagUpdates)
}

func (h *Hub) userByEmail(email string) *fakeUser {
	for _, u := range h.relay.users {
		if strings.EqualFold(u.Email, email) {
			return u
		}
	}
	panic("apiclienttest: no user " + email)
}

func (h *Hub) userByID(id string) *fakeUser {
	for _, u := range h.relay.users {
		if u.ID == id {
			return u
		}
	}
	return nil
}

func (h *Hub) teamByRef(ref string) *fakeTeam {
	for _, t := range h.relay.teams {
		if t.ID == ref || t.Slug == ref {
			return t
		}
	}
	return nil
}

func (h *Hub) newSessionLocked(userID, client string) model.Session {
	tok := token("ws_")
	h.nextID++
	now := time.Now().UTC()
	s := &fakeSession{id: fmt.Sprintf("s%d", h.nextID), userID: userID, client: client, created: now, expires: now.Add(30 * 24 * time.Hour)}
	h.relay.sessions[tok] = s
	return model.Session{Token: tok, User: h.userByID(userID).User, ExpiresAt: s.expires}
}

// caller is the authenticated relay user of a request.
type caller struct {
	user       *fakeUser
	session    string // session token, empty for API tokens
	tokenTeam  string // team limit of an API token
	team       *fakeTeam
	role       model.Role
	teamHeader string
}

func (h *Hub) callerFor(r *http.Request) *caller {
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if auth == "" {
		return nil
	}
	c := &caller{}
	if s, ok := h.relay.sessions[auth]; ok && time.Now().Before(s.expires) {
		c.user, c.session = h.userByID(s.userID), auth
	} else if t, ok := h.relay.apiTokens[auth]; ok {
		c.user, c.tokenTeam = h.userByID(t.userID), t.TeamID
	} else {
		return nil
	}
	c.teamHeader = r.Header.Get("X-Knoll-Team")
	if c.teamHeader == "" {
		c.teamHeader = r.URL.Query().Get("team")
	}
	if c.teamHeader != "" {
		if t := h.teamByRef(c.teamHeader); t != nil {
			if role, ok := t.members[c.user.ID]; ok {
				c.team, c.role = t, role
			}
		}
	} else if teams := h.teamsOf(c.user.ID); len(teams) > 0 {
		c.team = teams[0]
		c.role = c.team.members[c.user.ID]
	}
	return c
}

func (h *Hub) teamsOf(userID string) []*fakeTeam {
	var out []*fakeTeam
	for _, t := range h.relay.teams {
		if _, ok := t.members[userID]; ok {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (h *Hub) teamView(t *fakeTeam, userID string) model.Team {
	v := t.Team
	if h.relay.plansOff {
		v.Plan = model.TeamPlan{Name: model.PlanUnlimited, BillingStatus: "none"}
	}
	v.Role = t.members[userID]
	v.Usage = model.TeamUsage{Members: len(t.members)}
	for _, n := range h.nodes {
		if n.TeamID == t.ID {
			v.Usage.Nodes++
		}
	}
	return v
}

func rank(r model.Role) int {
	switch r {
	case model.RoleOwner:
		return 4
	case model.RoleManager:
		return 3
	case model.RoleMember:
		return 2
	case model.RoleViewer:
		return 1
	}
	return 0
}

func callerOf(r *http.Request) *caller {
	c, _ := r.Context().Value(ctxKey{}).(*caller)
	return c
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, 400, model.ErrBadRequest, "bad JSON: "+err.Error())
		return false
	}
	return true
}

// publicPaths need no token.
var publicPaths = []string{
	"/api/v1/relay/info", "/api/v1/auth/signup", "/api/v1/auth/login", "/api/v1/auth/device",
	"/api/v1/auth/device/token", "/api/v1/auth/token-login", "/api/v1/auth/email-link",
	"/api/v1/auth/email-link/verify", "/healthz",
}

func isPublic(r *http.Request) bool {
	if slices.Contains(publicPaths, r.URL.Path) {
		return true
	}
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/invites/")
}

// withCaller authenticates relay users next to the local token.
func (h *Hub) withCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		c := h.callerFor(r)
		h.mu.Unlock()
		if c != nil {
			if c.tokenTeam != "" && c.team != nil && c.team.ID != c.tokenTeam {
				writeError(w, 403, model.ErrForbidden, "this API token is limited to another team")
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, c))
		} else if !isPublic(r) && (!h.authorized(r) || h.Token == "" && r.Header.Get("Authorization") != "") {
			writeError(w, 401, model.ErrUnauthorized, "missing or wrong token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// teamRoute runs f for a team path when the caller has at least role need.
func (h *Hub) teamRoute(need model.Role, f func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		if c == nil {
			writeError(w, 401, model.ErrUnauthorized, "sign in first")
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		t := h.teamByRef(r.PathValue("team"))
		role := model.Role("")
		if t != nil {
			role = t.members[c.user.ID]
		}
		if t == nil || role == "" {
			writeError(w, 404, model.ErrNotFound, "team "+r.PathValue("team")+" not found")
			return
		}
		if c.tokenTeam != "" && c.tokenTeam != t.ID {
			writeError(w, 403, model.ErrForbidden, "this API token is limited to another team")
			return
		}
		if rank(role) < rank(need) {
			writeError(w, 403, model.ErrForbidden, fmt.Sprintf("your role %s in team %s does not allow this", role, t.Name))
			return
		}
		c.team, c.role = t, role
		f(w, r, c, t)
	}
}

// userRoute runs f for a signed-in caller.
func (h *Hub) userRoute(f func(w http.ResponseWriter, r *http.Request, c *caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := callerOf(r)
		if c == nil {
			writeError(w, 401, model.ErrUnauthorized, "sign in first")
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		f(w, r, c)
	}
}

func (h *Hub) relayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/v1/relay/info", func(w http.ResponseWriter, r *http.Request) {
		info := model.RelayInfo{Name: "fake", Version: "test", Signup: "open", DeviceLogin: true}
		h.mu.Lock()
		if h.secrets.totpOff {
			info.Version = "0.2.14"
		}
		info.APIFeatures, info.Entrances = h.relayFeatures, h.relayEntrances
		h.mu.Unlock()
		writeJSON(w, 200, info)
	})
	mux.HandleFunc("POST /api/v1/auth/signup", func(w http.ResponseWriter, r *http.Request) {
		var cr model.Credentials
		if !decode(w, r, &cr) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, u := range h.relay.users {
			if strings.EqualFold(u.Email, cr.Email) {
				writeError(w, 409, model.ErrConflict, "an account with this email exists")
				return
			}
		}
		if len(cr.Password) < 8 {
			writeError(w, 400, model.ErrBadRequest, "the password needs 8 characters or more")
			return
		}
		u := h.addUserLocked(cr.Email, cr.Password)
		h.addTeamLocked(strings.SplitN(cr.Email, "@", 2)[0]+"s-team", u.ID)
		writeJSON(w, 201, h.newSessionLocked(u.ID, cr.Client))
	})
	mux.HandleFunc("POST /api/v1/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var cr model.Credentials
		if !decode(w, r, &cr) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, u := range h.relay.users {
			if strings.EqualFold(u.Email, cr.Email) && u.password == cr.Password {
				writeJSON(w, 200, h.newSessionLocked(u.ID, cr.Client))
				return
			}
		}
		writeError(w, 401, model.ErrUnauthorized, "wrong email or password")
	})
	mux.HandleFunc("POST /api/v1/auth/logout", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		delete(h.relay.sessions, c.session)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/v1/auth/device", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.nextID++
		code := fmt.Sprintf("ABCD-%04d", h.nextID)
		d := &fakeDevice{auth: model.DeviceAuth{
			DeviceCode: token("dc_"), UserCode: code,
			VerificationURI: h.Server.URL + "/device", VerificationURIComplete: h.Server.URL + "/device?code=" + code,
			ExpiresIn: h.relay.deviceExpiresIn, Interval: h.relay.deviceInterval,
		}}
		d.expires = time.Now().Add(time.Duration(d.auth.ExpiresIn) * time.Second)
		h.relay.devices[d.auth.DeviceCode] = d
		writeJSON(w, 200, d.auth)
	})
	mux.HandleFunc("POST /api/v1/auth/device/token", func(w http.ResponseWriter, r *http.Request) {
		var req model.DeviceTokenRequest
		if !decode(w, r, &req) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		d, ok := h.relay.devices[req.DeviceCode]
		switch {
		case !ok || d.done:
			writeError(w, 400, model.ErrBadRequest, "unknown device code")
		case time.Now().After(d.expires):
			writeError(w, 410, "expired", "the code expired")
		case h.relay.strictPolling && !d.lastPoll.IsZero() && time.Since(d.lastPoll) < time.Duration(d.auth.Interval)*time.Second:
			d.lastPoll = time.Now()
			writeError(w, 429, "slow_down", "poll slower")
		case d.denied:
			d.done = true
			writeError(w, 403, "access_denied", "the sign-in was declined")
		case d.userID == "":
			d.lastPoll = time.Now()
			writeError(w, 428, "authorization_pending", "waiting for approval")
		default:
			d.done = true
			writeJSON(w, 200, h.newSessionLocked(d.userID, "device"))
		}
	})
	mux.HandleFunc("POST /api/v1/auth/device/approve", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		var req model.DeviceApproveRequest
		if !decode(w, r, &req) {
			return
		}
		for _, d := range h.relay.devices {
			if d.auth.UserCode == req.UserCode {
				if req.Approve {
					d.userID = c.user.ID
				} else {
					d.denied = true
				}
				w.WriteHeader(204)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such code")
	}))
	mux.HandleFunc("POST /api/v1/auth/login-tokens", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		tok := token("wl_")
		h.relay.loginTokens[tok] = c.user.ID
		writeJSON(w, 201, model.LoginToken{Token: tok, ExpiresAt: time.Now().Add(10 * time.Minute).UTC()})
	}))
	mux.HandleFunc("POST /api/v1/auth/token-login", func(w http.ResponseWriter, r *http.Request) {
		var req model.TokenLoginRequest
		if !decode(w, r, &req) {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		uid, ok := h.relay.loginTokens[req.Token]
		if !ok {
			writeError(w, 401, model.ErrUnauthorized, "this login token is not valid or was used")
			return
		}
		delete(h.relay.loginTokens, req.Token)
		writeJSON(w, 200, h.newSessionLocked(uid, req.Client))
	})
	mux.HandleFunc("POST /api/v1/auth/email-link", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("GET /api/v1/sessions", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		out := []model.SessionInfo{}
		for tok, s := range h.relay.sessions {
			if s.userID == c.user.ID {
				out = append(out, model.SessionInfo{ID: s.id, Client: s.client, Current: tok == c.session, CreatedAt: s.created, LastUsedAt: s.created, ExpiresAt: s.expires})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("DELETE /api/v1/sessions/{id}", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		for tok, s := range h.relay.sessions {
			if s.userID == c.user.ID && s.id == r.PathValue("id") {
				delete(h.relay.sessions, tok)
				w.WriteHeader(204)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such session")
	}))
	mux.HandleFunc("GET /api/v1/tokens", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		out := []model.APIToken{}
		for _, t := range h.relay.apiTokens {
			if t.userID == c.user.ID {
				v := t.APIToken
				v.Token = ""
				out = append(out, v)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/tokens", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		var req model.APITokenRequest
		if !decode(w, r, &req) {
			return
		}
		if req.TeamID != "" {
			t := h.teamByRef(req.TeamID)
			if t == nil {
				writeError(w, 404, model.ErrNotFound, "no such team")
				return
			}
			req.TeamID = t.ID
		}
		h.nextID++
		tok := token("wt_")
		t := &fakeAPIToken{APIToken: model.APIToken{ID: fmt.Sprintf("k%d", h.nextID), Name: req.Name, Prefix: tok[:7], TeamID: req.TeamID, Token: tok, CreatedAt: time.Now().UTC()}, userID: c.user.ID}
		h.relay.apiTokens[tok] = t
		writeJSON(w, 201, t.APIToken)
	}))
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		for tok, t := range h.relay.apiTokens {
			if t.userID == c.user.ID && t.ID == r.PathValue("id") {
				delete(h.relay.apiTokens, tok)
				w.WriteHeader(204)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such token")
	}))
	mux.HandleFunc("GET /api/v1/teams", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		out := []model.Team{}
		for _, t := range h.teamsOf(c.user.ID) {
			out = append(out, h.teamView(t, c.user.ID))
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/teams", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		var req model.CreateTeamRequest
		if !decode(w, r, &req) {
			return
		}
		slug := req.Slug
		if slug == "" {
			slug = strings.ToLower(strings.ReplaceAll(req.Name, " ", "-"))
		}
		if h.teamByRef(slug) != nil {
			writeError(w, 409, model.ErrConflict, "slug "+slug+" is taken")
			return
		}
		t := h.addTeamLocked(slug, c.user.ID)
		t.Name = req.Name
		writeJSON(w, 201, h.teamView(t, c.user.ID))
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		writeJSON(w, 200, h.teamView(t, c.user.ID))
	}))
	mux.HandleFunc("PATCH /api/v1/teams/{team}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.UpdateTeamRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Name != nil {
			t.Name = *req.Name
		}
		if req.Settings != nil {
			t.Settings = *req.Settings
		}
		writeJSON(w, 200, h.teamView(t, c.user.ID))
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}", h.teamRoute(model.RoleOwner, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		h.relay.teams = slices.DeleteFunc(h.relay.teams, func(x *fakeTeam) bool { return x == t })
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/members", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		out := []model.Member{}
		for id, role := range t.members {
			m := model.Member{User: h.userByID(id).User, Role: role, Groups: []string{}, JoinedAt: t.joined[id]}
			for _, g := range t.groups {
				if slices.Contains(g.Members, id) {
					m.Groups = append(m.Groups, g.ID)
				}
			}
			out = append(out, m)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].User.Email < out[j].User.Email })
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("PATCH /api/v1/teams/{team}/members/{user}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.UpdateMemberRequest
		if !decode(w, r, &req) {
			return
		}
		id := r.PathValue("user")
		old, ok := t.members[id]
		if !ok {
			writeError(w, 404, model.ErrNotFound, "no such member")
			return
		}
		if (old == model.RoleOwner || req.Role == model.RoleOwner) && c.role != model.RoleOwner {
			writeError(w, 403, model.ErrForbidden, "only an owner changes owners")
			return
		}
		if rank(req.Role) == 0 {
			writeError(w, 400, model.ErrBadRequest, "unknown role "+string(req.Role))
			return
		}
		t.members[id] = req.Role
		writeJSON(w, 200, model.Member{User: h.userByID(id).User, Role: req.Role, Groups: []string{}, JoinedAt: t.joined[id]})
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}/members/{user}", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		id := r.PathValue("user")
		if id != c.user.ID && rank(c.role) < rank(model.RoleManager) {
			writeError(w, 403, model.ErrForbidden, "managers remove members")
			return
		}
		if _, ok := t.members[id]; !ok {
			writeError(w, 404, model.ErrNotFound, "no such member")
			return
		}
		delete(t.members, id)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/invites", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		out := []model.Invite{}
		for _, i := range t.invites {
			out = append(out, *i)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/invites", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.InviteRequest
		if !decode(w, r, &req) {
			return
		}
		if !h.relay.plansOff && t.Plan.MaxMembers > 0 && len(t.members)+len(t.invites) >= t.Plan.MaxMembers {
			writeError(w, 403, model.ErrQuotaExceeded, fmt.Sprintf("the %s plan allows %d members", t.Plan.Name, t.Plan.MaxMembers))
			return
		}
		h.nextID++
		inv := &model.Invite{ID: fmt.Sprintf("i%d", h.nextID), Email: req.Email, Role: req.Role, Link: h.Server.URL + "/invite/" + token("wi_"), ExpiresAt: time.Now().Add(7 * 24 * time.Hour).UTC(), CreatedBy: c.user.ID}
		t.invites = append(t.invites, inv)
		writeJSON(w, 201, inv)
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}/invites/{id}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		n := len(t.invites)
		t.invites = slices.DeleteFunc(t.invites, func(i *model.Invite) bool { return i.ID == r.PathValue("id") })
		if n == len(t.invites) {
			writeError(w, 404, model.ErrNotFound, "no such invite")
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/groups", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		out := []model.Group{}
		for _, g := range t.groups {
			out = append(out, *g)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/groups", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.GroupRequest
		if !decode(w, r, &req) {
			return
		}
		h.nextID++
		g := &model.Group{ID: fmt.Sprintf("g%d", h.nextID), Name: req.Name, Members: []string{}}
		if req.Members != nil {
			g.Members = *req.Members
		}
		t.groups = append(t.groups, g)
		writeJSON(w, 201, g)
	}))
	mux.HandleFunc("PATCH /api/v1/teams/{team}/groups/{id}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.GroupRequest
		if !decode(w, r, &req) {
			return
		}
		for _, g := range t.groups {
			if g.ID == r.PathValue("id") {
				if req.Name != "" {
					g.Name = req.Name
				}
				if req.Members != nil {
					for _, id := range *req.Members {
						if _, ok := t.members[id]; !ok {
							writeError(w, 400, model.ErrBadRequest, "user "+id+" is not a member")
							return
						}
					}
					g.Members = *req.Members
				}
				writeJSON(w, 200, g)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "no such group")
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}/groups/{id}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		t.groups = slices.DeleteFunc(t.groups, func(g *model.Group) bool { return g.ID == r.PathValue("id") })
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/rules", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		out := []model.Rule{}
		for _, x := range t.rules {
			out = append(out, *x)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/rules", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.RuleRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Effect != "allow" && req.Effect != "deny" || len(req.Actions) == 0 || req.Subject == "" || req.Resource == "" {
			writeError(w, 400, model.ErrBadRequest, "a rule needs a subject, a resource, actions and the effect allow or deny")
			return
		}
		h.nextID++
		x := &model.Rule{ID: fmt.Sprintf("r%d", h.nextID), Subject: req.Subject, Resource: req.Resource, Actions: req.Actions, Effect: req.Effect, Note: req.Note, CreatedBy: c.user.ID, CreatedAt: time.Now().UTC()}
		t.rules = append(t.rules, x)
		writeJSON(w, 201, x)
	}))
	mux.HandleFunc("DELETE /api/v1/teams/{team}/rules/{id}", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		n := len(t.rules)
		t.rules = slices.DeleteFunc(t.rules, func(x *model.Rule) bool { return x.ID == r.PathValue("id") })
		if n == len(t.rules) {
			writeError(w, 404, model.ErrNotFound, "no such rule")
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/pairings", h.teamRoute(model.RoleManager, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		h.nextID++
		p := model.Pairing{Code: fmt.Sprintf("PAIR-%04d", h.nextID), TeamID: t.ID, ExpiresAt: time.Now().Add(15 * time.Minute).UTC()}
		h.relay.pairings = append(h.relay.pairings, p)
		writeJSON(w, 201, p)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/billing", h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		v := h.teamView(t, c.user.ID)
		writeJSON(w, 200, model.BillingInfo{Enabled: !h.relay.plansOff, SeatPriceUSD: 5, Interval: "month", Plan: v.Plan, Usage: v.Usage, CanManage: c.role == model.RoleOwner})
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/billing/checkout", h.teamRoute(model.RoleOwner, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		var req model.CheckoutRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Seats < 1 {
			writeError(w, 400, model.ErrBadRequest, "seats must be 1 or more")
			return
		}
		writeJSON(w, 200, model.URLResponse{URL: fmt.Sprintf("https://checkout.example/%s?seats=%d", t.ID, req.Seats)})
	}))
	mux.HandleFunc("POST /api/v1/teams/{team}/billing/portal", h.teamRoute(model.RoleOwner, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		writeJSON(w, 200, model.URLResponse{URL: "https://portal.example/" + t.ID})
	}))
	mux.HandleFunc("PATCH /api/v1/nodes/{node}", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		var req model.TagsRequest
		if !decode(w, r, &req) {
			return
		}
		if c.team == nil || rank(c.role) < rank(model.RoleManager) {
			writeError(w, 403, model.ErrForbidden, "you may not manage this node")
			return
		}
		for i := range h.nodes {
			n := &h.nodes[i]
			if n.ID == r.PathValue("node") && n.TeamID == c.team.ID {
				h.relay.tagUpdates = append(h.relay.tagUpdates, req)
				if req.Name != nil {
					n.Name = *req.Name
				}
				if req.Tags != nil {
					n.Tags = *req.Tags
				}
				writeJSON(w, 200, n)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "node not found in this team")
	}))
	mux.HandleFunc("DELETE /api/v1/nodes/{node}", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		if c.team == nil || rank(c.role) < rank(model.RoleManager) {
			writeError(w, 403, model.ErrForbidden, "you may not manage this node")
			return
		}
		n := len(h.nodes)
		h.nodes = slices.DeleteFunc(h.nodes, func(x model.NodeSummary) bool { return x.ID == r.PathValue("node") && x.TeamID == c.team.ID })
		if n == len(h.nodes) {
			writeError(w, 404, model.ErrNotFound, "node not found in this team")
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("PATCH /api/v1/nodes/{node}/dens/{id}", h.userRoute(func(w http.ResponseWriter, r *http.Request, c *caller) {
		var req model.TagsRequest
		if !decode(w, r, &req) {
			return
		}
		b, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
		if b == nil {
			writeError(w, 404, model.ErrNotFound, "den not found")
			return
		}
		if c.role == model.RoleViewer {
			writeError(w, 403, model.ErrForbidden, "you may not manage this den")
			return
		}
		h.relay.tagUpdates = append(h.relay.tagUpdates, req)
		if req.Tags != nil {
			b.Tags = *req.Tags
		}
		writeJSON(w, 200, b)
	}))
}

// relayMe answers GET /api/v1/me for a relay user.
func (h *Hub) relayMe(c *caller) model.Me {
	me := model.Me{Context: "relay", User: &c.user.User, Teams: []model.Team{}, Version: "test"}
	for _, t := range h.teamsOf(c.user.ID) {
		me.Teams = append(me.Teams, h.teamView(t, c.user.ID))
	}
	if c.team != nil {
		v := h.teamView(c.team, c.user.ID)
		me.Team = &v
	}
	return me
}
