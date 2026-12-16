package relay

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
)

// syncBuffer is a log sink for the whole test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// secretsRelay is a test relay with a captured log. Every value made with
// value() must never show in the log.
type secretsRelay struct {
	*testRelay
	log    *syncBuffer
	values []string
}

func newSecretsRelay(t *testing.T, cfg Config) *secretsRelay {
	t.Helper()
	buf := &syncBuffer{}
	cfg.Logger = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	sr := &secretsRelay{testRelay: newTestRelay(t, cfg), log: buf}
	t.Cleanup(func() {
		out := buf.String()
		for _, v := range sr.values {
			if strings.Contains(out, v) || strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(v))) {
				t.Errorf("the relay log has a secret value %q", v)
			}
		}
	})
	return sr
}

// value makes a test value and remembers it for the log check.
func (sr *secretsRelay) value(name string) string {
	v := fmt.Sprintf("s3cr3t-%s-%d-Zq81", name, len(sr.values))
	sr.values = append(sr.values, v)
	return v
}

func (sr *secretsRelay) create(token, team string, in model.SecretCreateRequest) model.Secret {
	sr.t.Helper()
	var s model.Secret
	if code := sr.call("POST", "/api/v1/teams/"+team+"/secrets", token, in, &s); code != 201 {
		sr.t.Fatalf("create secret %s = %d", in.Name, code)
	}
	return s
}

func (sr *secretsRelay) reveal(token, team, name string, version int) (model.SecretValue, int) {
	sr.t.Helper()
	var v model.SecretValue
	code := sr.call("POST", "/api/v1/teams/"+team+"/secrets/"+name+"/reveal", token, model.SecretRevealRequest{Version: version}, &v)
	return v, code
}

func (sr *secretsRelay) audit(token, team string) []model.SecretAuditEntry {
	sr.t.Helper()
	var out []model.SecretAuditEntry
	if code := sr.call("GET", "/api/v1/teams/"+team+"/secrets-audit", token, nil, &out); code != 200 {
		sr.t.Fatalf("team audit = %d", code)
	}
	return out
}

func hasAudit(es []model.SecretAuditEntry, secret, action string) bool {
	return slices.ContainsFunc(es, func(e model.SecretAuditEntry) bool { return e.Secret == secret && e.Action == action })
}

func countAudit(es []model.SecretAuditEntry, secret, action string) int {
	n := 0
	for _, e := range es {
		if e.Secret == secret && e.Action == action {
			n++
		}
	}
	return n
}

// secretsTeam is a team with every role, a group and secret rules.
type secretsTeam struct {
	*secretsRelay
	team                         model.Team
	owner, mgr, mem, ops, viewer model.Session
	denied                       model.Session // a member with a user deny rule on secret:*
	opsGroup                     string
}

func newSecretsTeam(t *testing.T, cfg Config) *secretsTeam {
	sr := newSecretsRelay(t, cfg)
	st := &secretsTeam{secretsRelay: sr}
	st.owner = sr.signup("owner@example.com")
	st.team = sr.firstTeam(st.owner.Token)
	st.mgr = sr.join(st.owner.Token, st.team.ID, "mgr@example.com", model.RoleManager)
	st.mem = sr.join(st.owner.Token, st.team.ID, "mem@example.com", model.RoleMember)
	st.ops = sr.join(st.owner.Token, st.team.ID, "ops@example.com", model.RoleMember)
	st.viewer = sr.join(st.owner.Token, st.team.ID, "view@example.com", model.RoleViewer)
	st.denied = sr.join(st.owner.Token, st.team.ID, "denied@example.com", model.RoleMember)
	members := []string{st.ops.User.ID}
	var g model.Group
	if code := sr.call("POST", "/api/v1/teams/"+st.team.ID+"/groups", st.owner.Token, model.GroupRequest{Name: "ops", Members: &members}, &g); code != 201 && code != 200 {
		t.Fatalf("group = %d", code)
	}
	st.opsGroup = g.ID
	return st
}

func (st *secretsTeam) path(p string) string { return "/api/v1/teams/" + st.team.ID + p }

func (st *secretsTeam) rule(token string, rq model.RuleRequest) model.Rule {
	st.t.Helper()
	var r model.Rule
	if code := st.call("POST", st.path("/rules"), token, rq, &r); code != 201 {
		st.t.Fatalf("rule %+v = %d", rq, code)
	}
	return r
}

func TestSecretsPermissionMatrix(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	plainVal, prodVal := st.value("plain"), st.value("prod")
	st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: "plain", Value: plainVal})
	st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: "prod-db", Tags: []string{"prod"}, Value: prodVal})
	st.rule(st.owner.Token, model.RuleRequest{Subject: "group:" + st.opsGroup, Resource: "secret:plain", Effect: "allow",
		Actions: []string{"read", "write", "delete", "manage"}})
	st.rule(st.owner.Token, model.RuleRequest{Subject: "user:" + st.denied.User.ID, Resource: "secret:*", Effect: "deny", Actions: []string{"list", "use"}})
	st.rule(st.owner.Token, model.RuleRequest{Subject: "group:" + st.opsGroup, Resource: "secret-tag:prod", Effect: "allow", Actions: []string{"read"}})
	st.rule(st.owner.Token, model.RuleRequest{Subject: "user:" + st.mem.User.ID, Resource: "secret-tag:prod", Effect: "deny", Actions: []string{"use"}})

	all := []string{"delete", "list", "manage", "read", "use", "write"}
	who := []struct {
		name  string
		s     model.Session
		plain []string
		prod  []string
	}{
		{"owner", st.owner, all, all},
		{"manager", st.mgr, all, all},
		{"member", st.mem, []string{"list", "use"}, []string{"list"}},
		{"ops group allow rule", st.ops, all, []string{"list", "read", "use"}},
		{"viewer", st.viewer, nil, nil},
		{"user deny rule", st.denied, nil, nil},
	}
	// expected status of one action for a set of allowed actions
	want := func(allowed []string, action string, ok int) int {
		switch {
		case len(allowed) == 0:
			return 404
		case action == "" || slices.Contains(allowed, action):
			return ok
		}
		return 403
	}
	for _, w := range who {
		t.Run(w.name, func(t *testing.T) {
			var list []model.Secret
			if code := st.call("GET", st.path("/secrets"), w.s.Token, nil, &list); code != 200 {
				t.Fatalf("list = %d", code)
			}
			names := []string{}
			for _, s := range list {
				names = append(names, s.Name)
				exp := w.plain
				if s.Name == "prod-db" {
					exp = w.prod
				}
				if !slices.Equal(s.Allowed, exp) {
					t.Errorf("%s allowed = %v, want %v", s.Name, s.Allowed, exp)
				}
			}
			var wantNames []string
			if len(w.plain) > 0 {
				wantNames = append(wantNames, "plain")
			}
			if len(w.prod) > 0 {
				wantNames = append(wantNames, "prod-db")
			}
			if !slices.Equal(names, append([]string{}, wantNames...)) && !(len(names) == 0 && len(wantNames) == 0) {
				t.Errorf("listed %v, want %v", names, wantNames)
			}
			for _, sec := range []struct {
				name    string
				allowed []string
				val     string
			}{{"plain", w.plain, plainVal}, {"prod-db", w.prod, prodVal}} {
				p := st.path("/secrets/" + sec.name)
				var eb model.ErrorBody
				check := func(what string, got, exp int) {
					t.Helper()
					if got != exp {
						t.Errorf("%s %s = %d, want %d", what, sec.name, got, exp)
					}
				}
				check("get", st.do(req{method: "GET", path: p, token: w.s.Token}, &eb), want(sec.allowed, "", 200))
				check("versions", st.do(req{method: "GET", path: p + "/versions", token: w.s.Token}, &eb), want(sec.allowed, "", 200))
				check("access", st.do(req{method: "GET", path: p + "/access", token: w.s.Token}, &eb), want(sec.allowed, "", 200))
				v, code := st.reveal(w.s.Token, st.team.ID, sec.name, 0)
				check("reveal", code, want(sec.allowed, "read", 200))
				if code == 200 && v.Value != sec.val {
					t.Errorf("reveal %s = wrong value", sec.name)
				}
				desc := "by " + w.name
				check("patch", st.do(req{method: "PATCH", path: p, token: w.s.Token, in: model.SecretUpdateRequest{Description: &desc}}, &eb), want(sec.allowed, "write", 200))
				check("audit", st.do(req{method: "GET", path: p + "/audit", token: w.s.Token}, &eb), want(sec.allowed, "manage", 200))
				check("rule", st.do(req{method: "POST", path: p + "/rules", token: w.s.Token,
					in: model.RuleRequest{Subject: "role:owner", Effect: "allow", Actions: []string{"list"}}}, &eb), want(sec.allowed, "manage", 201))
				if code := st.do(req{method: "DELETE", path: p, token: w.s.Token}, &eb); slices.Contains(sec.allowed, "delete") {
					if code != 204 {
						t.Errorf("delete %s = %d, want 204", sec.name, code)
					}
					// Put it back for the next role.
					st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: sec.name, Tags: tagsOf(sec.name), Value: sec.val})
				} else {
					check("delete", code, want(sec.allowed, "delete", 204))
				}
			}
		})
	}

	// Create needs write on the new name and tags.
	val := st.value("new")
	st.want(403, model.ErrForbidden, req{method: "POST", path: st.path("/secrets"), token: st.mem.Token, in: model.SecretCreateRequest{Name: "x", Value: val}})
	st.want(403, model.ErrForbidden, req{method: "POST", path: st.path("/secrets"), token: st.viewer.Token, in: model.SecretCreateRequest{Name: "x", Value: val}})
	st.want(409, model.ErrConflict, req{method: "POST", path: st.path("/secrets"), token: st.owner.Token, in: model.SecretCreateRequest{Name: "plain", Value: val}})
	// A tag change needs write on the new tags too.
	st.rule(st.owner.Token, model.RuleRequest{Subject: "group:" + st.opsGroup, Resource: "secret-tag:prod", Effect: "deny", Actions: []string{"write"}})
	tags := []string{"prod"}
	st.want(403, model.ErrForbidden, req{method: "PATCH", path: st.path("/secrets/plain"), token: st.ops.Token, in: model.SecretUpdateRequest{Tags: &tags}})
	// Team audit: owners and managers only.
	st.want(403, model.ErrForbidden, req{method: "GET", path: st.path("/secrets-audit"), token: st.mem.Token})
	st.want(200, "", req{method: "GET", path: st.path("/secrets-audit"), token: st.mgr.Token})

	// usable_by counts members with use: owner, manager, member, ops (plain).
	var s model.Secret
	st.call("GET", st.path("/secrets/plain"), st.owner.Token, nil, &s)
	if s.UsableBy != 4 {
		t.Errorf("plain usable_by = %d, want 4", s.UsableBy)
	}
	var acc model.SecretAccess
	if code := st.call("GET", st.path("/secrets/prod-db/access"), st.owner.Token, nil, &acc); code != 200 {
		t.Fatalf("access = %d", code)
	}
	if len(acc.Members) != 6 || !slices.Equal(acc.Defaults, []string{"list", "use"}) {
		t.Errorf("access = %+v", acc)
	}
	for _, r := range acc.Rules {
		if r.Resource != "secret:*" && r.Resource != "secret-tag:prod" && r.Resource != "secret:prod-db" {
			t.Errorf("access rule %s does not match prod-db", r.Resource)
		}
	}
}

func tagsOf(name string) []string {
	if name == "prod-db" {
		return []string{"prod"}
	}
	return nil
}

func TestSecretVersionsRestoreAndAudit(t *testing.T) {
	st := newSecretsTeam(t, Config{SecretVersions: 3})
	o := st.owner.Token
	vals := []string{st.value("v1")}
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "api", Description: "the api key", Value: vals[0]})
	for i := 2; i <= 5; i++ {
		v := st.value(fmt.Sprintf("v%d", i))
		vals = append(vals, v)
		var s model.Secret
		if code := st.call("PATCH", st.path("/secrets/api"), o, model.SecretUpdateRequest{Value: &v}, &s); code != 200 || s.Version != i {
			t.Fatalf("new version = %d %+v", code, s)
		}
	}
	var vs []model.SecretVersion
	st.call("GET", st.path("/secrets/api/versions"), o, nil, &vs)
	if len(vs) != 3 || vs[0].Version != 5 || !vs[0].Current || vs[2].Version != 3 {
		t.Fatalf("versions = %+v", vs)
	}
	if _, code := st.reveal(o, st.team.ID, "api", 1); code != 404 {
		t.Fatalf("pruned version = %d", code)
	}
	if v, code := st.reveal(o, st.team.ID, "api", 3); code != 200 || v.Value != vals[2] || v.Version != 3 {
		t.Fatalf("version 3 = %d", code)
	}
	var s model.Secret
	if code := st.call("POST", st.path("/secrets/api/versions/4/restore"), o, nil, &s); code != 200 || s.Version != 6 || s.Versions != 3 {
		t.Fatalf("restore = %d %+v", code, s)
	}
	if v, _ := st.reveal(o, st.team.ID, "api", 0); v.Value != vals[3] || v.Version != 6 {
		t.Fatal("restored value differs from version 4")
	}

	// Binary values travel as base64.
	bin := []byte{0, 1, 2, 0xff}
	st.values = append(st.values, string(bin))
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "bin", Value: base64.StdEncoding.EncodeToString(bin), Encoding: "base64"})
	if v, _ := st.reveal(o, st.team.ID, "bin", 0); v.Encoding != "base64" || v.Value != base64.StdEncoding.EncodeToString(bin) {
		t.Fatalf("binary reveal = %+v", v)
	}

	// Validation never echoes a value.
	big := strings.Repeat("A", model.SecretMaxValue+1)
	var eb model.ErrorBody
	if code := st.do(req{method: "POST", path: st.path("/secrets"), token: o, in: model.SecretCreateRequest{Name: "big", Value: big}}, &eb); code != 400 || strings.Contains(eb.Error.Message, "AAAA") {
		t.Fatalf("too big = %d %q", code, eb.Error.Message)
	}
	notB64 := st.value("notb64") + "!!"
	if code := st.do(req{method: "POST", path: st.path("/secrets"), token: o, in: model.SecretCreateRequest{Name: "b", Value: notB64, Encoding: "base64"}}, &eb); code != 400 || strings.Contains(eb.Error.Message, notB64) {
		t.Fatalf("bad base64 = %d %q", code, eb.Error.Message)
	}
	past := st.clock.now().Add(-time.Hour)
	st.want(400, model.ErrBadRequest, req{method: "POST", path: st.path("/secrets"), token: o, in: model.SecretCreateRequest{Name: "old", Value: "x", ExpiresAt: &past}})
	st.want(400, model.ErrBadRequest, req{method: "POST", path: st.path("/secrets"), token: o, in: model.SecretCreateRequest{Name: "bad name", Value: "x"}})
	st.want(400, model.ErrBadRequest, req{method: "POST", path: st.path("/secrets"), token: o, in: model.SecretCreateRequest{Name: "t", Value: "x", Tags: []string{"Bad Tag"}}})
	future := st.clock.now().Add(48 * time.Hour)
	if code := st.call("PATCH", st.path("/secrets/api"), o, model.SecretUpdateRequest{ExpiresAt: &future}, &s); code != 200 || s.ExpiresAt == nil {
		t.Fatalf("expiry = %d %+v", code, s)
	}
	s = model.Secret{}
	if code := st.call("PATCH", st.path("/secrets/api"), o, model.SecretUpdateRequest{ClearExpiry: true}, &s); code != 200 || s.ExpiresAt != nil {
		t.Fatalf("clear expiry = %d %+v", code, s)
	}

	// Rules through the per-secret API and the general rules API are audited.
	var r model.Rule
	if code := st.call("POST", st.path("/secrets/api/rules"), o, model.RuleRequest{Subject: "role:member", Effect: "allow", Actions: []string{"read"}}, &r); code != 201 || r.Resource != "secret:api" {
		t.Fatalf("secret rule = %d %+v", code, r)
	}
	st.want(400, model.ErrBadRequest, req{method: "POST", path: st.path("/secrets/api/rules"), token: o,
		in: model.RuleRequest{Subject: "everyone", Resource: "secret:*", Effect: "allow", Actions: []string{"list"}}})
	other := st.rule(o, model.RuleRequest{Subject: "everyone", Resource: "secret:bin", Effect: "allow", Actions: []string{"list"}})
	st.want(404, model.ErrNotFound, req{method: "DELETE", path: st.path("/secrets/api/rules/" + other.ID), token: o})
	r.Actions = []string{"read", "list"}
	st.want(200, "", req{method: "PUT", path: st.path("/secrets/api/rules/" + r.ID), token: o,
		in: model.RuleRequest{Subject: r.Subject, Effect: r.Effect, Actions: r.Actions}})
	st.want(204, "", req{method: "DELETE", path: st.path("/secrets/api/rules/" + r.ID), token: o})
	st.want(204, "", req{method: "DELETE", path: st.path("/rules/" + other.ID), token: o})
	st.rule(o, model.RuleRequest{Subject: "everyone", Resource: "secret-tag:prod", Effect: "deny", Actions: []string{"read"}})
	st.rule(o, model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Effect: "allow", Actions: []string{"view"}})

	st.want(204, "", req{method: "DELETE", path: st.path("/secrets/bin"), token: o})
	es := st.audit(o, st.team.ID)
	for _, c := range []struct {
		secret, action string
		n              int
	}{
		{"api", "create", 1}, {"api", "version", 4}, {"api", "restore", 1}, {"api", "reveal", 2}, {"api", "update", 2},
		{"api", "rule_add", 1}, {"api", "rule_change", 1}, {"api", "rule_remove", 1},
		{"bin", "rule_add", 1}, {"bin", "rule_remove", 1}, {"bin", "delete", 1}, {"secret-tag:prod", "rule_add", 1},
	} {
		if got := countAudit(es, c.secret, c.action); got != c.n {
			t.Errorf("audit %s %s = %d, want %d", c.secret, c.action, got, c.n)
		}
	}
	if hasAudit(es, "nodes:*", "rule_add") {
		t.Error("a node rule is in the secret audit")
	}
	for _, e := range es {
		if e.Action == "restore" && e.Detail != "from version 4" || e.User == nil || e.User.Email != "owner@example.com" {
			t.Errorf("audit entry %+v", e)
		}
	}
	var one []model.SecretAuditEntry
	if code := st.call("GET", st.path("/secrets/api/audit?limit=2"), o, nil, &one); code != 200 || len(one) != 2 || one[0].ID < one[1].ID {
		t.Fatalf("secret audit = %d %+v", code, one)
	}
	var adm []model.SecretAuditEntry
	if code := st.call("GET", "/api/v1/admin/secrets/audit?secret=api&team="+st.team.ID, o, nil, &adm); code != 200 || len(adm) == 0 {
		t.Fatalf("admin audit = %d", code)
	}
	for _, e := range adm {
		if e.Secret != "api" {
			t.Fatalf("admin audit filter: %+v", e)
		}
	}
	st.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/admin/secrets/audit", token: st.mgr.Token})

	// Team settings: member defaults on secrets.
	bad := model.TeamSettings{MemberSecretActions: []string{"view"}}
	st.want(400, model.ErrBadRequest, req{method: "PATCH", path: st.path(""), token: o, in: model.UpdateTeamRequest{Settings: &bad}})
	good := model.TeamSettings{MemberSecretActions: []string{"list"}}
	var team model.Team
	if code := st.call("PATCH", st.path(""), o, model.UpdateTeamRequest{Settings: &good}, &team); code != 200 ||
		!slices.Equal(team.Settings.MemberSecretActions, []string{"list"}) {
		t.Fatalf("settings = %d %+v", code, team.Settings)
	}
	var sec model.Secret
	st.call("GET", st.path("/secrets/api"), st.mem.Token, nil, &sec)
	if !slices.Equal(sec.Allowed, []string{"list"}) {
		t.Fatalf("member allowed with list default = %v", sec.Allowed)
	}

	// Team delete removes secrets and the audit.
	st.want(204, "", req{method: "DELETE", path: st.path(""), token: o})
	var n int
	st.rl.store.db.QueryRow(`SELECT (SELECT COUNT(*) FROM secrets) + (SELECT COUNT(*) FROM secret_versions) + (SELECT COUNT(*) FROM secret_audit)`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d secret rows after the team delete", n)
	}
}

// secretsNode is a fake node with the secrets feature. It records the grant
// header of creates and PUT secrets.
type secretsNode struct {
	*fakeNode
	mu     sync.Mutex
	grants []string
	refs   [][]model.SecretRef
}

func (sn *secretsNode) handler() http.Handler {
	inner := sn.fakeNode.handler()
	mux := http.NewServeMux()
	mux.Handle("/", inner)
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(model.NodeInfo{ID: sn.id, Name: sn.id, OS: "linux", Arch: "amd64", Version: "0.2.4", APIFeatures: model.NodeFeatures(),
			Engines:       []model.NodeEngine{{ID: "builtin", Name: "x", Default: true, Ready: true, Isolations: []string{"runc"}, Kinds: []model.DenKind{model.KindShell}}},
			DefaultEngine: "builtin", Ready: true})
	})
	record := func(r *http.Request, refs []model.SecretRef) {
		sn.mu.Lock()
		sn.grants = append(sn.grants, r.Header.Get(secretsGrantHeader))
		sn.refs = append(sn.refs, refs)
		sn.mu.Unlock()
	}
	mux.HandleFunc("POST /api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var in model.CreateDenRequest
		json.Unmarshal(body, &in)
		record(r, in.Secrets)
		r.Body = io.NopCloser(bytes.NewReader(body))
		inner.ServeHTTP(w, r)
	})
	mux.HandleFunc("PUT /api/v1/dens/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		var in model.DenSecretsRequest
		json.NewDecoder(r.Body).Decode(&in)
		record(r, in.Secrets)
		json.NewEncoder(w).Encode(model.Den{ID: r.PathValue("id"), Secrets: in.Secrets})
	})
	return mux
}

func (sn *secretsNode) last() (string, []model.SecretRef) {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	if len(sn.grants) == 0 {
		return "", nil
	}
	return sn.grants[len(sn.grants)-1], sn.refs[len(sn.refs)-1]
}

func (sn *secretsNode) calls() int {
	sn.mu.Lock()
	defer sn.mu.Unlock()
	return len(sn.grants)
}

// onlineSecretsNode registers and connects a node with the secrets feature
// and returns it with its node token.
func (st *secretsTeam) onlineSecretsNode(id string) (*secretsNode, string) {
	st.t.Helper()
	reg, code := st.register(st.owner.Token, st.team.ID, model.RegisterNodeRequest{NodeID: id, Name: id})
	if code != 200 {
		st.t.Fatalf("register %s = %d", id, code)
	}
	sn := &secretsNode{fakeNode: newFakeNode(id)}
	connectNode(st.t, st.srv.URL, reg.NodeToken, sn.handler())
	st.waitOnline(st.owner.Token, st.team.ID, id, true)
	return sn, reg.NodeToken
}

func (st *secretsTeam) resolve(nodeID, token string, rq model.SecretResolveRequest) (model.SecretResolveResponse, model.ErrorBody, int) {
	st.t.Helper()
	var out model.SecretResolveResponse
	var eb model.ErrorBody
	b, _ := json.Marshal(rq)
	r, _ := http.NewRequest("POST", st.srv.URL+"/api/v1/nodes/"+nodeID+"/secrets/resolve", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		st.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == 200 {
		json.Unmarshal(body, &out)
	} else {
		json.Unmarshal(body, &eb)
	}
	return out, eb, resp.StatusCode
}

func TestSecretAttachAndResolve(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	o := st.owner.Token
	dbVal, fileVal := st.value("db"), st.value("file")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "db", Value: dbVal})
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "cert", Value: fileVal})
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "prod", Tags: []string{"prod"}, Value: st.value("prod")})
	st.rule(o, model.RuleRequest{Subject: "role:member", Resource: "secret-tag:prod", Effect: "deny", Actions: []string{"use"}})
	n1, tok1 := st.onlineSecretsNode("n1")
	_, tok2 := st.onlineSecretsNode("n2")

	createPath := "/api/v1/nodes/n1/api/v1/dens"
	refs := []model.SecretRef{{Secret: "db", Env: "DB_PASSWORD"}, {Secret: "cert", File: "tls.pem", Version: 1}}
	var b model.Den
	if code := st.call("POST", createPath, st.mem.Token, model.CreateDenRequest{Kind: model.KindShell, Secrets: refs}, &b); code != 201 {
		t.Fatalf("create with secrets = %d", code)
	}
	grant, sent := n1.last()
	if grant == "" || len(sent) != 2 {
		t.Fatalf("node got grant %q refs %+v", grant, sent)
	}
	if g, err := st.rl.store.grant(context.Background(), grant); err != nil || g.DenID != b.ID || g.AttachedBy != st.mem.User.ID {
		t.Fatalf("grant row = %+v %v", g, err)
	}

	// Refused attachments never reach the node and leave no grant.
	before := n1.calls()
	for _, c := range []struct {
		refs []model.SecretRef
		code int
	}{
		{[]model.SecretRef{{Secret: "prod", Env: "P"}}, 403},
		{[]model.SecretRef{{Secret: "nope", Env: "P"}}, 400},
		{[]model.SecretRef{{Secret: "db", Env: "KNOLL_TOKEN"}}, 400},
		{[]model.SecretRef{{Secret: "db", Env: "1BAD"}}, 400},
		{[]model.SecretRef{{Secret: "db", Env: "A"}, {Secret: "cert", Env: "A"}}, 400},
		{[]model.SecretRef{{Secret: "db", Env: "A", File: "a"}}, 400},
		{[]model.SecretRef{{Secret: "db", File: "../etc"}}, 400},
		{[]model.SecretRef{{Secret: "db", Env: "A", Version: 9}}, 400},
	} {
		var eb model.ErrorBody
		if code := st.do(req{method: "POST", path: createPath, token: st.mem.Token, in: model.CreateDenRequest{Kind: model.KindShell, Secrets: c.refs}}, &eb); code != c.code {
			t.Errorf("refs %+v = %d %q, want %d", c.refs, code, eb.Error.Message, c.code)
		}
	}
	if n1.calls() != before {
		t.Fatal("a refused attachment reached the node")
	}
	var rows int
	st.rl.store.db.QueryRow(`SELECT COUNT(*) FROM den_secrets`).Scan(&rows)
	if rows != 1 {
		t.Fatalf("%d grant rows, want 1", rows)
	}
	// A client cannot forge the grant header.
	st.want(201, "", req{method: "POST", path: createPath, token: st.mem.Token, hdr: http.Header{secretsGrantHeader: {grant}}, in: model.CreateDenRequest{Kind: model.KindShell}})
	if g, _ := n1.last(); g != "" {
		t.Fatalf("forged grant header reached the node: %q", g)
	}

	// Resolve with the node token.
	res, eb, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant})
	if code != 200 || len(res.Secrets) != 2 || string(res.Secrets[0].Value) != dbVal || string(res.Secrets[1].Value) != fileVal || res.Secrets[1].Version != 1 {
		t.Fatalf("resolve = %d %q", code, eb.Error.Message)
	}
	if _, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: "other", Grant: grant}); code != 403 {
		t.Fatalf("other den = %d", code)
	}
	if _, _, code := st.resolve("n2", tok2, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 403 {
		t.Fatalf("grant of another node = %d", code)
	}
	if _, _, code := st.resolve("n1", tok2, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 403 {
		t.Fatalf("token of another node = %d", code)
	}
	if _, _, code := st.resolve("n1", st.mem.Token, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 401 {
		t.Fatalf("user session = %d", code)
	}
	if _, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: "nope"}); code != 404 {
		t.Fatalf("unknown grant = %d", code)
	}

	// The attaching user loses use: a rule change.
	deny := st.rule(o, model.RuleRequest{Subject: "user:" + st.mem.User.ID, Resource: "secret:db", Effect: "deny", Actions: []string{"use"}})
	_, eb, code = st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant})
	if code != 403 || !strings.Contains(eb.Error.Message, "mem@example.com, who attached it, may no longer use it") {
		t.Fatalf("after deny = %d %q", code, eb.Error.Message)
	}
	st.want(204, "", req{method: "DELETE", path: st.path("/rules/" + deny.ID), token: o})
	if _, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 200 {
		t.Fatalf("after the rule is gone = %d", code)
	}

	// PUT secrets: manage on the den plus use. The member made the den.
	putPath := "/api/v1/nodes/n1/api/v1/dens/" + b.ID + "/secrets"
	st.want(403, model.ErrForbidden, req{method: "PUT", path: putPath, token: st.mem.Token, in: model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "prod", Env: "P"}}}})
	st.want(200, "", req{method: "PUT", path: putPath, token: o, in: model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "prod", File: "prod"}}}})
	if g, sent := n1.last(); g != grant || len(sent) != 1 {
		t.Fatalf("PUT reached the node with grant %q (want the same) refs %+v", g, sent)
	}
	if res, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 200 || len(res.Secrets) != 1 || res.Secrets[0].Ref.Secret != "prod" {
		t.Fatalf("resolve after PUT = %d %+v", code, res)
	}

	// The attaching user leaves the team. ops may manage dens.
	st.rule(o, model.RuleRequest{Subject: "group:" + st.opsGroup, Resource: "dens:*", Effect: "allow", Actions: []string{"manage"}})
	st.want(200, "", req{method: "PUT", path: putPath, token: st.ops.Token, in: model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "db", Env: "DB"}}}})
	st.want(204, "", req{method: "DELETE", path: st.path("/members/" + st.ops.User.ID), token: o})
	if _, eb, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 403 || !strings.Contains(eb.Error.Message, "ops@example.com") {
		t.Fatalf("after the user left = %d %q", code, eb.Error.Message)
	}

	// A deleted secret, then an empty PUT detaches.
	st.want(200, "", req{method: "PUT", path: putPath, token: o, in: model.DenSecretsRequest{Secrets: []model.SecretRef{{Secret: "cert", Env: "CERT"}}}})
	st.want(204, "", req{method: "DELETE", path: st.path("/secrets/cert"), token: o})
	if _, eb, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 409 || eb.Error.Message != "secret cert was deleted" {
		t.Fatalf("deleted secret = %d %q", code, eb.Error.Message)
	}
	st.want(200, "", req{method: "PUT", path: putPath, token: o, in: model.DenSecretsRequest{Secrets: []model.SecretRef{}}})
	if _, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b.ID, Grant: grant}); code != 404 {
		t.Fatalf("after detach = %d", code)
	}

	// A den delete drops its grant.
	var b2 model.Den
	st.call("POST", createPath, o, model.CreateDenRequest{Kind: model.KindShell, Secrets: []model.SecretRef{{Secret: "db", Env: "DB"}}}, &b2)
	g2, _ := n1.last()
	st.want(204, "", req{method: "DELETE", path: "/api/v1/nodes/n1/api/v1/dens/" + b2.ID, token: o})
	if _, _, code := st.resolve("n1", tok1, model.SecretResolveRequest{DenID: b2.ID, Grant: g2}); code != 404 {
		t.Fatalf("grant after den delete = %d", code)
	}

	es := st.audit(o, st.team.ID)
	for _, c := range []struct{ secret, action string }{{"db", "attach"}, {"cert", "attach"}, {"db", "use"}, {"db", "use_denied"}, {"cert", "use_denied"}, {"prod", "use"}} {
		if !hasAudit(es, c.secret, c.action) {
			t.Errorf("no audit %s %s", c.secret, c.action)
		}
	}
	for _, e := range es {
		if e.Action == "use" && (e.NodeID != "n1" || e.DenID == "" || e.From == "") {
			t.Errorf("use audit = %+v", e)
		}
	}

	// The host's own node: no local node here.
	if _, err := st.rl.ResolveLocal(context.Background(), "n1", model.SecretResolveRequest{Grant: grant}); err == nil {
		t.Fatal("ResolveLocal without a local node succeeded")
	}
}

func TestSecretsNeedTheNodeFeature(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: "db", Value: st.value("db")})
	st.onlineNode(st.owner.Token, st.team.ID, "old")
	var eb model.ErrorBody
	code := st.do(req{method: "POST", path: "/api/v1/nodes/old/api/v1/dens", token: st.owner.Token,
		in: model.CreateDenRequest{Kind: model.KindShell, Secrets: []model.SecretRef{{Secret: "db", Env: "DB"}}}}, &eb)
	if code != 409 || !strings.Contains(eb.Error.Message, "Secrets need Knoll 0.2.4 on the node") {
		t.Fatalf("old node = %d %q", code, eb.Error.Message)
	}
	// Without secrets the create works as before.
	st.want(201, "", req{method: "POST", path: "/api/v1/nodes/old/api/v1/dens", token: st.owner.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
}

func TestResolveLocal(t *testing.T) {
	sr := newSecretsRelay(t, Config{})
	owner := sr.signup("owner@example.com")
	team := sr.firstTeam(owner.Token)
	sn := &secretsNode{fakeNode: newFakeNode("host")}
	if err := sr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", Handler: sn.handler()}); err != nil {
		t.Fatal(err)
	}
	sr.waitOnline(owner.Token, team.ID, "host", true)
	val := sr.value("local")
	sr.create(owner.Token, team.ID, model.SecretCreateRequest{Name: "k", Value: val})
	var b model.Den
	if code := sr.call("POST", "/api/v1/nodes/host/api/v1/dens", owner.Token, model.CreateDenRequest{Kind: model.KindShell,
		Secrets: []model.SecretRef{{Secret: "k", File: "k"}}}, &b); code != 201 {
		t.Fatalf("create = %d", code)
	}
	grant, _ := sn.last()
	res, err := sr.rl.ResolveLocal(context.Background(), "host", model.SecretResolveRequest{DenID: b.ID, Grant: grant})
	if err != nil || len(res.Secrets) != 1 || string(res.Secrets[0].Value) != val {
		t.Fatalf("ResolveLocal = %v", err)
	}
	if _, err := sr.rl.ResolveLocal(context.Background(), "other", model.SecretResolveRequest{DenID: b.ID, Grant: grant}); err == nil {
		t.Fatal("ResolveLocal for another node id succeeded")
	}
}

func TestSecretsOperatorAPI(t *testing.T) {
	home := t.TempDir()
	st := newSecretsTeam(t, Config{Home: home})
	o := st.owner.Token
	val := st.value("rot")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "k", Value: val})

	// Relay info: store details for the operator only.
	var info model.RelayInfo
	st.call("GET", "/api/v1/relay/info", "", nil, &info)
	if info.Secrets == nil || !info.Secrets.Enabled || info.Secrets.Store != "" || info.Secrets.Health != "" {
		t.Fatalf("anonymous info = %+v", info.Secrets)
	}
	st.call("GET", "/api/v1/relay/info", st.mgr.Token, nil, &info)
	if info.Secrets.Store != "" {
		t.Fatalf("manager info = %+v", info.Secrets)
	}
	st.call("GET", "/api/v1/relay/info", "ws_bogus", nil, &info)
	st.call("GET", "/api/v1/relay/info", o, nil, &info)
	if info.Secrets.Store != "file:plain" || info.Secrets.Health != "ok" || !strings.HasPrefix(info.Secrets.Detail, "WARNING") {
		t.Fatalf("operator info = %+v", info.Secrets)
	}

	var status model.SecretsStoreStatus
	st.want(403, model.ErrForbidden, req{method: "GET", path: "/api/v1/admin/secrets", token: st.mgr.Token})
	if code := st.call("GET", "/api/v1/admin/secrets", o, nil, &status); code != 200 || status.Secrets != 1 || status.Versions != 1 || status.Keys != 1 {
		t.Fatalf("status = %d %+v", code, status)
	}
	oldKey := status.KeyID

	// Rotate.
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/rotate-key", token: o, in: model.ConfirmRequest{}})
	if code := st.call("POST", "/api/v1/admin/secrets/rotate-key", o, model.ConfirmRequest{Confirm: true}, &status); code != 200 || status.KeyID == oldKey || status.Keys != 1 {
		t.Fatalf("rotate = %d %+v", code, status)
	}
	var keyID string
	st.rl.store.db.QueryRow(`SELECT key_id FROM secret_versions`).Scan(&keyID)
	if keyID != status.KeyID {
		t.Fatalf("version key %s, want %s", keyID, status.KeyID)
	}
	if v, code := st.reveal(o, st.team.ID, "k", 0); code != 200 || v.Value != val {
		t.Fatalf("reveal after rotate = %d", code)
	}

	// Migrate file:plain -> file with a passphrase file.
	pf := filepath.Join(t.TempDir(), "pass")
	os.WriteFile(pf, []byte("correct horse battery staple\n"), 0o600)
	if code := st.call("POST", "/api/v1/admin/secrets/migrate", o, model.SecretsMigrateRequest{To: "file", PassphraseFile: pf}, &status); code != 200 ||
		status.Store != "file" || status.Warning != "" || !status.SettingStored || status.Setting != "file" || status.SettingFlag != "file:plain" {
		t.Fatalf("migrate = %d %+v", code, status)
	}
	raw, _ := os.ReadFile(filepath.Join(home, "relay", "secrets.key"))
	if !bytes.Contains(raw, []byte("knoll-secrets-key-1")) {
		t.Fatalf("the key file is not the passphrase format: %.60s", raw)
	}
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/migrate", token: o, in: model.SecretsMigrateRequest{To: "file"}})
	if code := st.call("POST", "/api/v1/admin/secrets/migrate", o, model.SecretsMigrateRequest{To: "file", PassphraseFile: pf}, &status); code != 200 || status.Store != "file" {
		t.Fatalf("migrate to the same store = %d %+v", code, status)
	}
	if code := st.call("POST", "/api/v1/admin/secrets/migrate", o, model.SecretsMigrateRequest{To: "file:plain"}, &status); code != 200 || status.Store != "file:plain" {
		t.Fatalf("migrate back = %d %+v", code, status)
	}
	if v, code := st.reveal(o, st.team.ID, "k", 0); code != 200 || v.Value != val {
		t.Fatalf("reveal after migrate = %d", code)
	}

	// Export and import.
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/export", token: o, in: model.SecretsBackupRequest{Passphrase: "short"}})
	var backup model.SecretsBackup
	if code := st.call("POST", "/api/v1/admin/secrets/export", o, model.SecretsBackupRequest{Passphrase: "a long backup passphrase"}, &backup); code != 200 || backup.Format == "" {
		t.Fatalf("export = %d", code)
	}
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/import", token: o, in: model.SecretsImportRequest{Backup: backup, Passphrase: "a wrong backup passphrase"}})
	st.want(200, "", req{method: "POST", path: "/api/v1/admin/secrets/import", token: o, in: model.SecretsImportRequest{Backup: backup, Passphrase: "a long backup passphrase"}})

	// The key goes missing: secrets turn off, nothing makes a new key, an import brings them back.
	st.rl.Close()
	if err := os.Remove(filepath.Join(home, "relay", "secrets.key")); err != nil {
		t.Fatal(err)
	}
	st2 := &secretsTeam{secretsRelay: newSecretsRelay(t, Config{Home: home}), team: st.team}
	st2.values = st.values
	if code := st2.call("GET", "/api/v1/admin/secrets", o, nil, &status); code != 200 || status.Health != "missing_key" || status.Enabled ||
		!strings.Contains(status.Detail, "1 secret cannot be read") {
		t.Fatalf("missing key status = %d %+v", code, status)
	}
	if _, err := os.Stat(filepath.Join(home, "relay", "secrets.key")); err == nil {
		t.Fatal("the relay made a new key while sealed secrets exist")
	}
	var eb model.ErrorBody
	if code := st2.do(req{method: "GET", path: st2.path("/secrets"), token: st.mem.Token}, &eb); code != 503 || !strings.Contains(eb.Error.Message, "the relay operator must set up a key store") {
		t.Fatalf("member while off = %d %q", code, eb.Error.Message)
	}
	if code := st2.do(req{method: "GET", path: st2.path("/secrets"), token: o}, &eb); code != 503 || !strings.Contains(eb.Error.Message, "missing") {
		t.Fatalf("operator while off = %d %q", code, eb.Error.Message)
	}
	st2.call("GET", "/api/v1/relay/info", "", nil, &info)
	if info.Secrets.Enabled {
		t.Fatal("info says enabled with a missing key")
	}
	if code := st2.call("POST", "/api/v1/admin/secrets/import", o, model.SecretsImportRequest{Backup: backup, Passphrase: "a long backup passphrase"}, &status); code != 200 || !status.Enabled {
		t.Fatalf("import = %d %+v", code, status)
	}
	if v, code := st2.reveal(o, st.team.ID, "k", 0); code != 200 || v.Value != val {
		t.Fatalf("reveal after import = %d", code)
	}
}

func TestSecretsOff(t *testing.T) {
	sr := newSecretsRelay(t, Config{SecretsStore: secrets.SettingOff})
	owner := sr.signup("owner@example.com")
	team := sr.firstTeam(owner.Token)
	var eb model.ErrorBody
	if code := sr.do(req{method: "GET", path: "/api/v1/teams/" + team.ID + "/secrets", token: owner.Token}, &eb); code != 503 || !strings.HasPrefix(eb.Error.Message, "Secrets are off on this relay: ") {
		t.Fatalf("off = %d %q", code, eb.Error.Message)
	}
	var info model.RelayInfo
	sr.call("GET", "/api/v1/relay/info", owner.Token, nil, &info)
	if info.Secrets.Enabled || info.Secrets.Health != "off" {
		t.Fatalf("info = %+v", info.Secrets)
	}
}

func TestMigrateSchema3ToLatest(t *testing.T) {
	home := t.TempDir()
	tr := newTestRelay(t, Config{Home: home})
	s := tr.signup("a@example.com")
	tr.rl.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(home, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE den_secrets`, `DROP TABLE secret_audit`, `DROP TABLE secret_versions`, `DROP TABLE secrets`, `DROP TABLE relay_settings`, `PRAGMA user_version = 3`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	tr2 := newTestRelay(t, Config{Home: home})
	var version int
	tr2.rl.store.db.QueryRow(`PRAGMA user_version`).Scan(&version)
	if version != schemaVersion {
		t.Fatalf("version %d", version)
	}
	team := tr2.firstTeam(s.Token)
	tr2.want(201, "", req{method: "POST", path: "/api/v1/teams/" + team.ID + "/secrets", token: s.Token, in: model.SecretCreateRequest{Name: "x", Value: "y"}})
}
