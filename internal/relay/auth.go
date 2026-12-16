package relay

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/mburakdonmez/knoll/internal/mailer"
	"github.com/mburakdonmez/knoll/internal/model"
)

// bcryptCost is the cost of password hashes (docs/ARCHITECTURE.md, Auth).
var bcryptCost = 12

// dummyHash makes logins of unknown emails cost the same as real ones.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("knoll-timing-equalizer"), bcryptCost)

func validEmail(email string) bool {
	return len(email) >= 3 && len(email) <= 254 && strings.Count(email, "@") == 1 &&
		!strings.HasPrefix(email, "@") && !strings.HasSuffix(email, "@") && !strings.ContainsAny(email, " \t\r\n<>,;\"")
}

func validPassword(p string) string {
	if len(p) < 8 {
		return "password must have at least 8 characters"
	}
	if len(p) > 72 {
		return "password must have at most 72 bytes"
	}
	return ""
}

func clientName(r *http.Request, given string) string {
	if given = strings.TrimSpace(given); given != "" {
		return truncate(given, 200)
	}
	return truncate(r.UserAgent(), 200)
}

func (rl *Relay) newSession(ctx context.Context, w http.ResponseWriter, r *http.Request, u model.User, client string) {
	tok, exp, err := rl.store.createSession(ctx, u.ID, clientName(r, client))
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.Session{Token: tok, User: u, ExpiresAt: exp})
}

func (rl *Relay) handleSignup(w http.ResponseWriter, r *http.Request) {
	var c model.Credentials
	if !decodeJSON(w, r, &c) {
		return
	}
	c.Email = normalizeEmail(c.Email)
	c.Name = strings.TrimSpace(c.Name)
	if !validEmail(c.Email) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "enter a valid email address")
		return
	}
	if msg := validPassword(c.Password); msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	if len(c.Name) > 100 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have at most 100 characters")
		return
	}
	ctx := r.Context()
	// The owner signup of a relay without owner takes only its owner setup code, whatever the mode:
	// the first account, or the owner email while signups prove no email.
	// Else open: anyone; invite: with an invite; closed: nobody. The owner email may always sign up.
	setup := rl.SetupCode()
	owner := rl.ownerSignup(c.Email, setup)
	mode := rl.signup()
	allowed := mode == "open" || mode == "invite" && c.Invite != "" || c.Email == rl.cfg.OwnerEmail
	switch {
	case owner && !checkSetupCode(c.SetupCode, setup):
		writeError(w, http.StatusForbidden, model.ErrForbidden, errSetupCode.Error())
		return
	case !owner && !allowed:
		msg := "signup is closed on this relay"
		if mode == "invite" {
			msg = "signup on this relay needs an invite"
		}
		writeError(w, http.StatusForbidden, model.ErrForbidden, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(c.Password), bcryptCost)
	if err != nil {
		rl.internal(w, err)
		return
	}
	var u model.User
	err = rl.store.inTx(ctx, func(tx *sql.Tx) error {
		if owner {
			if err := rl.claimFirst(ctx, tx); err != nil {
				return err
			}
		}
		if c.Invite != "" {
			iv, err := rl.store.inviteByToken(ctx, tx, c.Invite)
			if err != nil {
				return err
			}
			if iv.Email != c.Email {
				return errInviteEmail
			}
			// An invite proves the email address.
			if u, err = rl.store.createUser(ctx, tx, c.Email, c.Name, hash, true); err != nil {
				return err
			}
			_, err = rl.store.acceptInvite(ctx, tx, c.Invite, u)
			return err
		}
		if u, err = rl.store.createUser(ctx, tx, c.Email, c.Name, hash, false); err != nil {
			return err
		}
		local, _, _ := strings.Cut(c.Email, "@")
		_, err := rl.store.createTeam(ctx, tx, u.ID, local+"'s team", "", 0, nil)
		return err
	})
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "the invite is invalid, used or expired")
		return
	}
	if errors.Is(err, errSetupCode) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "the owner setup code was used: this relay has an owner")
		return
	}
	if err != nil {
		rl.fail(w, err, "")
		return
	}
	if owner {
		rl.setupDone()
		rl.log.Info("relay owner created with the owner setup code", "user", u.ID)
	}
	rl.log.Info("user created", "user", u.ID, "invite", c.Invite != "")
	if !u.EmailVerified && rl.cfg.RequireEmailVerification {
		rl.sendVerification(r, u)
	}
	if err := rl.bindLocal(rl.ctx); err != nil {
		rl.log.Warn("attach host node", "err", err)
	}
	rl.newSession(ctx, w, r, u, c.Client)
}

func (rl *Relay) handleLogin(w http.ResponseWriter, r *http.Request) {
	var c model.Credentials
	if !decodeJSON(w, r, &c) {
		return
	}
	c.Email = normalizeEmail(c.Email)
	u, hash, err := rl.store.userByEmail(r.Context(), c.Email)
	if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return
	}
	if errors.Is(err, errNotFound) || len(hash) == 0 {
		// Unknown emails and users without a password cost one hash compare too.
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(c.Password))
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, errInvalidCreds.Error())
		return
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(c.Password)) != nil {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, errInvalidCreds.Error())
		return
	}
	if u.Disabled {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "this account is disabled")
		return
	}
	rl.newSession(r.Context(), w, r, u.User, c.Client)
}

func (rl *Relay) handleLogout(w http.ResponseWriter, r *http.Request) {
	if tok := requestToken(r); tok != "" && !strings.HasPrefix(tok, prefixAPI) {
		if err := rl.store.deleteSessionByToken(r.Context(), tok); err != nil {
			rl.internal(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handlePassword(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.PasswordChangeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if msg := validPassword(req.New); msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	hash, err := rl.store.passwordHash(r.Context(), c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	// A user without a password sets the first one without the current one.
	if len(hash) > 0 && bcrypt.CompareHashAndPassword(hash, []byte(req.Current)) != nil {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "the current password is wrong")
		return
	}
	nh, err := bcrypt.GenerateFromPassword([]byte(req.New), bcryptCost)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if err := rl.store.setPassword(r.Context(), c.user.ID, nh); err != nil {
		rl.internal(w, err)
		return
	}
	// Other sign-ins end; this one stays.
	if err := rl.store.deleteOtherSessions(r.Context(), c.user.ID, c.sessionID); err != nil {
		rl.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Device code flow

func (rl *Relay) handleDeviceStart(w http.ResponseWriter, r *http.Request) {
	var req model.DeviceAuthRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	device, code, exp, err := rl.store.createDevice(r.Context(), clientName(r, req.Client))
	if err != nil {
		rl.internal(w, err)
		return
	}
	base := rl.publicURL(r)
	writeJSON(w, http.StatusOK, model.DeviceAuth{
		DeviceCode: device, UserCode: code,
		VerificationURI:         base + "/device",
		VerificationURIComplete: urlWith(base, "/device", url.Values{"code": {code}}),
		ExpiresIn:               int(exp.Sub(rl.cfg.Now()).Seconds()),
		Interval:                int(devicePollEvery.Seconds()),
	})
}

func (rl *Relay) handleDeviceToken(w http.ResponseWriter, r *http.Request) {
	var req model.DeviceTokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !strings.HasPrefix(req.DeviceCode, prefixDevice) {
		writeError(w, http.StatusGone, codeExpired, "the device code is unknown or expired")
		return
	}
	d, err := rl.store.pollDevice(r.Context(), req.DeviceCode)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusGone, codeExpired, "the device code is unknown or expired")
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	now := rl.cfg.Now()
	switch {
	case !now.Before(d.Expires):
		writeError(w, http.StatusGone, codeExpired, "the device code expired")
	case d.Status == "denied":
		writeError(w, http.StatusForbidden, codeDenied, "the sign-in was denied")
	case d.Status == "approved":
		u, err := rl.store.userByID(r.Context(), d.UserID)
		if err != nil || u.Disabled {
			writeError(w, http.StatusForbidden, codeDenied, "the account is not available")
			return
		}
		rl.newSession(r.Context(), w, r, u.User, d.Client)
	case !d.LastPoll.IsZero() && now.Sub(d.LastPoll) < devicePollEvery/2:
		w.Header().Set("Retry-After", retryAfter(devicePollEvery))
		writeError(w, http.StatusTooManyRequests, codeSlowDown, "poll less often")
	default:
		writeError(w, http.StatusPreconditionRequired, codePending, "waiting for the browser to confirm")
	}
}

// deviceInfo is GET /api/v1/auth/device?code=: what the approval page shows.
type deviceInfo struct {
	UserCode  string    `json:"user_code"`
	Client    string    `json:"client"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (rl *Relay) handleDeviceInfo(w http.ResponseWriter, r *http.Request, c *caller) {
	d, err := rl.store.deviceByUserCode(r.Context(), r.URL.Query().Get("code"))
	if err == nil && d.Status != "pending" {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "the code is unknown, used or expired")
		return
	}
	writeJSON(w, http.StatusOK, deviceInfo{UserCode: d.UserCode, Client: d.Client, ExpiresAt: d.Expires})
}

func (rl *Relay) handleDeviceApprove(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.DeviceApproveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := rl.store.decideDevice(r.Context(), req.UserCode, c.user.ID, req.Approve); err != nil {
		rl.fail(w, err, "the code is unknown, used or expired")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// One-time login tokens

func (rl *Relay) handleLoginTokenCreate(w http.ResponseWriter, r *http.Request, c *caller) {
	tok, exp, err := rl.store.createLoginToken(r.Context(), rl.store.db, kindLogin, prefixLogin, c.user.ID, LoginTokenTTL)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.LoginToken{Token: tok, ExpiresAt: exp})
}

func (rl *Relay) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	var req model.TokenLoginRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	rl.loginWithToken(w, r, kindLogin, req.Token, req.Client, false)
}

// loginWithToken consumes a one-time token and opens a session.
func (rl *Relay) loginWithToken(w http.ResponseWriter, r *http.Request, kind, token, client string, verify bool) {
	userID, err := rl.store.consumeLoginToken(r.Context(), kind, strings.TrimSpace(token))
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "the token is invalid, used or expired")
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	u, err := rl.store.userByID(r.Context(), userID)
	if err != nil {
		rl.fail(w, err, "no such user")
		return
	}
	if u.Disabled {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "this account is disabled")
		return
	}
	if verify && !u.EmailVerified {
		// Whoever made the account before may not be the owner of the email: their password and sign-ins end.
		if err := rl.store.claimEmail(r.Context(), u.ID); err != nil {
			rl.internal(w, err)
			return
		}
		rl.log.Info("first email sign-in: password, sessions and API tokens removed", "user", u.ID)
		u.EmailVerified = true
	}
	rl.newSession(r.Context(), w, r, u.User, client)
}

// Email links

func (rl *Relay) handleEmailLink(w http.ResponseWriter, r *http.Request) {
	var req model.EmailLinkRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !rl.mail.Configured() {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "email sign-in is off on this relay")
		return
	}
	email := normalizeEmail(req.Email)
	// Always 204, whether the email has an account or not.
	u, _, err := rl.store.userByEmail(r.Context(), email)
	if err == nil && !u.Disabled {
		if _, ok := rl.mailRate.allow("mail:" + email); ok {
			tok, _, err := rl.store.createLoginToken(r.Context(), rl.store.db, kindEmail, prefixEmail, u.ID, EmailLinkTTL)
			if err != nil {
				rl.internal(w, err)
				return
			}
			l := emailLoginLink(rl.mailURL(), tok)
			rl.sendAsync(func(ctx context.Context) error {
				return rl.mail.SendLoginLink(ctx, email, mailer.Link{Link: l, ExpiresIn: EmailLinkTTL, RelayName: rl.cfg.Name})
			})
		}
	} else if err != nil && !errors.Is(err, errNotFound) {
		rl.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handleEmailLinkVerify(w http.ResponseWriter, r *http.Request) {
	var req model.EmailLinkVerifyRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	rl.loginWithToken(w, r, kindEmail, req.Token, "email link", true)
}

// handleVerifyEmail confirms an email with the token from the email, or,
// with an empty token and a session, sends the email again.
func (rl *Relay) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	var req model.EmailLinkVerifyRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	if req.Token != "" {
		userID, err := rl.store.consumeLoginToken(r.Context(), kindVerify, strings.TrimSpace(req.Token))
		if errors.Is(err, errNotFound) {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "the link is invalid, used or expired")
			return
		}
		if err == nil {
			err = rl.store.setVerified(r.Context(), rl.store.db, userID)
		}
		if err != nil {
			rl.internal(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	c, ok := rl.authenticate(w, r)
	if !ok {
		return
	}
	if c.user.EmailVerified {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !rl.mail.Configured() {
		writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, "this relay sends no email")
		return
	}
	rl.sendVerification(r, c.user.User)
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) sendVerification(r *http.Request, u model.User) {
	if _, ok := rl.mailRate.allow("mail:" + u.Email); !ok {
		return
	}
	tok, _, err := rl.store.createLoginToken(r.Context(), rl.store.db, kindVerify, prefixVerify, u.ID, VerifyTTL)
	if err != nil {
		rl.log.Error("create verification token", "err", err)
		return
	}
	l := urlWith(rl.mailURL(), "/verify-email", url.Values{"token": {tok}})
	rl.sendAsync(func(ctx context.Context) error {
		return rl.mail.SendVerification(ctx, u.Email, mailer.Link{Link: l, ExpiresIn: VerifyTTL, RelayName: rl.cfg.Name})
	})
}

// sendAsync sends mail in the background, so the answer time does not tell
// whether an email was sent.
func (rl *Relay) sendAsync(send func(ctx context.Context) error) {
	rl.wg.Add(1)
	go func() {
		defer rl.wg.Done()
		ctx, cancel := context.WithTimeout(rl.ctx, time.Minute)
		defer cancel()
		if err := send(ctx); err != nil {
			rl.log.Warn("send mail", "err", err)
		}
	}()
}

// Sessions and API tokens

func (rl *Relay) handleSessions(w http.ResponseWriter, r *http.Request, c *caller) {
	ss, err := rl.store.sessions(r.Context(), c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	for i := range ss {
		ss[i].Current = ss[i].ID == c.sessionID
	}
	writeJSON(w, http.StatusOK, ss)
}

func (rl *Relay) handleSessionDelete(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := rl.store.deleteSession(r.Context(), c.user.ID, r.PathValue("id")); err != nil {
		rl.fail(w, err, "no such session")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handleTokens(w http.ResponseWriter, r *http.Request, c *caller) {
	ts, err := rl.store.apiTokens(r.Context(), c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ts)
}

func (rl *Relay) handleTokenCreate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.APITokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have 1-100 characters")
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "expires_in_days must be 0-3650")
		return
	}
	if req.TeamID != "" {
		m, err := rl.store.memberOf(r.Context(), c.user.ID, req.TeamID)
		if err != nil {
			rl.fail(w, err, "no such team")
			return
		}
		req.TeamID = m.Team.ID
	}
	t, err := rl.store.createAPIToken(r.Context(), c.user.ID, req)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (rl *Relay) handleTokenDelete(w http.ResponseWriter, r *http.Request, c *caller) {
	if err := rl.store.deleteAPIToken(r.Context(), c.user.ID, r.PathValue("id")); err != nil {
		rl.fail(w, err, "no such token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Me

func (rl *Relay) handleMe(w http.ResponseWriter, r *http.Request, c *caller) {
	ctx := r.Context()
	me := model.Me{Context: "relay", User: &c.user.User, Version: rl.cfg.Version, Teams: []model.Team{}}
	ms, err := rl.store.userTeams(ctx, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	for _, m := range ms {
		if c.tokenTeam != "" && m.Team.ID != c.tokenTeam {
			continue
		}
		t, err := rl.teamView(ctx, m.Team, m.Role)
		if err != nil {
			rl.internal(w, err)
			return
		}
		me.Teams = append(me.Teams, t)
	}
	want := strings.TrimSpace(r.Header.Get("X-Knoll-Team"))
	if want == "" {
		want = r.URL.Query().Get("team")
	}
	for i := range me.Teams {
		if want == "" || me.Teams[i].ID == want || me.Teams[i].Slug == want {
			me.Team = &me.Teams[i]
			break
		}
	}
	if want != "" && me.Team == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such team")
		return
	}
	if c.tokenTeam == "" {
		if me.Operator, err = rl.isOperator(ctx, c.user.ID); err != nil {
			rl.internal(w, err)
			return
		}
	}
	has, err := rl.store.hasPassword(ctx, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	me.NoPassword = !has
	writeJSON(w, http.StatusOK, me)
}

func (rl *Relay) handleMePatch(w http.ResponseWriter, r *http.Request, c *caller) {
	var req struct {
		Name *string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	u := c.user.User
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if len(name) > 100 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name must have at most 100 characters")
			return
		}
		if err := rl.store.setUserName(r.Context(), u.ID, name); err != nil {
			rl.internal(w, err)
			return
		}
		u.Name = name
	}
	writeJSON(w, http.StatusOK, u)
}
