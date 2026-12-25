package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Error codes beyond model.Err*: device polling and email verification.
const (
	codePending       = "authorization_pending"
	codeDenied        = "access_denied"
	codeExpired       = "expired"
	codeSlowDown      = "slow_down"
	codeEmailUnverify = "email_unverified"
)

// Handler serves the Relay API and the relay's Hub API under /api/.
func (rl *Relay) Handler() http.Handler {
	mux := http.NewServeMux()
	h := mux.HandleFunc
	h("GET /api/v1/relay/info", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, rl.infoFor(r)) })
	h("GET /api/v1/relay/route-host", rl.handleRouteHost)
	h("POST /api/v1/relay/identity", rl.limited(rl.handleIdentity))
	h("GET /api/v1/relay/install", rl.auth(accountOnly, rl.handleInstallInfo))
	h("GET /install.sh", rl.handleInstallScript)
	h("GET /install.ps1", rl.handleInstallScript)
	h("GET /releases/download/{tag}/{name}", rl.handleReleaseFile)
	h("GET /releases/latest/download/{name}", rl.handleReleaseFile)

	// Login forms.
	h("POST /api/v1/auth/signup", rl.limited(rl.handleSignup))
	h("POST /api/v1/auth/login", rl.limited(rl.handleLogin))
	h("POST /api/v1/auth/logout", rl.handleLogout)
	h("POST /api/v1/auth/password", rl.limited(rl.auth(sessionOnly, rl.handlePassword)))
	h("POST /api/v1/auth/device", rl.limited(rl.handleDeviceStart))
	h("POST /api/v1/auth/device/token", rl.handleDeviceToken)
	h("GET /api/v1/auth/device", rl.auth(accountOnly, rl.handleDeviceInfo))
	h("POST /api/v1/auth/device/approve", rl.auth(accountOnly, rl.handleDeviceApprove))
	h("POST /api/v1/auth/login-tokens", rl.auth(accountOnly, rl.handleLoginTokenCreate))
	h("POST /api/v1/auth/token-login", rl.limited(rl.handleTokenLogin))
	h("POST /api/v1/auth/email-link", rl.limited(rl.handleEmailLink))
	h("POST /api/v1/auth/email-link/verify", rl.limited(rl.handleEmailLinkVerify))
	h("POST /api/v1/auth/verify-email", rl.limited(rl.handleVerifyEmail))
	h("GET /api/v1/sessions", rl.auth(accountOnly|allowUnverified, rl.handleSessions))
	h("DELETE /api/v1/sessions/{id}", rl.auth(accountOnly|allowUnverified, rl.handleSessionDelete))
	h("GET /api/v1/tokens", rl.auth(accountOnly, rl.handleTokens))
	h("POST /api/v1/tokens", rl.auth(accountOnly, rl.handleTokenCreate))
	h("DELETE /api/v1/tokens/{id}", rl.auth(accountOnly, rl.handleTokenDelete))
	h("GET /api/v1/me", rl.auth(allowUnverified, rl.handleMe))
	h("PATCH /api/v1/me", rl.auth(accountOnly|allowUnverified, rl.handleMePatch))

	// Teams.
	h("GET /api/v1/teams", rl.auth(0, rl.handleTeams))
	h("POST /api/v1/teams", rl.auth(accountOnly, rl.handleTeamCreate))
	h("GET /api/v1/teams/{team}", rl.inTeam(roleAny, rl.handleTeamGet))
	h("PATCH /api/v1/teams/{team}", rl.inTeam(roleManager, rl.handleTeamPatch))
	h("DELETE /api/v1/teams/{team}", rl.inTeam(roleOwner, rl.handleTeamDelete))
	h("GET /api/v1/teams/{team}/members", rl.inTeam(roleAny, rl.handleMembers))
	h("PATCH /api/v1/teams/{team}/members/{user}", rl.inTeam(roleManager, rl.handleMemberPatch))
	h("DELETE /api/v1/teams/{team}/members/{user}", rl.inTeam(roleAny, rl.handleMemberDelete))
	h("GET /api/v1/teams/{team}/invites", rl.inTeam(roleManager, rl.handleInvites))
	h("POST /api/v1/teams/{team}/invites", rl.inTeam(roleManager, rl.handleInviteCreate))
	h("DELETE /api/v1/teams/{team}/invites/{id}", rl.inTeam(roleManager, rl.handleInviteDelete))
	h("GET /api/v1/invites/{token}", rl.limited(rl.handleInviteInfo))
	h("POST /api/v1/invites/{token}/accept", rl.auth(accountOnly|allowUnverified, rl.handleInviteAccept))
	h("GET /api/v1/teams/{team}/groups", rl.inTeam(roleManager, rl.handleGroups))
	h("POST /api/v1/teams/{team}/groups", rl.inTeam(roleManager, rl.handleGroupSave))
	h("PATCH /api/v1/teams/{team}/groups/{id}", rl.inTeam(roleManager, rl.handleGroupSave))
	h("DELETE /api/v1/teams/{team}/groups/{id}", rl.inTeam(roleManager, rl.handleGroupDelete))
	h("GET /api/v1/teams/{team}/rules", rl.inTeam(roleAny, rl.handleRules))
	h("POST /api/v1/teams/{team}/rules", rl.inTeam(roleManager, rl.handleRuleSave))
	h("PUT /api/v1/teams/{team}/rules/{id}", rl.inTeam(roleManager, rl.handleRuleSave))
	h("DELETE /api/v1/teams/{team}/rules/{id}", rl.inTeam(roleManager, rl.handleRuleDelete))
	h("POST /api/v1/teams/{team}/pairings", rl.inTeam(roleManager, rl.handlePairing))
	h("GET /api/v1/teams/{team}/billing", rl.inTeam(roleAny, rl.handleBilling))
	h("POST /api/v1/teams/{team}/billing/checkout", rl.inTeam(roleOwner, rl.handleCheckout))
	h("POST /api/v1/teams/{team}/billing/portal", rl.inTeam(roleOwner, rl.handlePortal))
	h("POST /api/v1/billing/stripe/webhook", rl.handleWebhook)

	// Team secrets.
	h("GET /api/v1/teams/{team}/secrets", rl.inTeam(roleAny, rl.handleSecrets))
	h("POST /api/v1/teams/{team}/secrets", rl.inTeam(roleAny, rl.handleSecretCreate))
	h("GET /api/v1/teams/{team}/secrets/{name}", rl.inTeam(roleAny, rl.handleSecretGet))
	h("PATCH /api/v1/teams/{team}/secrets/{name}", rl.inTeam(roleAny, rl.handleSecretPatch))
	h("DELETE /api/v1/teams/{team}/secrets/{name}", rl.inTeam(roleAny, rl.handleSecretDelete))
	h("POST /api/v1/teams/{team}/secrets/{name}/reveal", rl.inTeam(roleAny, rl.handleSecretReveal))
	h("POST /api/v1/teams/{team}/secrets/{name}/otp", rl.inTeam(roleAny, rl.handleSecretOTP))
	h("GET /api/v1/teams/{team}/secrets/{name}/versions", rl.inTeam(roleAny, rl.handleSecretVersions))
	h("POST /api/v1/teams/{team}/secrets/{name}/versions/{version}/restore", rl.inTeam(roleAny, rl.handleSecretRestore))
	h("GET /api/v1/teams/{team}/secrets/{name}/access", rl.inTeam(roleAny, rl.handleSecretAccess))
	h("POST /api/v1/teams/{team}/secrets/{name}/rules", rl.inTeam(roleAny, rl.handleSecretRuleCreate))
	h("PUT /api/v1/teams/{team}/secrets/{name}/rules/{id}", rl.inTeam(roleAny, rl.handleSecretRuleSave))
	h("DELETE /api/v1/teams/{team}/secrets/{name}/rules/{id}", rl.inTeam(roleAny, rl.handleSecretRuleDelete))
	h("GET /api/v1/teams/{team}/secrets/{name}/audit", rl.inTeam(roleAny, rl.handleSecretAudit))
	h("GET /api/v1/teams/{team}/secrets-audit", rl.inTeam(roleManager, rl.handleTeamSecretsAudit))

	// Nodes.
	h("POST /api/v1/nodes/register", rl.handleRegister)
	h("GET /api/v1/tunnel", rl.handleTunnel)
	h("GET /api/v1/nodes", rl.inTeam(roleAny, rl.handleNodes))
	h("GET /api/v1/dens", rl.inTeam(roleAny, rl.handleDens))
	h("GET /api/v1/metrics/current", rl.inTeam(roleAny, rl.handleMetrics))
	h("PATCH /api/v1/nodes/{id}", rl.inTeam(roleAny, rl.handleNodePatch))
	h("DELETE /api/v1/nodes/{id}", rl.handleNodeDelete)
	h("POST /api/v1/nodes/{id}/secrets/resolve", rl.handleSecretsResolve)
	h("POST /api/v1/nodes/{id}/secrets/use", rl.handleSecretUse)
	h("POST /api/v1/nodes/{id}/entrances/check", rl.handleEntranceCheck)
	h("GET /api/v1/nodes/{id}/entrances/{eid}/dial", rl.handleEntranceDial)
	h("POST /api/v1/nodes/{id}/clones/{cid}/prepare", rl.handleClonePrepare)
	h("PUT /api/v1/nodes/{id}/clones/{cid}/sections/{name}", rl.handleCloneSection)
	h("POST /api/v1/nodes/{id}/clones/{cid}/finish", rl.handleCloneFinish)
	h("GET /api/v1/nodes/{id}/clones/{cid}", rl.handleCloneState)
	h("POST /api/v1/nodes/{id}/clones/{cid}/abort", rl.handleCloneAbort)
	h("PATCH /api/v1/nodes/{id}/dens/{den}", rl.inTeam(roleAny, rl.handleDenPatch))
	h("/api/v1/nodes/{id}/{rest...}", rl.inTeam(roleAny, rl.handleProxy))
	h("POST /api/v1/port-urls", rl.inTeam(roleAny, rl.handlePortURL))

	// Relay entrances (routes).
	h("GET /api/v1/teams/{team}/entrances", rl.inTeam(roleAny, rl.handleEntrances))
	h("POST /api/v1/teams/{team}/entrances", rl.inTeam(roleAny, rl.handleEntranceCreate))
	h("GET /api/v1/teams/{team}/entrances/{id}", rl.inTeam(roleAny, rl.handleEntranceGet))
	h("PATCH /api/v1/teams/{team}/entrances/{id}", rl.inTeam(roleAny, rl.handleEntrancePatch))
	h("DELETE /api/v1/teams/{team}/entrances/{id}", rl.inTeam(roleAny, rl.handleEntranceDelete))
	h("GET /api/v1/teams/{team}/entrances/{id}/hold", rl.inTeam(roleAny, rl.handleEntranceHold))
	h("GET /api/v1/teams/{team}/entrances/{name}/connect", rl.inTeam(roleAny, rl.handleEntranceConnect))
	h("GET /api/v1/entrances", rl.inTeam(roleAny, rl.handleAnyEntrances))
	h("POST /api/v1/entrances", rl.inTeam(roleAny, rl.handleAnyEntranceCreate))
	h("GET /api/v1/entrances/{ref}", rl.inTeam(roleAny, rl.handleAnyEntranceGet))
	h("PATCH /api/v1/entrances/{ref}", rl.inTeam(roleAny, rl.handleAnyEntrancePatch))
	h("DELETE /api/v1/entrances/{ref}", rl.inTeam(roleAny, rl.handleAnyEntranceDelete))
	h("POST /api/v1/route-logins", rl.auth(0, rl.handleRouteLogin))
	h("/p/{token}", rl.handlePortPath)
	h("/p/{token}/{rest...}", rl.handlePortPath)

	// Operator.
	h("GET /api/v1/admin/users", rl.admin(rl.handleAdminUsers))
	h("PATCH /api/v1/admin/users/{id}", rl.admin(rl.handleAdminUserPatch))
	h("GET /api/v1/admin/teams", rl.admin(rl.handleAdminTeams))
	h("GET /api/v1/admin/nodes", rl.admin(rl.handleAdminNodes))
	h("GET /api/v1/admin/usage", rl.admin(rl.handleAdminUsage))
	h("GET /api/v1/admin/update", rl.admin(rl.handleAdminUpdate))
	h("POST /api/v1/admin/upgrade", rl.admin(rl.handleAdminUpgrade))
	h("PUT /api/v1/admin/upgrade/files/{name}", rl.admin(rl.handleAdminUpgradeFile))
	h("GET /api/v1/admin/secrets", rl.admin(rl.handleAdminSecrets))
	h("POST /api/v1/admin/secrets/rotate-key", rl.admin(rl.handleAdminSecretsRotate))
	h("POST /api/v1/admin/secrets/migrate", rl.admin(rl.handleAdminSecretsMigrate))
	h("POST /api/v1/admin/secrets/export", rl.admin(rl.handleAdminSecretsExport))
	h("POST /api/v1/admin/secrets/import", rl.admin(rl.handleAdminSecretsImport))
	h("GET /api/v1/admin/secrets/audit", rl.admin(rl.handleAdminSecretsAudit))
	h("GET /api/v1/admin/secrets/stores", rl.admin(rl.handleAdminSecretsStores))
	h("POST /api/v1/admin/secrets/store", rl.admin(rl.handleAdminSecretsStore))
	h("POST /api/v1/admin/secrets/unlock", rl.admin(rl.handleAdminSecretsUnlock))
	h("POST /api/v1/admin/secrets/lock", rl.admin(rl.handleAdminSecretsLock))
	h("POST /api/v1/admin/users", rl.admin(rl.handleAdminUserCreate))
	h("GET /api/v1/admin/users/{id}", rl.admin(rl.handleAdminUser))
	h("DELETE /api/v1/admin/users/{id}", rl.admin(rl.handleAdminUserDelete))
	h("POST /api/v1/admin/users/{id}/reset", rl.admin(rl.handleAdminUserReset))
	h("POST /api/v1/admin/teams", rl.admin(rl.handleAdminTeamCreate))
	h("PATCH /api/v1/admin/teams/{team}", rl.admin(rl.handleAdminTeamPatch))
	h("POST /api/v1/admin/teams/{team}/pairings", rl.admin(rl.handleAdminPairing))
	h("POST /api/v1/admin/teams/{team}/owner", rl.admin(rl.handleAdminTeamOwner))
	h("DELETE /api/v1/admin/teams/{team}", rl.admin(rl.handleAdminTeamDelete))
	h("DELETE /api/v1/admin/nodes/{team}/{node}", rl.admin(rl.handleAdminNodeDelete))
	h("GET /api/v1/admin/settings", rl.admin(rl.handleAdminSettings))
	h("PATCH /api/v1/admin/settings", rl.admin(rl.handleAdminSettingsPatch))
	h("GET /api/v1/admin/entrances", rl.admin(rl.handleAdminEntrances))
	h("PATCH /api/v1/admin/entrances", rl.admin(rl.handleAdminEntrancesPatch))

	h("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint")
	})
	return rl.ClientAddrs(mux)
}

// caller is an authenticated request: a session or an API token.
type caller struct {
	user      userRow
	sessionID string // set for sessions
	tokenID   string // set for API tokens
	tokenName string // name of the API token
	tokenTeam string // team scope of an API token
}

type authFlags int

const (
	allowUnverified authFlags = 1 << iota // usable before the email is confirmed
	accountOnly                           // not with a team-scoped API token
	sessionOnly                           // only with a session (implies accountOnly)
)

type callerHandler func(w http.ResponseWriter, r *http.Request, c *caller)

func (rl *Relay) auth(flags authFlags, h callerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, ok := rl.authenticate(w, r)
		if !ok {
			return
		}
		if flags&sessionOnly != 0 && c.sessionID == "" {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "this needs a signed-in session, not an API token")
			return
		}
		if flags&accountOnly != 0 && c.tokenTeam != "" {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "this API token is limited to one team")
			return
		}
		if flags&allowUnverified == 0 && rl.cfg.RequireEmailVerification && !c.user.EmailVerified {
			writeError(w, http.StatusForbidden, codeEmailUnverify, "confirm your email address first: open the link we sent to "+c.user.Email)
			return
		}
		h(w, r, c)
	}
}

// callerOf is the user of a session or API token of this relay, else errNotFound.
func (rl *Relay) callerOf(ctx context.Context, tok string) (*caller, error) {
	c := &caller{}
	var err error
	if strings.HasPrefix(tok, prefixAPI) {
		var t apiToken
		c.user, t, err = rl.store.apiTokenUser(ctx, tok)
		c.tokenID, c.tokenName, c.tokenTeam = t.id, t.name, t.team
	} else {
		var sr sessionRow
		c.user, sr, err = rl.store.sessionUser(ctx, tok)
		c.sessionID = sr.ID
	}
	return c, err
}

func (rl *Relay) authenticate(w http.ResponseWriter, r *http.Request) (*caller, bool) {
	tok := requestToken(r)
	if tok == "" {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "sign in first")
		return nil, false
	}
	c, err := rl.callerOf(r.Context(), tok)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "session or token is invalid or expired")
		return nil, false
	}
	if err != nil {
		rl.internal(w, err)
		return nil, false
	}
	if c.user.Disabled {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "this account is disabled")
		return nil, false
	}
	return c, true
}

type roleNeed int

const (
	roleAny roleNeed = iota
	roleManager
	roleOwner
)

// teamCaller is a caller inside one team.
type teamCaller struct {
	*caller
	membership
}

type teamHandler func(w http.ResponseWriter, r *http.Request, tc *teamCaller)

// inTeam resolves the team ({team} in the path, else X-Knoll-Team or
// ?team=, else the token's team, else the caller's first team by name) and
// checks the caller's role.
func (rl *Relay) inTeam(need roleNeed, h teamHandler) http.HandlerFunc {
	return rl.auth(0, func(w http.ResponseWriter, r *http.Request, c *caller) {
		m, ok := rl.resolveTeam(w, r, c)
		if !ok {
			return
		}
		switch {
		case need == roleOwner && m.Role != model.RoleOwner:
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only a team owner may do this")
			return
		case need == roleManager && !isManager(m.Role):
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only team owners and managers may do this")
			return
		}
		h(w, r, &teamCaller{caller: c, membership: m})
	})
}

func isManager(r model.Role) bool { return r == model.RoleOwner || r == model.RoleManager }

func (rl *Relay) resolveTeam(w http.ResponseWriter, r *http.Request, c *caller) (membership, bool) {
	ref := r.PathValue("team")
	if ref == "" {
		ref = strings.TrimSpace(r.Header.Get("X-Knoll-Team"))
	}
	if ref == "" {
		ref = r.URL.Query().Get("team")
	}
	if ref == "" {
		ref = c.tokenTeam
	}
	if ref == "" {
		teams, err := rl.store.userTeams(r.Context(), c.user.ID)
		if err != nil {
			rl.internal(w, err)
			return membership{}, false
		}
		if len(teams) == 0 {
			writeError(w, http.StatusNotFound, model.ErrNotFound, "you are not a member of any team")
			return membership{}, false
		}
		ref = teams[0].Team.ID
	}
	m, err := rl.store.memberOf(r.Context(), c.user.ID, ref)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such team")
		return membership{}, false
	}
	if err != nil {
		rl.internal(w, err)
		return membership{}, false
	}
	if c.tokenTeam != "" && m.Team.ID != c.tokenTeam {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "this API token is limited to another team")
		return membership{}, false
	}
	return m, true
}

func (rl *Relay) admin(h callerHandler) http.HandlerFunc {
	return rl.auth(accountOnly, func(w http.ResponseWriter, r *http.Request, c *caller) {
		ok, err := rl.isOperator(r.Context(), c.user.ID)
		if err != nil {
			rl.internal(w, err)
			return
		}
		if !ok {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "only the relay operator may do this")
			return
		}
		h(w, r, c)
	})
}

func (rl *Relay) limited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if wait, ok := rl.limiter.allow(clientIP(r)); !ok {
			w.Header().Set("Retry-After", retryAfter(wait))
			writeError(w, http.StatusTooManyRequests, model.ErrUnavailable, "too many attempts, try again later")
			return
		}
		h(w, r)
	}
}

func (rl *Relay) internal(w http.ResponseWriter, err error) {
	rl.log.Error("request failed", "err", err)
	writeError(w, http.StatusInternalServerError, model.ErrInternal, "internal error")
}

// fail maps store errors to answers.
func (rl *Relay) fail(w http.ResponseWriter, err error, notFound string) {
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, model.ErrNotFound, notFound)
	case errors.Is(err, errQuota):
		writeError(w, http.StatusForbidden, model.ErrQuotaExceeded, "the team's plan limit is reached")
	case errors.Is(err, errLastOwner), errors.Is(err, errAlreadyMember), errors.Is(err, errSlugTaken),
		errors.Is(err, errNameTaken), errors.Is(err, errEmailTaken), errors.Is(err, errSubscription),
		errors.As(err, new(errLastOwnerOf)):
		writeError(w, http.StatusConflict, model.ErrConflict, err.Error())
	case errors.Is(err, errNotMember):
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
	case errors.Is(err, errInviteEmail):
		writeError(w, http.StatusForbidden, model.ErrForbidden, err.Error())
	default:
		rl.internal(w, err)
	}
}

// publicURL is the configured public URL, else the request's origin. Use it only for links in the
// answer to the caller: a forged Host then changes only the caller's own answer. Emails use mailURL.
func (rl *Relay) publicURL(r *http.Request) string {
	if rl.cfg.PublicURL != "" {
		return rl.cfg.PublicURL
	}
	proxied := rl.fromProxy(r)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if proxied && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Host
	if proxied {
		if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
			host = fh
		}
	}
	return scheme + "://" + host
}

// mailURL is the base of links in emails: the configured public URL only, never the request.
// New refuses SMTP without a public URL.
func (rl *Relay) mailURL() string { return rl.cfg.PublicURL }

func urlWith(base, path string, q url.Values) string {
	return base + path + "?" + q.Encode()
}

// requestToken reads a bearer token, or ?token= on WebSocket upgrades only
// (browsers cannot set headers there; elsewhere URLs leak into logs).
func requestToken(r *http.Request) string {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return strings.TrimSpace(tok)
	}
	if isWebSocket(r) {
		return r.URL.Query().Get("token")
	}
	return ""
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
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

// decodeOptionalJSON accepts an empty body.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
	if err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}
