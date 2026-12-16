package relay

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
)

// useGrant allows one node to get the value of one secret for one call of
// POST /api/v1/dens/{id}/secrets/use. It lives in memory during that call.
type useGrant struct {
	id, teamID, nodeID, denID string
	userID, email, from       string
	secret, action, path      string
	value                     string // otp or secret: applies to a TOTP secret
	expires                   time.Time
}

var useAudit = map[string]string{
	model.SecretUseClipboard: model.AuditUseClipboard,
	model.SecretUseFile:      model.AuditUseFile,
	model.SecretUseType:      model.AuditUseType,
}

// useGrantPath is the file path that a grant allows: the cleaned request
// path, or "" for the default path of the secret.
func useGrantPath(action, p string) string {
	if action != model.SecretUseFile || p == "" {
		return ""
	}
	return path.Clean(p)
}

// useFileAllowed reports whether the node may write the file p for g. The
// default is the memory file system of the den when it has one, else /tmp.
func useFileAllowed(g *useGrant, p string) bool {
	p = path.Clean(p)
	if g.path != "" {
		return p == g.path
	}
	return p == model.SecretUseFilePrefix+g.secret || p == model.SecretsDir+"/"+g.secret
}

// checkUseRequest checks the shape of a secret use. It returns a message
// for a 400 answer, or "".
func checkUseRequest(req model.SecretUseRequest) string {
	delay := func(name string, v int, allowed bool) string {
		switch {
		case v == 0:
			return ""
		case !allowed:
			return name + " is only for the " + map[string]string{"delete_after_sec": "file", "clear_after_sec": "clipboard"}[name] + " action"
		case v < model.SecretUseMinDelay || v > model.SecretUseMaxDelay:
			return name + " must be 0, or 5 to 86400 seconds"
		}
		return ""
	}
	switch {
	case !authz.ValidSecretName(req.Secret):
		return "secret: not a valid secret name"
	case req.Value != "" && req.Value != model.SecretValueOTP && req.Value != model.SecretValueSecret:
		return "value must be otp or secret"
	case useAudit[req.Action] == "":
		return "action must be clipboard, file or type"
	case req.Path != "" && req.Action != model.SecretUseFile:
		return "path is only for the file action"
	case len(req.Path) > model.SecretUseMaxPath:
		return "path is too long"
	case req.Path != "" && !strings.HasPrefix(req.Path, "/"):
		return "path must be absolute"
	case strings.ContainsAny(req.Path, "\x00\n\r"):
		return "path has a control character"
	}
	if msg := delay("delete_after_sec", req.DeleteAfterSec, req.Action == model.SecretUseFile); msg != "" {
		return msg
	}
	return delay("clear_after_sec", req.ClearAfterSec, req.Action == model.SecretUseClipboard)
}

// prepareUse reads the body of a secret use, checks use on the secret and
// stores a one-time grant for the node. The caller drops the grant after the call.
func (rl *Relay) prepareUse(w http.ResponseWriter, r *http.Request, acc access, n nodeRow, l *link, route authz.Route) (*useGrant, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	if err != nil || len(body) > 64<<10 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "cannot read the request body")
		return nil, false
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var req model.SecretUseRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
		return nil, false
	}
	if msg := checkUseRequest(req); msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return nil, false
	}
	tc := acc.tc
	if req.Team != "" && req.Team != tc.Team.ID && req.Team != tc.Team.Slug && req.Team != tc.Team.Name {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "secret "+req.Secret+" is a secret of another team. A den uses only the secrets of its own team.")
		return nil, false
	}
	if rl.secretsOff(w, r, tc.user.ID) || !nodeHasSecretUse(w, l) {
		return nil, false
	}
	ctx := r.Context()
	s, err := rl.store.secretByName(ctx, tc.Team.ID, req.Secret)
	var allowed []string
	if err == nil {
		allowed = acc.allowed(secretResource(s.Name, s.Tags))
	}
	if errors.Is(err, errNotFound) || err == nil && len(allowed) == 0 {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "secret "+req.Secret+": no such secret in the team")
		return nil, false
	}
	if err != nil {
		rl.internal(w, err)
		return nil, false
	}
	if !slices.Contains(allowed, model.ActionUse) {
		rl.audit(ctx, auditRow{TeamID: tc.Team.ID, SecretID: s.ID, Secret: s.Name, Action: model.AuditUseDenied, UserID: tc.user.ID,
			UserEmail: tc.user.Email, NodeID: n.NodeID, DenID: route.DenID, From: clientIP(r), Detail: req.Action + ": no use right"})
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not use secret "+req.Secret)
		return nil, false
	}
	if s.Binary && req.Action != model.SecretUseFile {
		writeError(w, http.StatusConflict, model.ErrConflict, "secret "+req.Secret+" is not text. Write it to a file.")
		return nil, false
	}
	g := &useGrant{id: randomHex(16), teamID: tc.Team.ID, nodeID: n.NodeID, denID: route.DenID,
		userID: tc.user.ID, email: tc.user.Email, from: clientIP(r), secret: s.Name, action: req.Action,
		path: useGrantPath(req.Action, req.Path), value: cmp.Or(req.Value, model.SecretValueOTP),
		expires: rl.cfg.Now().Add(model.SecretUseGrantTTL * time.Second)}
	rl.mu.Lock()
	if rl.useGrants == nil {
		rl.useGrants = map[string]*useGrant{}
	}
	rl.useGrants[g.id] = g
	rl.mu.Unlock()
	return g, true
}

// dropUseGrant forgets a grant after its call.
func (rl *Relay) dropUseGrant(id string) {
	rl.mu.Lock()
	delete(rl.useGrants, id)
	rl.mu.Unlock()
}

// takeUseGrant removes and returns a grant that did not expire.
func (rl *Relay) takeUseGrant(id string) *useGrant {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	g := rl.useGrants[id]
	delete(rl.useGrants, id)
	if g == nil || rl.cfg.Now().After(g.expires) {
		return nil
	}
	return g
}

// nodeHasSecretUse answers 409 unless the node has the secret_use feature.
func nodeHasSecretUse(w http.ResponseWriter, l *link) bool {
	info, _ := l.snapshot()
	if info == nil {
		writeError(w, http.StatusConflict, model.ErrConflict, "The node did not report its version yet. Try again in a few seconds.")
		return false
	}
	if model.HasFeature(info.Version, info.APIFeatures, model.FeatureSecretUse) {
		return true
	}
	v := info.Version
	if v == "" {
		v = "an old version"
	}
	writeError(w, http.StatusConflict, model.ErrConflict, "This node runs Knoll "+v+". Using a secret in a running den needs Knoll 0.2.12 on the node.")
	return false
}

// resolveUse opens the value of a secret use for node nodeID of teamID. The
// grant is good for one call. The caller zeroes the value after use.
func (rl *Relay) resolveUse(ctx context.Context, teamID, nodeID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	var out model.SecretUseResolveResponse
	if !rl.secrets.Enabled() {
		return out, &resolveError{http.StatusServiceUnavailable, model.ErrUnavailable, "Secrets are off on this relay."}
	}
	g := rl.takeUseGrant(req.Grant)
	if g == nil {
		return out, &resolveError{http.StatusNotFound, model.ErrNotFound, "The relay does not know this secret use grant, or it expired. Try again."}
	}
	refuse := func(msg string) (model.SecretUseResolveResponse, error) {
		return out, &resolveError{http.StatusForbidden, model.ErrForbidden, msg}
	}
	switch {
	case g.teamID != teamID || g.nodeID != nodeID:
		return refuse("This secret use grant belongs to another node.")
	case g.denID != req.DenID:
		return refuse("This secret use grant belongs to another den.")
	case g.secret != req.Secret || g.action != req.Action:
		return refuse("This secret use grant is for another secret or action.")
	case g.action == model.SecretUseFile && !useFileAllowed(g, req.Path):
		return refuse("This secret use grant is for another file.")
	}
	team, err := rl.store.team(ctx, teamID)
	if err != nil {
		return out, err
	}
	rules, err := rl.store.rules(ctx, teamID)
	if err != nil {
		return out, err
	}
	audit := func(secretID, action string, version int, detail string) {
		rl.audit(ctx, auditRow{TeamID: teamID, SecretID: secretID, Secret: g.secret, Action: action, Version: version, UserID: g.userID,
			UserEmail: g.email, NodeID: nodeID, DenID: g.denID, From: g.from, Detail: detail})
	}
	s, err := rl.store.secretByName(ctx, teamID, g.secret)
	if errors.Is(err, errNotFound) {
		return out, &resolveError{http.StatusNotFound, model.ErrNotFound, "secret " + g.secret + " was deleted"}
	}
	if err != nil {
		return out, err
	}
	m, err := rl.store.memberOf(ctx, g.userID, teamID)
	if err != nil && !errors.Is(err, errNotFound) {
		return out, err
	}
	in := authz.Input{Settings: team.Settings, Rules: rules, Resource: secretResource(s.Name, s.Tags), Action: model.ActionUse,
		Subject: authz.Subject{UserID: g.userID, Role: m.Role, Groups: m.Groups}}
	if err != nil || !authz.Decide(in) {
		audit(s.ID, model.AuditUseDenied, 0, g.action+": no use right")
		return refuse("you may not use secret " + g.secret)
	}
	v, err := rl.store.version(ctx, s.ID, s.Version)
	if err != nil {
		return out, err
	}
	if v.Binary && g.action != model.SecretUseFile {
		return out, &resolveError{http.StatusConflict, model.ErrConflict, "secret " + g.secret + " is not text. Write it to a file."}
	}
	pt, err := rl.openVersion(teamID, s.ID, v)
	if err != nil {
		rl.log.Error("open a secret for a den", "secret", s.Name, "version", s.Version, "err", err)
		return out, &resolveError{http.StatusInternalServerError, model.ErrInternal, "secret " + g.secret + " does not open with the master key of the relay"}
	}
	out = model.SecretUseResolveResponse{Secret: s.Name, Version: s.Version, Binary: v.Binary, Value: pt}
	var detail []string
	if g.action == model.SecretUseFile {
		detail = append(detail, path.Clean(req.Path))
	}
	if v.Kind == model.SecretKindTOTP {
		out.Kind = g.value
		if g.value == model.SecretValueOTP {
			code, err := rl.makeOTP(ctx, pt)
			secrets.Zero(pt)
			if err != nil {
				return model.SecretUseResolveResponse{}, err
			}
			out.Value, out.ExpiresIn = []byte(code.code), code.expiresIn
		}
		detail = append(detail, g.value)
	}
	audit(s.ID, useAudit[g.action], s.Version, strings.Join(detail, ", "))
	return out, nil
}

// handleSecretUse is POST /api/v1/nodes/{id}/secrets/use with the node token
// of that registration.
func (rl *Relay) handleSecretUse(w http.ResponseWriter, r *http.Request) {
	row, ok := rl.nodeCaller(w, r)
	if !ok {
		return
	}
	var req model.SecretUseResolveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := rl.resolveUse(r.Context(), row.TeamID, row.NodeID, req)
	var re *resolveError
	if errors.As(err, &re) {
		writeError(w, re.status, re.code, re.msg)
		return
	}
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
	secrets.Zero(out.Value)
}

// UseLocal is the secret use of the host's own node. The caller zeroes the value.
func (rl *Relay) UseLocal(ctx context.Context, nodeID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error) {
	rl.mu.Lock()
	key := rl.localKey
	rl.mu.Unlock()
	if key == nil || key.node != nodeID {
		return model.SecretUseResolveResponse{}, errors.New("this node is not in a team on the relay of this host")
	}
	return rl.resolveUse(ctx, key.team, key.node, req)
}
