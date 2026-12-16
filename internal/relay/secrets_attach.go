package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
)

// secretsGrantHeader tells the node the grant of the attached secrets. The
// node sends the grant back when it asks for the values.
const secretsGrantHeader = "X-Knoll-Secrets-Grant"

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// validRefs checks the shape of attached secret refs. It returns a message
// for a 400 answer, or "".
func validRefs(refs []model.SecretRef) string {
	if len(refs) > model.SecretMaxRefs {
		return "a den has at most " + strconv.Itoa(model.SecretMaxRefs) + " secrets"
	}
	envs, files := map[string]bool{}, map[string]bool{}
	for _, ref := range refs {
		switch {
		case !authz.ValidSecretName(ref.Secret):
			return "secret " + strconv.Quote(ref.Secret) + ": not a valid secret name"
		case ref.Version < 0:
			return "secret " + ref.Secret + ": version must not be negative"
		case (ref.Env == "") == (ref.File == ""):
			return "secret " + ref.Secret + ": set exactly one of env and file"
		case ref.Env != "" && !envNameRE.MatchString(ref.Env):
			return "env " + strconv.Quote(ref.Env) + ": use A-Z, a-z, 0-9 and _, not a digit first, at most 128 characters"
		case ref.Env != "" && strings.HasPrefix(strings.ToUpper(ref.Env), "KNOLL_"):
			return "env " + ref.Env + ": names that start with KNOLL_ belong to Knoll"
		case ref.File != "" && !authz.ValidSecretName(ref.File):
			return "file " + strconv.Quote(ref.File) + ": 1 to 64 characters of A-Z, a-z, 0-9, _, . and -"
		case ref.Env != "" && envs[ref.Env]:
			return "env " + ref.Env + " is given more than once"
		case ref.File != "" && files[ref.File]:
			return "file " + ref.File + " is given more than once"
		}
		envs[ref.Env], files[ref.File] = ref.Env != "", ref.File != ""
	}
	return ""
}

// attachment is a create or a PUT secrets call with secrets on its way to
// the node. apply runs after a 2xx answer, finish after the call.
type attachment struct {
	rl      *Relay
	tc      *teamCaller
	nodeID  string
	from    string
	grant   grantRow
	refs    []model.SecretRef
	old     []model.SecretRef // PUT: the refs before
	isNew   bool              // the grant row was made for this call
	put     bool
	applied bool
}

// prepareAttach reads the body of a den create or a PUT secrets call,
// checks the refs and stores the grant. It returns nil for other calls and
// for a create without secrets.
func (rl *Relay) prepareAttach(w http.ResponseWriter, r *http.Request, acc access, n nodeRow, l *link, route authz.Route, path string, creating bool) (*attachment, bool) {
	put := r.Method == http.MethodPut && route.Kind == authz.KindDen && path == "/api/v1/dens/"+route.DenID+"/secrets"
	if !creating && !put {
		return nil, true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "cannot read the request body")
		return nil, false
	}
	if len(body) > 1<<20 {
		writeError(w, http.StatusRequestEntityTooLarge, model.ErrBadRequest, "the request body is too large")
		return nil, false
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	var refs []model.SecretRef
	if creating {
		var req model.CreateDenRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
			return nil, false
		}
		if len(req.Secrets) == 0 {
			return nil, true
		}
		refs = req.Secrets
	} else {
		var req model.DenSecretsRequest
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body")
			return nil, false
		}
		refs = req.Secrets
	}
	tc := acc.tc
	if rl.secretsOff(w, r, tc.user.ID) || !nodeHasSecrets(w, l) {
		return nil, false
	}
	if msg := validRefs(refs); msg != "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return nil, false
	}
	ctx := r.Context()
	for _, ref := range refs {
		s, err := rl.store.secretByName(ctx, tc.Team.ID, ref.Secret)
		allowed := []string{}
		if err == nil {
			allowed = acc.allowed(secretResource(s.Name, s.Tags))
		}
		if errors.Is(err, errNotFound) || err == nil && len(allowed) == 0 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "secret "+ref.Secret+": no such secret in the team")
			return nil, false
		}
		if err != nil {
			rl.internal(w, err)
			return nil, false
		}
		if !slices.Contains(allowed, model.ActionUse) {
			writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not use secret "+ref.Secret)
			return nil, false
		}
		if ref.Version > 0 {
			if _, err := rl.store.version(ctx, s.ID, ref.Version); errors.Is(err, errNotFound) {
				writeError(w, http.StatusBadRequest, model.ErrBadRequest, "secret "+ref.Secret+" has no version "+strconv.Itoa(ref.Version))
				return nil, false
			} else if err != nil {
				rl.internal(w, err)
				return nil, false
			}
		}
	}
	a := &attachment{rl: rl, tc: tc, nodeID: n.NodeID, from: clientIP(r), refs: refs, put: put}
	if put {
		g, err := rl.store.grantOfDen(ctx, tc.Team.ID, n.NodeID, route.DenID)
		switch {
		case err == nil:
			a.grant, a.old = g, g.Refs
			return a, true
		case !errors.Is(err, errNotFound):
			rl.internal(w, err)
			return nil, false
		}
	}
	a.grant = grantRow{ID: randomHex(16), TeamID: tc.Team.ID, NodeID: n.NodeID, DenID: route.DenID, Refs: refs, AttachedBy: tc.user.ID}
	if err := rl.store.insertGrant(ctx, a.grant); err != nil {
		rl.internal(w, err)
		return nil, false
	}
	a.isNew = true
	return a, true
}

// nodeHasSecrets answers 409 unless the node has the secrets feature.
func nodeHasSecrets(w http.ResponseWriter, l *link) bool {
	info, _ := l.snapshot()
	if info == nil {
		writeError(w, http.StatusConflict, model.ErrConflict, "The node did not report its version yet. Try again in a few seconds.")
		return false
	}
	if slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.NodeFeatureSince), model.FeatureSecrets) {
		return true
	}
	v := info.Version
	if v == "" {
		v = "an old version"
	}
	writeError(w, http.StatusConflict, model.ErrConflict, "This node runs Knoll "+v+". Secrets need Knoll 0.2.4 on the node.")
	return false
}

// createdID reads the id of a den from a create answer.
func createdID(body []byte) string {
	var b struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &b)
	return b.ID
}

// apply stores the result of a 2xx answer: the den of a create, or the
// new refs of a PUT. denID is set for a create.
func (a *attachment) apply(ctx context.Context, denID string) error {
	rl, g := a.rl, a.grant
	switch {
	case !a.put:
		if denID == "" {
			return errors.New("the node answered a create without a den id")
		}
		g.DenID = denID
		if err := rl.store.bindGrant(ctx, g.ID, denID); err != nil {
			return err
		}
	case len(a.refs) == 0:
		if err := rl.store.deleteGrant(ctx, g.ID); err != nil {
			return err
		}
	default:
		if err := rl.store.setGrantRefs(ctx, g.ID, a.refs, a.tc.user.ID); err != nil {
			return err
		}
	}
	a.applied = true
	row := func(name, detail string) auditRow {
		return auditRow{TeamID: g.TeamID, Secret: name, Action: model.AuditAttach, UserID: a.tc.user.ID, UserEmail: a.tc.user.Email,
			NodeID: a.nodeID, DenID: g.DenID, From: a.from, Detail: detail}
	}
	for _, ref := range a.refs {
		rl.audit(ctx, row(ref.Secret, "attached"))
	}
	for _, ref := range a.old {
		if !slices.ContainsFunc(a.refs, func(n model.SecretRef) bool { return n.Secret == ref.Secret }) {
			rl.audit(ctx, row(ref.Secret, "detached"))
		}
	}
	return nil
}

// finish drops a grant row made for a call that did not apply.
func (a *attachment) finish(ctx context.Context) {
	if a.applied || !a.isNew {
		return
	}
	if err := a.rl.store.deleteGrant(context.WithoutCancel(ctx), a.grant.ID); err != nil {
		a.rl.log.Warn("drop an unused secrets grant", "node", a.nodeID, "err", err)
	}
}

// resolveError is a refused resolve, with the answer of the HTTP endpoint.
type resolveError struct {
	status int
	code   string
	msg    string
}

func (e *resolveError) Error() string     { return e.msg }
func (e *resolveError) HTTPStatus() int   { return e.status }
func (e *resolveError) ErrorCode() string { return e.code }

// resolve opens the values of a grant for a den start on node nodeID of
// teamID. The caller zeroes the values after use.
func (rl *Relay) resolve(ctx context.Context, teamID, nodeID string, req model.SecretResolveRequest, from string) (model.SecretResolveResponse, error) {
	var out model.SecretResolveResponse
	if !rl.secrets.Enabled() {
		return out, &resolveError{http.StatusServiceUnavailable, model.ErrUnavailable, "Secrets are off on this relay."}
	}
	g, err := rl.store.grant(ctx, req.Grant)
	if errors.Is(err, errNotFound) {
		return out, &resolveError{http.StatusNotFound, model.ErrNotFound, "The relay does not know this secrets grant. Attach the secrets again."}
	}
	if err != nil {
		return out, err
	}
	if g.TeamID != teamID || g.NodeID != nodeID {
		return out, &resolveError{http.StatusForbidden, model.ErrForbidden, "This secrets grant belongs to another node."}
	}
	switch {
	case g.DenID != "" && req.DenID != g.DenID:
		return out, &resolveError{http.StatusForbidden, model.ErrForbidden, "This secrets grant belongs to another den."}
	case g.DenID == "" && req.DenID != "":
		if err := rl.store.bindGrant(ctx, g.ID, req.DenID); err != nil {
			return out, err
		}
		g.DenID = req.DenID
	}
	team, err := rl.store.team(ctx, teamID)
	if err != nil {
		return out, err
	}
	rules, err := rl.store.rules(ctx, teamID)
	if err != nil {
		return out, err
	}
	m, err := rl.store.memberOf(ctx, g.AttachedBy, teamID)
	member := err == nil
	if err != nil && !errors.Is(err, errNotFound) {
		return out, err
	}
	users, err := rl.store.usersByID(ctx, []string{g.AttachedBy})
	if err != nil {
		return out, err
	}
	email := users[g.AttachedBy].Email
	if email == "" {
		email = "a former user"
	}
	audit := func(name, action string, version int, detail string) {
		rl.audit(ctx, auditRow{TeamID: teamID, Secret: name, Action: action, Version: version, UserID: g.AttachedBy, UserEmail: email,
			NodeID: nodeID, DenID: g.DenID, From: from, Detail: detail})
	}
	wipe := func() {
		for _, s := range out.Secrets {
			secrets.Zero(s.Value)
		}
		out.Secrets = nil
	}
	deny := func(name string, status int, code, msg string) (model.SecretResolveResponse, error) {
		wipe()
		audit(name, model.AuditUseDenied, 0, msg)
		return out, &resolveError{status, code, msg}
	}
	type opened struct {
		s       secretRow
		version int
	}
	used := make([]opened, 0, len(g.Refs))
	for _, ref := range g.Refs {
		s, err := rl.store.secretByName(ctx, teamID, ref.Secret)
		if errors.Is(err, errNotFound) {
			return deny(ref.Secret, http.StatusConflict, model.ErrConflict, "secret "+ref.Secret+" was deleted")
		}
		if err != nil {
			wipe()
			return out, err
		}
		in := authz.Input{Settings: team.Settings, Rules: rules, Resource: secretResource(s.Name, s.Tags), Action: model.ActionUse,
			Subject: authz.Subject{UserID: g.AttachedBy, Role: m.Role, Groups: m.Groups}}
		if !member || !authz.Decide(in) {
			return deny(ref.Secret, http.StatusForbidden, model.ErrForbidden,
				"secret "+ref.Secret+": "+email+", who attached it, may no longer use it. Attach it again as a user who may.")
		}
		version := ref.Version
		if version == 0 {
			version = s.Version
		}
		v, err := rl.store.version(ctx, s.ID, version)
		if errors.Is(err, errNotFound) {
			return deny(ref.Secret, http.StatusConflict, model.ErrConflict, "secret "+ref.Secret+": version "+strconv.Itoa(version)+" is no longer kept")
		}
		if err != nil {
			wipe()
			return out, err
		}
		if ref.Env != "" && v.Binary {
			return deny(ref.Secret, http.StatusConflict, model.ErrConflict, "secret "+ref.Secret+" is not text. Attach it as a file, not as env "+ref.Env+".")
		}
		pt, err := rl.openVersion(teamID, s.ID, v)
		if err != nil {
			wipe()
			rl.log.Error("open a secret for a den start", "secret", s.Name, "version", version, "err", err)
			return out, &resolveError{http.StatusInternalServerError, model.ErrInternal, "secret " + ref.Secret + " does not open with the master key of the relay"}
		}
		out.Secrets = append(out.Secrets, model.ResolvedSecret{Ref: ref, Version: version, Value: pt})
		used = append(used, opened{s, version})
	}
	for _, u := range used {
		audit(u.s.Name, model.AuditUse, u.version, "")
	}
	if out.Secrets == nil {
		out.Secrets = []model.ResolvedSecret{}
	}
	return out, nil
}

// nodeCaller authenticates a call with the node token of the {id} node.
func (rl *Relay) nodeCaller(w http.ResponseWriter, r *http.Request) (nodeRow, bool) {
	tok := requestToken(r)
	if tok == "" || strings.HasPrefix(tok, prefixSession) || strings.HasPrefix(tok, prefixAPI) {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "node token required")
		return nodeRow{}, false
	}
	row, err := rl.store.nodeByToken(r.Context(), tok)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusUnauthorized, model.ErrUnauthorized, "node token is invalid")
		return nodeRow{}, false
	}
	if err != nil {
		rl.internal(w, err)
		return nodeRow{}, false
	}
	if row.NodeID != r.PathValue("id") {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "this node token belongs to another node")
		return nodeRow{}, false
	}
	return row, true
}

// handleSecretsResolve is POST /api/v1/nodes/{id}/secrets/resolve with the
// node token of that registration.
func (rl *Relay) handleSecretsResolve(w http.ResponseWriter, r *http.Request) {
	row, ok := rl.nodeCaller(w, r)
	if !ok {
		return
	}
	var req model.SecretResolveRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := rl.resolve(r.Context(), row.TeamID, row.NodeID, req, clientIP(r))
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
	for _, s := range out.Secrets {
		secrets.Zero(s.Value)
	}
}

// ResolveLocal is the resolve of the host's own node, which joins its team
// in process. The caller zeroes the values after use.
func (rl *Relay) ResolveLocal(ctx context.Context, nodeID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error) {
	rl.mu.Lock()
	key := rl.localKey
	rl.mu.Unlock()
	if key == nil || key.node != nodeID {
		return model.SecretResolveResponse{}, errors.New("this node is not in a team on the relay of this host")
	}
	return rl.resolve(ctx, key.team, key.node, req, "local")
}
