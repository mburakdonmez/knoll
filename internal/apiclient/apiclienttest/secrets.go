package apiclienttest

import (
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The secret manager half of the fake relay. Values stay in memory; every
// caller has all actions unless SetSecretAllowed limits a secret.

var allSecretActions = []string{model.ActionList, model.ActionUse, model.ActionRead, model.ActionWrite, model.ActionDelete, model.ActionManage}

type fakeSecret struct {
	meta   model.Secret
	values [][]byte // index = version - 1
	kinds  []string // index = version - 1: plain or totp
	rules  []*model.Rule
}

type secretState struct {
	off     bool                   // answer 404 "no such endpoint", like an old relay
	totpOff bool                   // answer like a relay without feature totp
	items   map[string]*fakeSecret // team id/name
	allowed map[string][]string    // name -> actions of every caller
	audit   []model.SecretAuditEntry
	reveals int
	backup  *model.SecretsBackup
	pass    string
	status  model.SecretsStoreStatus
	// storePass is the passphrase of the file store (unlock model).
	storePass string
	puts      []model.DenSecretsRequest
	uses      []model.SecretUseRequest
}

func (s *secretState) init() {
	if s.items == nil {
		s.items = map[string]*fakeSecret{}
		s.allowed = map[string][]string{}
		s.status = model.SecretsStoreStatus{Enabled: true, Store: "file", Setting: "auto", Health: "ok", Detail: "The master key is in the file store.", KeyID: "k1", Keys: 1}
	}
}

// SetSecretsOff makes every secret endpoint answer like a relay without the secret manager.
func (h *Hub) SetSecretsOff(off bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.off = off
}

// SetTOTPOff makes the relay answer like Knoll 0.2.14: secrets, but no TOTP.
func (h *Hub) SetTOTPOff(off bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.totpOff = off
}

// AddTOTPSecret stores a TOTP secret (a base32 seed or an otpauth URI) in a team.
func (h *Hub) AddTOTPSecret(team, name, value string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.init()
	uri, err := normalizeTOTP(name, value)
	if err != nil {
		panic(err)
	}
	h.addSecretLocked(team, model.SecretCreateRequest{Name: name, Kind: model.SecretKindTOTP}, []byte(uri))
}

// AddSecret stores a secret with one text version in a team.
func (h *Hub) AddSecret(team, name, value string, tags ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.init()
	h.addSecretLocked(team, model.SecretCreateRequest{Name: name, Value: value, Tags: tags}, []byte(value))
}

// SetSecretAllowed sets the actions every caller has on a secret.
func (h *Hub) SetSecretAllowed(name string, actions ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.init()
	h.secrets.allowed[name] = actions
}

// SecretValue returns the stored value of the current version.
func (h *Hub) SecretValue(team, name string) ([]byte, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.init()
	s, ok := h.secrets.items[team+"/"+name]
	if !ok {
		return nil, false
	}
	return s.values[len(s.values)-1], true
}

// SecretReveals counts reveal calls.
func (h *Hub) SecretReveals() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.secrets.reveals
}

// DenSecretPuts returns the bodies of PUT dens/{id}/secrets.
func (h *Hub) DenSecretPuts() []model.DenSecretsRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.secrets.puts)
}

// SecretUses returns the bodies of POST dens/{id}/secrets/use.
func (h *Hub) SecretUses() []model.SecretUseRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.secrets.uses)
}

// SecretsStatus returns the fake key store state.
func (h *Hub) SecretsStatus() model.SecretsStoreStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secrets.init()
	return h.secrets.status
}

func (h *Hub) actionsOf(name string) []string {
	if a, ok := h.secrets.allowed[name]; ok {
		return a
	}
	return allSecretActions
}

func (h *Hub) secretView(s *fakeSecret) model.Secret {
	v := s.meta
	v.Allowed = slices.Clone(h.actionsOf(v.Name))
	v.Versions = len(s.values)
	cur := s.values[len(s.values)-1]
	v.Size, v.Binary = len(cur), !utf8.Valid(cur) || slices.Contains(cur, 0)
	v.UsableBy = 1
	v.Kind, v.TOTP = model.SecretKindPlain, nil
	if s.kinds[len(s.kinds)-1] == model.SecretKindTOTP {
		v.Kind, v.TOTP = model.SecretKindTOTP, totpInfo(string(cur))
	}
	if h.secrets.totpOff {
		v.Kind, v.TOTP = "", nil
	}
	return v
}

// normalizeTOTP checks a TOTP value like the relay and gives the stored URI.
func normalizeTOTP(name, value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "otpauth://") {
		u, err := url.Parse(value)
		if err != nil || u.Host != "totp" {
			return "", fmt.Errorf("the value is not an otpauth://totp/ URI")
		}
		q := u.Query()
		seed, err := normalizeSeed(q.Get("secret"))
		if err != nil {
			return "", err
		}
		q.Set("secret", seed)
		for k, d := range map[string]string{"algorithm": model.TOTPDefaultAlgorithm, "digits": strconv.Itoa(model.TOTPDefaultDigits), "period": strconv.Itoa(model.TOTPDefaultPeriod)} {
			if q.Get(k) == "" {
				q.Set(k, d)
			}
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	seed, err := normalizeSeed(value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("otpauth://totp/%s?algorithm=SHA1&digits=6&period=30&secret=%s", url.PathEscape(name), seed), nil
}

func normalizeSeed(s string) (string, error) {
	s = strings.TrimRight(strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(s)), "=")
	if _, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s); err != nil || s == "" {
		return "", fmt.Errorf("the TOTP secret is not valid base32")
	}
	return s, nil
}

func totpInfo(uri string) *model.TOTPInfo {
	u, err := url.Parse(uri)
	if err != nil {
		return nil
	}
	q := u.Query()
	info := &model.TOTPInfo{Issuer: q.Get("issuer"), Account: strings.TrimPrefix(u.Path, "/"), Algorithm: q.Get("algorithm")}
	if i := strings.Index(info.Account, ":"); i >= 0 {
		info.Issuer, info.Account = info.Account[:i], info.Account[i+1:]
	}
	info.Digits, _ = strconv.Atoi(q.Get("digits"))
	info.Period, _ = strconv.Atoi(q.Get("period"))
	return info
}

// fakeKind checks the kind of a request and gives the value to store.
func (h *Hub) fakeKind(w http.ResponseWriter, name, kind string, v []byte) (string, []byte, bool) {
	switch kind {
	case "", model.SecretKindPlain:
		return model.SecretKindPlain, v, true
	case model.SecretKindTOTP:
		if h.secrets.totpOff {
			writeError(w, 400, model.ErrBadRequest, "unknown field kind")
			return "", nil, false
		}
		uri, err := normalizeTOTP(name, string(v))
		if err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return "", nil, false
		}
		return model.SecretKindTOTP, []byte(uri), true
	}
	writeError(w, 400, model.ErrBadRequest, "kind must be plain or totp")
	return "", nil, false
}

func (h *Hub) addSecretLocked(team string, req model.SecretCreateRequest, value []byte) *fakeSecret {
	now := time.Now().UTC()
	h.nextID++
	s := &fakeSecret{
		meta: model.Secret{ID: fmt.Sprintf("sec%d", h.nextID), Name: req.Name, Description: req.Description, Tags: req.Tags, Version: 1,
			ExpiresAt: req.ExpiresAt, CreatedAt: now, UpdatedAt: now},
		values: [][]byte{value},
		kinds:  []string{model.SecretKindPlain},
	}
	if req.Kind == model.SecretKindTOTP {
		s.kinds[0] = model.SecretKindTOTP
	}
	if s.meta.Tags == nil {
		s.meta.Tags = []string{}
	}
	h.secrets.items[team+"/"+req.Name] = s
	return s
}

func decodeValue(value, encoding string) ([]byte, error) {
	switch encoding {
	case "", model.EncodingText:
		return []byte(value), nil
	case model.EncodingBase64:
		return base64.StdEncoding.DecodeString(value)
	}
	return nil, fmt.Errorf("unknown encoding %q", encoding)
}

// secretRoute finds the team and, when the path has {name}, the secret, and checks action.
func (h *Hub) secretRoute(action string, f func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret)) http.HandlerFunc {
	team := h.teamRoute(model.RoleViewer, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam) {
		h.secrets.init()
		var s *fakeSecret
		if name := r.PathValue("name"); name != "" {
			s = h.secrets.items[t.ID+"/"+name]
			if s == nil || len(h.actionsOf(name)) == 0 {
				writeError(w, 404, model.ErrNotFound, "secret "+name+" not found")
				return
			}
			if action != "" && !slices.Contains(h.actionsOf(name), action) {
				writeError(w, 403, model.ErrForbidden, "you may not "+action+" secret "+name)
				return
			}
		}
		f(w, r, c, t, s)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		off := h.secrets.off
		h.mu.Unlock()
		if off {
			writeError(w, 404, model.ErrNotFound, "no such endpoint")
			return
		}
		team(w, r)
	}
}

func (h *Hub) secretAudit(t *fakeTeam, c *caller, name, action string, version int) {
	h.secrets.audit = append(h.secrets.audit, model.SecretAuditEntry{
		ID: int64(len(h.secrets.audit) + 1), At: time.Now().UTC(), TeamID: t.ID, Secret: name, Action: action, Version: version,
		User: &c.user.User,
	})
}

func (h *Hub) secretRoutes(mux *http.ServeMux) {
	base := "/api/v1/teams/{team}/secrets"
	one := base + "/{name}"
	mux.HandleFunc("GET "+base, h.secretRoute("", func(w http.ResponseWriter, r *http.Request, _ *caller, t *fakeTeam, _ *fakeSecret) {
		out := []model.Secret{}
		for k, s := range h.secrets.items {
			if strings.HasPrefix(k, t.ID+"/") && len(h.actionsOf(s.meta.Name)) > 0 {
				out = append(out, h.secretView(s))
			}
		}
		slices.SortFunc(out, func(a, b model.Secret) int { return strings.Compare(a.Name, b.Name) })
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+base, h.secretRoute("", func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, _ *fakeSecret) {
		var req model.SecretCreateRequest
		if !decode(w, r, &req) {
			return
		}
		if _, ok := h.secrets.items[t.ID+"/"+req.Name]; ok {
			writeError(w, 409, model.ErrConflict, "secret "+req.Name+" exists")
			return
		}
		v, err := decodeValue(req.Value, req.Encoding)
		if err != nil || len(v) == 0 {
			writeError(w, 400, model.ErrBadRequest, "the value is empty or not valid")
			return
		}
		kind, v, ok := h.fakeKind(w, req.Name, req.Kind, v)
		if !ok {
			return
		}
		req.Kind = kind
		s := h.addSecretLocked(t.ID, req, v)
		h.secretAudit(t, c, req.Name, model.AuditCreate, 1)
		writeJSON(w, 201, h.secretView(s))
	}))
	mux.HandleFunc("GET "+one, h.secretRoute("", func(w http.ResponseWriter, r *http.Request, _ *caller, _ *fakeTeam, s *fakeSecret) {
		writeJSON(w, 200, h.secretView(s))
	}))
	mux.HandleFunc("PATCH "+one, h.secretRoute(model.ActionWrite, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret) {
		var req model.SecretUpdateRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Description != nil {
			s.meta.Description = *req.Description
		}
		if req.Tags != nil {
			s.meta.Tags = *req.Tags
		}
		if req.ExpiresAt != nil {
			s.meta.ExpiresAt = req.ExpiresAt
		}
		if req.ClearExpiry {
			s.meta.ExpiresAt = nil
		}
		action := model.AuditUpdate
		if req.Value == nil && req.Kind != "" {
			writeError(w, 400, model.ErrBadRequest, "kind needs a value")
			return
		}
		if req.Value != nil {
			v, err := decodeValue(*req.Value, req.Encoding)
			if err != nil {
				writeError(w, 400, model.ErrBadRequest, "the value is not valid")
				return
			}
			kind := req.Kind
			if kind == "" {
				kind = s.kinds[len(s.kinds)-1]
			}
			kind, v, ok := h.fakeKind(w, s.meta.Name, kind, v)
			if !ok {
				return
			}
			s.values, s.kinds = append(s.values, v), append(s.kinds, kind)
			s.meta.Version = len(s.values)
			action = model.AuditVersion
		}
		s.meta.UpdatedAt = time.Now().UTC()
		h.secretAudit(t, c, s.meta.Name, action, s.meta.Version)
		writeJSON(w, 200, h.secretView(s))
	}))
	mux.HandleFunc("DELETE "+one, h.secretRoute(model.ActionDelete, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret) {
		delete(h.secrets.items, t.ID+"/"+s.meta.Name)
		h.secretAudit(t, c, s.meta.Name, model.AuditDelete, 0)
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST "+one+"/reveal", h.secretRoute(model.ActionRead, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret) {
		var req model.SecretRevealRequest
		if !decode(w, r, &req) {
			return
		}
		v := req.Version
		if v == 0 {
			v = len(s.values)
		}
		if v < 1 || v > len(s.values) {
			writeError(w, 404, model.ErrNotFound, fmt.Sprintf("secret %s has no version %d", s.meta.Name, req.Version))
			return
		}
		h.secrets.reveals++
		h.secretAudit(t, c, s.meta.Name, model.AuditReveal, v)
		val := s.values[v-1]
		out := model.SecretValue{Name: s.meta.Name, Version: v, Encoding: model.EncodingText, Value: string(val)}
		if !utf8.Valid(val) || slices.Contains(val, 0) {
			out.Encoding, out.Value = model.EncodingBase64, base64.StdEncoding.EncodeToString(val)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+one+"/otp", h.secretRoute(model.ActionUse, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret) {
		if h.secrets.totpOff {
			writeError(w, 404, model.ErrNotFound, "no such endpoint")
			return
		}
		if s.kinds[len(s.kinds)-1] != model.SecretKindTOTP {
			writeError(w, 409, model.ErrConflict, "secret "+s.meta.Name+" is not a TOTP secret")
			return
		}
		info := totpInfo(string(s.values[len(s.values)-1]))
		h.secretAudit(t, c, s.meta.Name, model.AuditOTPShow, len(s.values))
		writeJSON(w, 200, fakeOTP(s.meta.Name, len(s.values), info))
	}))
	mux.HandleFunc("GET "+one+"/versions", h.secretRoute("", func(w http.ResponseWriter, r *http.Request, _ *caller, _ *fakeTeam, s *fakeSecret) {
		out := []model.SecretVersion{}
		for i := len(s.values) - 1; i >= 0; i-- {
			out = append(out, model.SecretVersion{Version: i + 1, Size: len(s.values[i]), Current: i == len(s.values)-1, CreatedAt: s.meta.CreatedAt, Kind: s.kinds[i]})
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+one+"/versions/{version}/restore", h.secretRoute(model.ActionWrite, func(w http.ResponseWriter, r *http.Request, c *caller, t *fakeTeam, s *fakeSecret) {
		v, err := strconv.Atoi(r.PathValue("version"))
		if err != nil || v < 1 || v > len(s.values) {
			writeError(w, 404, model.ErrNotFound, "no such version")
			return
		}
		s.values, s.kinds = append(s.values, slices.Clone(s.values[v-1])), append(s.kinds, s.kinds[v-1])
		s.meta.Version = len(s.values)
		h.secretAudit(t, c, s.meta.Name, model.AuditRestore, s.meta.Version)
		writeJSON(w, 200, h.secretView(s))
	}))
	mux.HandleFunc("GET "+one+"/access", h.secretRoute("", func(w http.ResponseWriter, r *http.Request, _ *caller, t *fakeTeam, s *fakeSecret) {
		out := model.SecretAccess{Rules: []model.Rule{}, Members: []model.SecretMemberAccess{}, Defaults: []string{model.ActionList, model.ActionUse}}
		for _, rl := range s.rules {
			out.Rules = append(out.Rules, *rl)
		}
		for id, role := range t.members {
			if u := h.userByID(id); u != nil {
				out.Members = append(out.Members, model.SecretMemberAccess{User: u.User, Role: role, Groups: []string{}, Actions: h.actionsOf(s.meta.Name)})
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+one+"/rules", h.secretRoute(model.ActionManage, func(w http.ResponseWriter, r *http.Request, c *caller, _ *fakeTeam, s *fakeSecret) {
		var req model.RuleRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Resource != "secret:"+s.meta.Name {
			writeError(w, 400, model.ErrBadRequest, "the resource must be secret:"+s.meta.Name)
			return
		}
		h.nextID++
		rl := &model.Rule{ID: fmt.Sprintf("r%d", h.nextID), Subject: req.Subject, Resource: req.Resource, Actions: req.Actions, Effect: req.Effect,
			Note: req.Note, CreatedBy: c.user.ID, CreatedAt: time.Now().UTC()}
		s.rules = append(s.rules, rl)
		writeJSON(w, 201, rl)
	}))
	mux.HandleFunc("DELETE "+one+"/rules/{id}", h.secretRoute(model.ActionManage, func(w http.ResponseWriter, r *http.Request, _ *caller, _ *fakeTeam, s *fakeSecret) {
		for i, rl := range s.rules {
			if rl.ID == r.PathValue("id") {
				s.rules = slices.Delete(s.rules, i, i+1)
				w.WriteHeader(204)
				return
			}
		}
		writeError(w, 404, model.ErrNotFound, "rule not found")
	}))
	auditOf := func(w http.ResponseWriter, name string, t *fakeTeam) {
		out := []model.SecretAuditEntry{}
		for i := len(h.secrets.audit) - 1; i >= 0; i-- {
			e := h.secrets.audit[i]
			if (t == nil || e.TeamID == t.ID) && (name == "" || e.Secret == name) {
				out = append(out, e)
			}
		}
		writeJSON(w, 200, out)
	}
	mux.HandleFunc("GET "+one+"/audit", h.secretRoute(model.ActionManage, func(w http.ResponseWriter, r *http.Request, _ *caller, t *fakeTeam, s *fakeSecret) {
		auditOf(w, s.meta.Name, t)
	}))
	mux.HandleFunc("GET /api/v1/teams/{team}/secrets-audit", h.secretRoute("", func(w http.ResponseWriter, r *http.Request, _ *caller, t *fakeTeam, _ *fakeSecret) {
		auditOf(w, "", t)
	}))
	mux.HandleFunc("PUT /api/v1/nodes/{node}/api/v1/dens/{id}/secrets", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		var req model.DenSecretsRequest
		if !decode(w, r, &req) {
			return
		}
		h.secrets.puts = append(h.secrets.puts, req)
		b.Secrets = req.Secrets
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/secrets/use", h.withDen(h.useSecret))

	admin := func(f func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return h.userRoute(func(w http.ResponseWriter, r *http.Request, _ *caller) {
			if h.secrets.off {
				writeError(w, 404, model.ErrNotFound, "no such endpoint")
				return
			}
			h.secrets.init()
			f(w, r)
		})
	}
	mux.HandleFunc("GET /api/v1/admin/secrets", admin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, h.secrets.status)
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/rotate-key", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.ConfirmRequest
		if !decode(w, r, &req) {
			return
		}
		if !req.Confirm {
			writeError(w, 400, model.ErrBadRequest, "confirm is required")
			return
		}
		h.secrets.status.Keys++
		h.secrets.status.KeyID = fmt.Sprintf("k%d", h.secrets.status.Keys)
		writeJSON(w, 200, h.secrets.status)
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/migrate", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.SecretsMigrateRequest
		if !decode(w, r, &req) {
			return
		}
		h.secrets.status.Store, h.secrets.status.Setting, h.secrets.status.SettingStored = req.To, req.To, true
		writeJSON(w, 200, h.secrets.status)
	}))
	mux.HandleFunc("GET /api/v1/admin/secrets/stores", admin(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, model.SecretsStores{Stores: []model.SecretsStoreOption{
			{Kind: "auto", Available: true, Picks: "file", Passphrase: true},
			{Kind: "file", Available: true, Passphrase: true},
			{Kind: "file:plain", Available: true, Note: "No encryption."},
			{Kind: "systemd-creds", Reason: "systemd 255 needs root.", HostSteps: &model.SecretsHostSteps{Text: "Run one time.", Commands: "sudo systemctl daemon-reload"}},
		}})
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/store", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.SecretsStoreRequest
		if !decode(w, r, &req) {
			return
		}
		st := &h.secrets.status
		switch {
		case !req.Confirm && st.Enabled:
			writeError(w, 400, model.ErrBadRequest, "send confirm: true")
		case req.Store == "file" && len(req.Passphrase) < 12:
			writeError(w, 400, model.ErrBadRequest, "The file store needs a passphrase of 12 characters or more.")
		case req.Store == "file:plain" && req.ConfirmPlain != "file:plain":
			writeError(w, 400, model.ErrBadRequest, "send confirm_plain")
		default:
			h.secrets.storePass = req.Passphrase
			st.Store, st.Setting, st.SettingStored, st.Unlock = req.Store, req.Store, req.Store != "", req.Store == "file"
			if req.Store == "" {
				st.Store, st.Setting = "file:plain", "file:plain"
			}
			writeJSON(w, 200, st)
		}
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/unlock", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.SecretsUnlockRequest
		if !decode(w, r, &req) {
			return
		}
		st := &h.secrets.status
		switch {
		case st.Health != "locked":
			writeError(w, 409, model.ErrConflict, "The master key is not locked.")
		case req.Passphrase != h.secrets.storePass:
			writeError(w, 400, model.ErrBadRequest, "The passphrase is not correct.")
		default:
			st.Health, st.Enabled = "ok", true
			writeJSON(w, 200, st)
		}
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/lock", admin(func(w http.ResponseWriter, r *http.Request) {
		st := &h.secrets.status
		if !st.Unlock || !st.Enabled {
			writeError(w, 409, model.ErrConflict, "Only the file store with a typed passphrase can lock.")
			return
		}
		st.Health, st.Enabled = "locked", false
		writeJSON(w, 200, st)
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/export", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.SecretsBackupRequest
		if !decode(w, r, &req) {
			return
		}
		if len(req.Passphrase) < 12 {
			writeError(w, 400, model.ErrBadRequest, "the passphrase needs 12 characters or more")
			return
		}
		h.secrets.pass = req.Passphrase
		b := model.SecretsBackup{Format: "knoll-secrets-backup-1", CreatedAt: time.Now().UTC(), KeyIDs: []string{h.secrets.status.KeyID}, KDF: "argon2id",
			Time: 3, MemoryKiB: 65536, Threads: 4, Salt: []byte("salt"), Nonce: []byte("nonce"), Ciphertext: []byte("sealed")}
		h.secrets.backup = &b
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("POST /api/v1/admin/secrets/import", admin(func(w http.ResponseWriter, r *http.Request) {
		var req model.SecretsImportRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Passphrase != h.secrets.pass || req.Backup.Format != "knoll-secrets-backup-1" {
			writeError(w, 400, model.ErrBadRequest, "the passphrase is wrong or the backup is damaged")
			return
		}
		h.secrets.status.Enabled, h.secrets.status.Health = true, "ok"
		writeJSON(w, 200, h.secrets.status)
	}))
	mux.HandleFunc("GET /api/v1/admin/secrets/audit", admin(func(w http.ResponseWriter, r *http.Request) {
		auditOf(w, r.URL.Query().Get("secret"), h.teamByRef(r.URL.Query().Get("team")))
	}))
}

// useSecret is POST dens/{id}/secrets/use: it checks the request like a
// node behind a relay and answers without the value. h.mu is held.
func (h *Hub) useSecret(w http.ResponseWriter, r *http.Request, b *model.Den) {
	var req model.SecretUseRequest
	if !decode(w, r, &req) {
		return
	}
	h.secrets.init()
	node, _ := h.nodeID(r.PathValue("node"))
	team := ""
	if i := h.nodeIndex(node); i >= 0 {
		team = h.nodes[i].TeamID
	}
	if team == "" {
		writeError(w, 409, model.ErrConflict, "Secrets come from a team on a relay. This den is local.")
		return
	}
	if req.Team != "" {
		if t := h.teamByRef(req.Team); t == nil || t.ID != team {
			writeError(w, 403, model.ErrForbidden, "a den may use only secrets of its own team")
			return
		}
	}
	if b.State != model.StateRunning {
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is not running")
		return
	}
	s := h.secrets.items[team+"/"+req.Secret]
	if s == nil || len(h.actionsOf(req.Secret)) == 0 {
		writeError(w, 404, model.ErrNotFound, "secret "+req.Secret+" not found")
		return
	}
	if !slices.Contains(h.actionsOf(req.Secret), model.ActionUse) {
		writeError(w, 403, model.ErrForbidden, "you may not use secret "+req.Secret)
		return
	}
	value := s.values[len(s.values)-1]
	now := time.Now().UTC()
	after := func(sec int) *time.Time {
		if sec == 0 {
			return nil
		}
		t := now.Add(time.Duration(sec) * time.Second)
		return &t
	}
	res := model.SecretUseResult{Secret: req.Secret, Version: len(s.values), Action: req.Action}
	if s.kinds[len(s.kinds)-1] == model.SecretKindTOTP {
		switch req.Value {
		case "", model.SecretValueOTP:
			otp := fakeOTP(req.Secret, res.Version, totpInfo(string(value)))
			value, res.Value, res.ExpiresAt = []byte(otp.Code), model.SecretValueOTP, &otp.ExpiresAt
		case model.SecretValueSecret:
			res.Value = model.SecretValueSecret
		default:
			writeError(w, 400, model.ErrBadRequest, "value must be otp or secret")
			return
		}
	}
	audit, detail := "", b.Name
	switch req.Action {
	case model.SecretUseClipboard, model.SecretUseType:
		if b.Kind != model.KindDesktop {
			writeError(w, 409, model.ErrConflict, "den "+b.Name+" has no display")
			return
		}
		audit, res.ClearAt = model.AuditUseClipboard, after(req.ClearAfterSec)
		if req.Action == model.SecretUseType {
			audit, res.ClearAt, res.Keys = model.AuditUseType, nil, utf8.RuneCount(value)
		}
	case model.SecretUseFile:
		res.Path = req.Path
		if res.Path == "" {
			res.Path = model.SecretUseFilePrefix + req.Secret
		}
		res.Mode, res.Owner, res.DeleteAt = "0600", "knoll", after(req.DeleteAfterSec)
		audit, detail = model.AuditUseFile, res.Path
	default:
		writeError(w, 400, model.ErrBadRequest, "action must be clipboard, file or type")
		return
	}
	if res.Value != "" {
		if audit == model.AuditUseFile {
			detail = res.Path + " (" + res.Value + ")"
		} else {
			detail = res.Value
		}
	}
	h.secrets.uses = append(h.secrets.uses, req)
	e := model.SecretAuditEntry{ID: int64(len(h.secrets.audit) + 1), At: now, TeamID: team, Secret: req.Secret, Action: audit,
		Version: res.Version, NodeID: node, DenID: b.ID, Detail: detail}
	if c := callerOf(r); c != nil && c.user != nil {
		e.User = &c.user.User
	}
	h.secrets.audit = append(h.secrets.audit, e)
	writeJSON(w, 200, res)
}

// fakeOTP is a fixed code: the fake relay does not compute TOTP.
func fakeOTP(name string, version int, info *model.TOTPInfo) model.SecretOTP {
	out := model.SecretOTP{Name: name, Version: version, Code: "123456", ExpiresIn: 20, Period: model.TOTPDefaultPeriod, Digits: model.TOTPDefaultDigits}
	if info != nil && info.Digits == 8 {
		out.Code, out.Digits = "12345678", 8
	}
	if info != nil && info.Period > 0 {
		out.Period = info.Period
	}
	out.ExpiresAt = time.Now().UTC().Add(20 * time.Second).Truncate(time.Second)
	return out
}
