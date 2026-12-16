package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
	"github.com/mburakdonmez/knoll/internal/totp"
)

func secretResource(name string, tags []string) authz.Resource {
	return authz.Resource{Kind: authz.KindSecret, SecretName: name, SecretTags: tags}
}

// secretLock serializes the version changes of a team's secrets.
func (rl *Relay) secretLock(teamID string) func() {
	mu := rl.teamLock("secrets:" + teamID)
	mu.Lock()
	return mu.Unlock
}

// decodeValue reads a request value. Messages never contain the value.
func decodeValue(value, encoding string) ([]byte, string) {
	var b []byte
	switch encoding {
	case "", model.EncodingText:
		b = []byte(value)
	case model.EncodingBase64:
		var err error
		if b, err = base64.StdEncoding.DecodeString(value); err != nil {
			return nil, "value: the value is not valid base64"
		}
	default:
		return nil, "encoding must be text or base64"
	}
	if len(b) > model.SecretMaxValue {
		secrets.Zero(b)
		return nil, "value: a value has at most " + strconv.Itoa(model.SecretMaxValue) + " bytes"
	}
	return b, ""
}

// isBinary reports whether a value is not text: not UTF-8, or with a NUL.
func isBinary(b []byte) bool { return !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 }

func validDescription(d string) bool {
	return utf8.RuneCountInString(d) <= model.SecretMaxDesc && !strings.ContainsRune(d, 0)
}

// sealVersion seals pt as version of the secret, of kind (plain or totp)
// with the public part info of a TOTP seed.
func (rl *Relay) sealVersion(teamID, secretID string, version int, pt []byte, kind string, info *model.TOTPInfo) (newVersion, error) {
	s, err := rl.secrets.Seal(secrets.Binding{TeamID: teamID, SecretID: secretID, Version: version}, pt)
	return newVersion{Sealed: s, Size: len(pt), Binary: isBinary(pt), Kind: kind, TOTP: info}, err
}

// secretValue is a checked value of a create or a new version.
type secretValue struct {
	pt   []byte
	kind string
	totp *model.TOTPInfo
}

func (v secretValue) zero() { secrets.Zero(v.pt) }

// prepareValue checks a value of kind (empty: plain); a totp value becomes its normalized otpauth URI.
// It returns a 400 message, or "". Messages never contain the value.
func prepareValue(kind string, value []byte) (secretValue, string) {
	switch kind {
	case "", model.SecretKindPlain:
		return secretValue{pt: value, kind: model.SecretKindPlain}, ""
	case model.SecretKindTOTP:
	default:
		return secretValue{}, "kind must be plain or totp"
	}
	if isBinary(value) {
		return secretValue{}, "value: a TOTP secret is text: an otpauth://totp/ URI or a base32 seed"
	}
	k, err := totp.Parse(string(value))
	defer k.Zero()
	if err != nil {
		return secretValue{}, "value: " + err.Error()
	}
	info := k.Info()
	return secretValue{pt: []byte(k.URI()), kind: model.SecretKindTOTP, totp: &info}, ""
}

// kindDetail is the audit detail of a new version of kind after a version
// of kind old: totp, plain after totp, else "".
func kindDetail(old, kind string) string {
	if kind == model.SecretKindTOTP || old == model.SecretKindTOTP && kind != old {
		return kind
	}
	return ""
}

func (rl *Relay) openVersion(teamID, secretID string, v versionRow) ([]byte, error) {
	return rl.secrets.Open(secrets.Binding{TeamID: teamID, SecretID: secretID, Version: v.Version}, v.Sealed)
}

// audit writes one secret audit entry. A failure is logged, the request goes on.
func (rl *Relay) audit(ctx context.Context, a auditRow) {
	if err := rl.store.addAudit(ctx, a); err != nil {
		rl.log.Error("write the secret audit", "action", a.Action, "secret", a.Secret, "err", err)
	}
}

func callerAudit(r *http.Request, tc *teamCaller, s secretRow, action string) auditRow {
	return auditRow{TeamID: tc.Team.ID, SecretID: s.ID, Secret: s.Name, Action: action,
		UserID: tc.user.ID, UserEmail: tc.user.Email, From: clientIP(r)}
}

// auditRule writes rule_add, rule_change or rule_remove for a rule on secrets.
func (rl *Relay) auditRule(ctx context.Context, tc *teamCaller, action string, rule model.Rule) {
	if !isSecretRule(rule) {
		return
	}
	name := rule.Resource
	if n, ok := strings.CutPrefix(rule.Resource, "secret:"); ok && n != "*" {
		name = n
	}
	rl.audit(ctx, auditRow{TeamID: tc.Team.ID, Secret: name, Action: action, UserID: tc.user.ID, UserEmail: tc.user.Email,
		Detail: fmt.Sprintf("%s: %s %s (rule %s)", rule.Subject, rule.Effect, strings.Join(rule.Actions, ", "), rule.ID)})
}

func isSecretRule(rule model.Rule) bool {
	kind, err := authz.ResourceKind(rule.Resource)
	return err == nil && kind == authz.KindSecret
}

// usableBy counts the members who may use res.
func usableBy(settings model.TeamSettings, rules []model.Rule, members []model.Member, res authz.Resource) int {
	n := 0
	for _, m := range members {
		if authz.Decide(authz.Input{Settings: settings, Rules: rules, Resource: res, Action: model.ActionUse,
			Subject: authz.Subject{UserID: m.User.ID, Role: m.Role, Groups: m.Groups}}) {
			n++
		}
	}
	return n
}

func (rl *Relay) secretView(s secretRow, acc access, members []model.Member, users map[string]model.User) model.Secret {
	res := secretResource(s.Name, s.Tags)
	out := model.Secret{
		ID: s.ID, Name: s.Name, Description: s.Description, Tags: s.Tags, Version: s.Version, Versions: s.Versions,
		Size: s.Size, Binary: s.Binary, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		Allowed: acc.allowed(res), UsableBy: usableBy(acc.tc.Team.Settings, acc.rules, members, res),
		Kind: s.Kind, TOTP: s.TOTP,
	}
	if !s.ExpiresAt.IsZero() {
		t := s.ExpiresAt
		out.ExpiresAt = &t
	}
	if u, ok := users[s.CreatedBy]; ok {
		out.CreatedBy = &u
	}
	if u, ok := users[s.UpdatedBy]; ok {
		out.UpdatedBy = &u
	}
	return out
}

// writeSecret answers one secret, loaded again by name.
func (rl *Relay) writeSecret(w http.ResponseWriter, r *http.Request, tc *teamCaller, name string, status int) {
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return
	}
	s, err := rl.store.secretByName(ctx, tc.Team.ID, name)
	if err != nil {
		rl.fail(w, err, "no such secret")
		return
	}
	members, err := rl.store.members(ctx, tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	users, err := rl.store.usersByID(ctx, []string{s.CreatedBy, s.UpdatedBy})
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, status, rl.secretView(s, acc, members, users))
}

// secretCall is a request on one secret the caller may see.
type secretCall struct {
	acc     access
	s       secretRow
	allowed []string
}

func (sc secretCall) can(action string) bool { return slices.Contains(sc.allowed, action) }

// loadSecret loads {name} of the team. A secret without any action for the
// caller answers 404, one without action answers 403.
func (rl *Relay) loadSecret(w http.ResponseWriter, r *http.Request, tc *teamCaller, action string) (secretCall, bool) {
	if rl.secretsOff(w, r, tc.user.ID) {
		return secretCall{}, false
	}
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return secretCall{}, false
	}
	s, err := rl.store.secretByName(ctx, tc.Team.ID, r.PathValue("name"))
	sc := secretCall{acc: acc, s: s}
	if err == nil {
		if sc.allowed = acc.allowed(secretResource(s.Name, s.Tags)); len(sc.allowed) == 0 {
			err = errNotFound
		}
	}
	if err != nil {
		rl.fail(w, err, "no such secret")
		return secretCall{}, false
	}
	if action != "" && !sc.can(action) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not "+action+" this secret")
		return secretCall{}, false
	}
	return sc, true
}

func (rl *Relay) handleSecrets(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if rl.secretsOff(w, r, tc.user.ID) {
		return
	}
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return
	}
	rows, err := rl.store.secrets(ctx, tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	members, err := rl.store.members(ctx, tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	var ids []string
	for _, s := range rows {
		ids = append(ids, s.CreatedBy, s.UpdatedBy)
	}
	users, err := rl.store.usersByID(ctx, ids)
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.Secret{}
	for _, s := range rows {
		if v := rl.secretView(s, acc, members, users); len(v.Allowed) > 0 {
			out = append(out, v)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// checkExpiry answers 400 unless t is in the future.
func (rl *Relay) checkExpiry(w http.ResponseWriter, t *time.Time) bool {
	if t != nil && !t.After(rl.cfg.Now()) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "expires_at must be in the future")
		return false
	}
	return true
}

func (rl *Relay) handleSecretCreate(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if rl.secretsOff(w, r, tc.user.ID) {
		return
	}
	var req model.SecretCreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !authz.ValidSecretName(req.Name) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "name: 1 to 64 characters of A-Z, a-z, 0-9, _, . and -")
		return
	}
	if !validDescription(req.Description) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "description: at most 500 characters, no NUL")
		return
	}
	tags, msg := cleanTags(req.Tags)
	if msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	if !rl.checkExpiry(w, req.ExpiresAt) {
		return
	}
	value, msg := decodeValue(req.Value, req.Encoding)
	if msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	defer secrets.Zero(value)
	sv, msg := prepareValue(req.Kind, value)
	if msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	defer sv.zero()
	ctx := r.Context()
	acc, err := rl.accessFor(ctx, tc)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if !acc.can(secretResource(req.Name, tags), model.ActionWrite) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not write this secret")
		return
	}
	now := rl.cfg.Now().UTC().Truncate(time.Millisecond)
	s := secretRow{ID: randomHex(8), TeamID: tc.Team.ID, Name: req.Name, Description: req.Description, Tags: tags, Version: 1,
		CreatedBy: tc.user.ID, CreatedAt: now, UpdatedBy: tc.user.ID, UpdatedAt: now}
	if req.ExpiresAt != nil {
		s.ExpiresAt = req.ExpiresAt.UTC()
	}
	v, err := rl.sealVersion(s.TeamID, s.ID, 1, sv.pt, sv.kind, sv.totp)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if err := rl.store.createSecret(ctx, s, v); err != nil {
		if errors.Is(err, errSecretTaken) {
			writeError(w, http.StatusConflict, model.ErrConflict, err.Error())
			return
		}
		rl.internal(w, err)
		return
	}
	a := callerAudit(r, tc, s, model.AuditCreate)
	a.Version, a.Detail = 1, kindDetail("", sv.kind)
	rl.audit(ctx, a)
	rl.writeSecret(w, r, tc, s.Name, http.StatusCreated)
}

func (rl *Relay) handleSecretGet(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if sc, ok := rl.loadSecret(w, r, tc, ""); ok {
		rl.writeSecret(w, r, tc, sc.s.Name, http.StatusOK)
	}
}

func (rl *Relay) handleSecretPatch(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionWrite)
	if !ok {
		return
	}
	var req model.SecretUpdateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	s := sc.s
	var changed []string
	if req.Description != nil {
		if !validDescription(*req.Description) {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "description: at most 500 characters, no NUL")
			return
		}
		if *req.Description != s.Description {
			s.Description = *req.Description
			changed = append(changed, "description")
		}
	}
	if req.Tags != nil {
		tags, msg := cleanTags(*req.Tags)
		if msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		if !sc.acc.can(secretResource(s.Name, tags), model.ActionWrite) {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not write a secret with these tags")
			return
		}
		if !slices.Equal(tags, s.Tags) {
			s.Tags = tags
			changed = append(changed, "tags")
		}
	}
	if !rl.checkExpiry(w, req.ExpiresAt) {
		return
	}
	switch {
	case req.ClearExpiry && !s.ExpiresAt.IsZero():
		s.ExpiresAt = time.Time{}
		changed = append(changed, "expiry")
	case req.ExpiresAt != nil && !req.ExpiresAt.Equal(s.ExpiresAt):
		s.ExpiresAt = req.ExpiresAt.UTC()
		changed = append(changed, "expiry")
	}
	if req.Kind != "" && req.Value == nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "kind: a new kind needs a new value")
		return
	}
	var sv secretValue
	if req.Value != nil {
		value, msg := decodeValue(*req.Value, req.Encoding)
		if msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		defer secrets.Zero(value)
		kind := req.Kind
		if kind == "" {
			kind = s.Kind
		}
		if sv, msg = prepareValue(kind, value); msg != "" {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
			return
		}
		defer sv.zero()
	}
	ctx := r.Context()
	if len(changed) > 0 {
		if err := rl.store.updateSecretMeta(ctx, s, tc.user.ID); err != nil {
			rl.internal(w, err)
			return
		}
		a := callerAudit(r, tc, s, model.AuditUpdate)
		a.Detail = strings.Join(changed, ", ")
		rl.audit(ctx, a)
	}
	if req.Value != nil {
		version, err := rl.addVersion(ctx, s, sv, tc.user.ID)
		if err != nil {
			rl.fail(w, err, "no such secret")
			return
		}
		a := callerAudit(r, tc, s, model.AuditVersion)
		a.Version, a.Detail = version, kindDetail(s.Kind, sv.kind)
		rl.audit(ctx, a)
	}
	rl.writeSecret(w, r, tc, s.Name, http.StatusOK)
}

// addVersion seals sv as the next version of s and returns its number.
func (rl *Relay) addVersion(ctx context.Context, s secretRow, sv secretValue, by string) (int, error) {
	unlock := rl.secretLock(s.TeamID)
	defer unlock()
	cur, err := rl.store.secretByName(ctx, s.TeamID, s.Name)
	if err != nil {
		return 0, err
	}
	if cur.ID != s.ID {
		return 0, errNotFound
	}
	version := cur.Version + 1
	v, err := rl.sealVersion(s.TeamID, s.ID, version, sv.pt, sv.kind, sv.totp)
	if err != nil {
		return 0, err
	}
	return version, rl.store.addVersion(ctx, s.ID, version, v, by, rl.cfg.SecretVersions)
}

func (rl *Relay) handleSecretDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionDelete)
	if !ok {
		return
	}
	if err := rl.store.deleteSecret(r.Context(), sc.s.ID); err != nil {
		rl.internal(w, err)
		return
	}
	a := callerAudit(r, tc, sc.s, model.AuditDelete)
	a.Version = sc.s.Version
	rl.audit(r.Context(), a)
	w.WriteHeader(http.StatusNoContent)
}

func (rl *Relay) handleSecretReveal(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionRead)
	if !ok {
		return
	}
	var req model.SecretRevealRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	version := req.Version
	if version == 0 {
		version = sc.s.Version
	}
	ctx := r.Context()
	v, err := rl.store.version(ctx, sc.s.ID, version)
	if err != nil {
		rl.fail(w, err, "no such version")
		return
	}
	pt, err := rl.openVersion(tc.Team.ID, sc.s.ID, v)
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := model.SecretValue{Name: sc.s.Name, Version: version, Encoding: model.EncodingText}
	if v.Binary {
		out.Encoding, out.Value = model.EncodingBase64, base64.StdEncoding.EncodeToString(pt)
	} else {
		out.Value = string(pt)
	}
	secrets.Zero(pt)
	a := callerAudit(r, tc, sc.s, model.AuditReveal)
	a.Version = version
	rl.audit(ctx, a)
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleSecretVersions(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, "")
	if !ok {
		return
	}
	ctx := r.Context()
	vs, err := rl.store.versions(ctx, sc.s.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	var ids []string
	for _, v := range vs {
		ids = append(ids, v.CreatedBy)
	}
	users, err := rl.store.usersByID(ctx, ids)
	if err != nil {
		rl.internal(w, err)
		return
	}
	out := []model.SecretVersion{}
	for _, v := range vs {
		sv := model.SecretVersion{Version: v.Version, Size: v.Size, Binary: v.Binary, Current: v.Version == sc.s.Version, CreatedAt: v.CreatedAt, Kind: v.Kind}
		if u, ok := users[v.CreatedBy]; ok {
			sv.CreatedBy = &u
		}
		out = append(out, sv)
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleSecretRestore(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionWrite)
	if !ok {
		return
	}
	from, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || from < 1 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "version must be a positive number")
		return
	}
	ctx := r.Context()
	v, err := rl.store.version(ctx, sc.s.ID, from)
	if err != nil {
		rl.fail(w, err, "no such version")
		return
	}
	pt, err := rl.openVersion(tc.Team.ID, sc.s.ID, v)
	if err != nil {
		rl.internal(w, err)
		return
	}
	version, err := rl.addVersion(ctx, sc.s, secretValue{pt: pt, kind: v.Kind, totp: v.TOTP}, tc.user.ID)
	secrets.Zero(pt)
	if err != nil {
		rl.fail(w, err, "no such secret")
		return
	}
	a := callerAudit(r, tc, sc.s, model.AuditRestore)
	a.Version, a.Detail = version, "from version "+strconv.Itoa(from)
	if d := kindDetail(sc.s.Kind, v.Kind); d != "" {
		a.Detail += ", " + d
	}
	rl.audit(ctx, a)
	rl.writeSecret(w, r, tc, sc.s.Name, http.StatusOK)
}

// secretRules are the rules whose resource matches the secret.
func secretRules(rules []model.Rule, name string, tags []string) []model.Rule {
	out := []model.Rule{}
	for _, rule := range rules {
		kind, val, _ := strings.Cut(rule.Resource, ":")
		if kind == "secret" && (val == "*" || val == name) || kind == "secret-tag" && slices.Contains(tags, val) {
			out = append(out, rule)
		}
	}
	return out
}

func (rl *Relay) handleSecretAccess(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, "")
	if !ok {
		return
	}
	members, err := rl.store.members(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	res := secretResource(sc.s.Name, sc.s.Tags)
	out := model.SecretAccess{
		Rules:    secretRules(sc.acc.rules, sc.s.Name, sc.s.Tags),
		Members:  []model.SecretMemberAccess{},
		Defaults: settingsOrDefault(tc.Team.Settings).MemberSecretActions,
	}
	for _, m := range members {
		groups := m.Groups
		if groups == nil {
			groups = []string{}
		}
		out.Members = append(out.Members, model.SecretMemberAccess{User: m.User, Role: m.Role, Groups: groups,
			Actions: authz.Allowed(authz.Input{Settings: tc.Team.Settings, Rules: sc.acc.rules, Resource: res,
				Subject: authz.Subject{UserID: m.User.ID, Role: m.Role, Groups: m.Groups}})})
	}
	writeJSON(w, http.StatusOK, out)
}

// secretRule checks a rule request on the per-secret endpoints: the
// resource must be secret:<name> (empty means that).
func (rl *Relay) secretRule(w http.ResponseWriter, r *http.Request, tc *teamCaller, name string) (model.RuleRequest, bool) {
	var req model.RuleRequest
	if !decodeJSON(w, r, &req) {
		return req, false
	}
	if req.Resource == "" {
		req.Resource = "secret:" + name
	}
	if req.Resource != "secret:"+name {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "resource must be secret:"+name)
		return req, false
	}
	return req, rl.checkRule(w, r, tc, &req)
}

// ruleOfSecret checks that rule {id} exists and is on secret:<name>.
func (rl *Relay) ruleOfSecret(w http.ResponseWriter, r *http.Request, tc *teamCaller, name string) bool {
	rule, err := rl.store.rule(r.Context(), tc.Team.ID, r.PathValue("id"))
	if err == nil && rule.Resource != "secret:"+name {
		err = errNotFound
	}
	if err != nil {
		rl.fail(w, err, "no such rule on this secret")
		return false
	}
	return true
}

func (rl *Relay) handleSecretRuleCreate(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionManage)
	if !ok {
		return
	}
	if req, ok := rl.secretRule(w, r, tc, sc.s.Name); ok {
		rl.saveRule(w, r, tc, "", req)
	}
}

func (rl *Relay) handleSecretRuleSave(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionManage)
	if !ok || !rl.ruleOfSecret(w, r, tc, sc.s.Name) {
		return
	}
	if req, ok := rl.secretRule(w, r, tc, sc.s.Name); ok {
		rl.saveRule(w, r, tc, r.PathValue("id"), req)
	}
}

func (rl *Relay) handleSecretRuleDelete(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionManage)
	if !ok || !rl.ruleOfSecret(w, r, tc, sc.s.Name) {
		return
	}
	rl.deleteRule(w, r, tc, r.PathValue("id"))
}

func (rl *Relay) handleSecretAudit(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	sc, ok := rl.loadSecret(w, r, tc, model.ActionManage)
	if !ok {
		return
	}
	limit, ok := auditLimit(w, r)
	if !ok {
		return
	}
	out, err := rl.store.auditEntries(r.Context(), auditFilter{TeamID: tc.Team.ID, Secret: sc.s.Name, Limit: limit})
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (rl *Relay) handleTeamSecretsAudit(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if rl.secretsOff(w, r, tc.user.ID) {
		return
	}
	limit, ok := auditLimit(w, r)
	if !ok {
		return
	}
	out, err := rl.store.auditEntries(r.Context(), auditFilter{TeamID: tc.Team.ID, Limit: limit})
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
