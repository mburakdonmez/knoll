package relay

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// useNode is a fake node that does a secret use like the runner: it asks
// the relay for the value with its node token and the grant header.
type useNode struct {
	*secretsNode
	relayURL, token string
	features        []string
	mu              sync.Mutex
	grants          []string
	values          []string
	resolved        []model.SecretUseResolveResponse // without the value
	// tamper changes the resolve request of the node before it is sent.
	tamper func(*model.SecretUseResolveRequest)
}

func (un *useNode) handler() http.Handler {
	inner := un.secretsNode.handler()
	mux := http.NewServeMux()
	mux.Handle("/", inner)
	mux.HandleFunc("GET /api/v1/node", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(model.NodeInfo{ID: un.id, Name: un.id, OS: "linux", Arch: "amd64", Version: "0.2.12", APIFeatures: un.features,
			Engines:       []model.NodeEngine{{ID: "builtin", Name: "x", Default: true, Ready: true, Isolations: []string{"runc"}, Kinds: []model.DenKind{model.KindShell}}},
			DefaultEngine: "builtin", Ready: true})
	})
	mux.HandleFunc("POST /api/v1/dens/{id}/secrets/use", func(w http.ResponseWriter, r *http.Request) {
		var in model.SecretUseRequest
		json.NewDecoder(r.Body).Decode(&in)
		grant := r.Header.Get(model.SecretUseHeader)
		p := in.Path
		if in.Action == model.SecretUseFile && p == "" {
			p = model.SecretUseFilePrefix + in.Secret
		}
		rq := model.SecretUseResolveRequest{DenID: r.PathValue("id"), Grant: grant, Secret: in.Secret, Action: in.Action, Path: p}
		un.mu.Lock()
		un.grants = append(un.grants, grant)
		tamper := un.tamper
		un.mu.Unlock()
		if tamper != nil {
			tamper(&rq)
		}
		out, eb, code := un.use(rq)
		if code == 0 {
			code = http.StatusBadGateway
		}
		if code != 200 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(eb)
			return
		}
		un.mu.Lock()
		un.values = append(un.values, string(out.Value))
		un.resolved = append(un.resolved, model.SecretUseResolveResponse{Secret: out.Secret, Version: out.Version, Kind: out.Kind, ExpiresIn: out.ExpiresIn})
		un.mu.Unlock()
		json.NewEncoder(w).Encode(model.SecretUseResult{Secret: out.Secret, Version: out.Version, Action: in.Action, Path: p})
	})
	return mux
}

// use is POST /api/v1/nodes/{id}/secrets/use with the node token.
func (un *useNode) use(rq model.SecretUseResolveRequest) (model.SecretUseResolveResponse, model.ErrorBody, int) {
	return postUse(un.relayURL, un.id, un.token, rq)
}

func postUse(relayURL, nodeID, token string, rq model.SecretUseResolveRequest) (model.SecretUseResolveResponse, model.ErrorBody, int) {
	var out model.SecretUseResolveResponse
	var eb model.ErrorBody
	b, _ := json.Marshal(rq)
	r, _ := http.NewRequest("POST", relayURL+"/api/v1/nodes/"+nodeID+"/secrets/use", bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		eb.Error.Message = err.Error()
		return out, eb, 0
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

func (un *useNode) calls() int {
	un.mu.Lock()
	defer un.mu.Unlock()
	return len(un.grants)
}

func (un *useNode) lastGrant() string {
	un.mu.Lock()
	defer un.mu.Unlock()
	return un.grants[len(un.grants)-1]
}

func (st *secretsTeam) onlineUseNode(id string, features []string) (*useNode, string) {
	st.t.Helper()
	reg, code := st.register(st.owner.Token, st.team.ID, model.RegisterNodeRequest{NodeID: id, Name: id})
	if code != 200 {
		st.t.Fatalf("register %s = %d", id, code)
	}
	un := &useNode{secretsNode: &secretsNode{fakeNode: newFakeNode(id)}, relayURL: st.srv.URL, token: reg.NodeToken, features: features}
	connectNode(st.t, st.srv.URL, reg.NodeToken, un.handler())
	st.waitOnline(st.owner.Token, st.team.ID, id, true)
	return un, reg.NodeToken
}

func TestSecretUseInDen(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	o := st.owner.Token
	dbVal := st.value("db")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "db", Value: dbVal})
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "prod", Tags: []string{"prod"}, Value: st.value("prod")})
	binVal := st.value("bin")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "bin", Encoding: model.EncodingBase64, Value: base64.StdEncoding.EncodeToString(append([]byte(binVal), 0, 0xff))})
	st.rule(o, model.RuleRequest{Subject: "role:member", Resource: "secret-tag:prod", Effect: "deny", Actions: []string{"use"}})
	st.rule(o, model.RuleRequest{Subject: "user:" + st.denied.User.ID, Resource: "secret:*", Effect: "deny", Actions: []string{"list", "use"}})
	st.rule(o, model.RuleRequest{Subject: "user:" + st.denied.User.ID, Resource: "dens:*", Effect: "allow", Actions: []string{"use"}})
	n1, tok1 := st.onlineUseNode("n1", model.NodeFeatures())
	_, tok2 := st.onlineUseNode("n2", model.NodeFeatures())

	var b model.Den
	if code := st.call("POST", "/api/v1/nodes/n1/api/v1/dens", st.mem.Token, model.CreateDenRequest{Kind: model.KindShell}, &b); code != 201 {
		t.Fatalf("create = %d", code)
	}
	usePath := "/api/v1/nodes/n1/api/v1/dens/" + b.ID + "/secrets/use"
	use := func(token string, in model.SecretUseRequest, hdr http.Header) (model.SecretUseResult, model.ErrorBody, int) {
		var out model.SecretUseResult
		body, _ := json.Marshal(in)
		r, _ := http.NewRequest("POST", st.srv.URL+usePath, bytes.NewReader(body))
		for k, v := range hdr {
			r.Header[k] = v
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		code := resp.StatusCode
		var eb model.ErrorBody
		if code == 200 {
			json.Unmarshal(raw, &out)
		} else {
			json.Unmarshal(raw, &eb)
		}
		if bytes.Contains(raw, []byte(dbVal)) || bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte(dbVal)))) {
			t.Fatal("the answer to the user has the value")
		}
		return out, eb, code
	}

	// A member with use on the secret and the den, without read.
	var sec model.Secret
	st.call("GET", st.path("/secrets/db"), st.mem.Token, nil, &sec)
	if slices.Contains(sec.Allowed, model.ActionRead) || !slices.Contains(sec.Allowed, model.ActionUse) {
		t.Fatalf("member allowed = %v", sec.Allowed)
	}
	for _, action := range []string{model.SecretUseFile, model.SecretUseClipboard, model.SecretUseType} {
		out, eb, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: action}, nil)
		if code != 200 || out.Action != action || out.Version != 1 {
			t.Fatalf("%s = %d %q", action, code, eb.Error.Message)
		}
	}
	if n1.values[0] != dbVal || n1.calls() != 3 {
		t.Fatalf("the node got %d values", len(n1.values))
	}
	es := st.audit(o, st.team.ID)
	for _, a := range []string{model.AuditUseFile, model.AuditUseClipboard, model.AuditUseType} {
		i := slices.IndexFunc(es, func(e model.SecretAuditEntry) bool { return e.Secret == "db" && e.Action == a })
		if i < 0 {
			t.Fatalf("no audit %s", a)
		}
		e := es[i]
		if e.NodeID != "n1" || e.DenID != b.ID || e.User == nil || e.User.ID != st.mem.User.ID || e.From == "" || e.Version != 1 {
			t.Fatalf("audit %s = %+v", a, e)
		}
		if a == model.AuditUseFile && e.Detail != "/tmp/knoll-secret-db" {
			t.Fatalf("file audit detail %q", e.Detail)
		}
	}

	// The 403 matrix and the other refusals: none reaches the node.
	before := n1.calls()
	for _, c := range []struct {
		name  string
		token string
		in    model.SecretUseRequest
		code  int
		msg   string
	}{
		{"no use on the secret", st.mem.Token, model.SecretUseRequest{Secret: "prod", Action: model.SecretUseFile}, 403, "you may not use secret prod"},
		{"viewer", st.viewer.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, 403, "you may not use this den"},
		{"another team's secret", st.mem.Token, model.SecretUseRequest{Secret: "db", Team: "team-x", Action: model.SecretUseFile}, 403, "another team"},
		{"secret not visible", st.denied.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, 404, "no such secret"},
		{"no such secret", st.mem.Token, model.SecretUseRequest{Secret: "nope", Action: model.SecretUseFile}, 404, "no such secret"},
		{"binary to the clipboard", st.mem.Token, model.SecretUseRequest{Secret: "bin", Action: model.SecretUseClipboard}, 409, "not text"},
		{"bad action", st.mem.Token, model.SecretUseRequest{Secret: "db", Action: "env"}, 400, "action"},
		{"relative path", st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "x"}, 400, "absolute"},
		{"delay out of range", st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, DeleteAfterSec: 1}, 400, "delete_after_sec"},
	} {
		_, eb, code := use(c.token, c.in, nil)
		if code != c.code || !strings.Contains(eb.Error.Message, c.msg) {
			t.Errorf("%s = %d %q", c.name, code, eb.Error.Message)
		}
	}
	if n1.calls() != before {
		t.Fatal("a refused use reached the node")
	}
	if es := st.audit(o, st.team.ID); !slices.ContainsFunc(es, func(e model.SecretAuditEntry) bool {
		return e.Secret == "prod" && e.Action == model.AuditUseDenied && e.User != nil && e.User.ID == st.mem.User.ID && e.DenID == b.ID
	}) {
		t.Fatal("no use_denied audit for prod")
	}
	// The team of the den by id works; a binary value goes to a file.
	if _, eb, code := use(st.mem.Token, model.SecretUseRequest{Secret: "bin", Team: st.team.ID, Action: model.SecretUseFile, Path: "/tmp/b"}, nil); code != 200 {
		t.Fatalf("binary file = %d %q", code, eb.Error.Message)
	}

	// A client cannot forge the grant header: the node gets a new grant.
	if _, _, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, http.Header{model.SecretUseHeader: {"forged"}}); code != 200 {
		t.Fatalf("forged header = %d", code)
	}
	grant := n1.lastGrant()
	if grant == "forged" || grant == "" {
		t.Fatalf("node grant %q", grant)
	}
	// The grant was for one call: it is gone after it.
	if _, _, code := postUse(st.srv.URL, "n1", tok1, model.SecretUseResolveRequest{DenID: b.ID, Grant: grant, Secret: "db", Action: model.SecretUseFile, Path: "/tmp/knoll-secret-db"}); code != 404 {
		t.Fatalf("grant again = %d", code)
	}

	// The node must ask for exactly what the user asked for.
	for _, c := range []struct {
		name   string
		tamper func(*model.SecretUseResolveRequest)
		msg    string
	}{
		{"other secret", func(rq *model.SecretUseResolveRequest) { rq.Secret = "prod" }, "another secret or action"},
		{"other action", func(rq *model.SecretUseResolveRequest) { rq.Action = model.SecretUseType }, "another secret or action"},
		{"other path", func(rq *model.SecretUseResolveRequest) { rq.Path = "/tmp/other" }, "another file"},
		{"other den", func(rq *model.SecretUseResolveRequest) { rq.DenID = "other" }, "another den"},
	} {
		n1.mu.Lock()
		n1.tamper = c.tamper
		n1.mu.Unlock()
		if _, eb, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, nil); code != 403 || !strings.Contains(eb.Error.Message, c.msg) {
			t.Errorf("%s = %d %q", c.name, code, eb.Error.Message)
		}
	}
	// The default file may be the memory file system of the den, a typed path may not change.
	n1.mu.Lock()
	n1.tamper = func(rq *model.SecretUseResolveRequest) { rq.Path = model.SecretsDir + "/db" }
	n1.mu.Unlock()
	if _, eb, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, nil); code != 200 {
		t.Fatalf("default in memory = %d %q", code, eb.Error.Message)
	}
	if _, _, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile, Path: "/tmp/typed"}, nil); code != 403 {
		t.Fatalf("typed path swapped = %d", code)
	}
	// Another node with the grant, a user session, and a lost right at resolve time.
	n1.mu.Lock()
	n1.tamper = func(rq *model.SecretUseResolveRequest) {
		if _, eb, code := postUse(st.srv.URL, "n2", tok2, *rq); code != 403 || !strings.Contains(eb.Error.Message, "another node") {
			t.Errorf("grant at another node = %d %q", code, eb.Error.Message)
		}
	}
	n1.mu.Unlock()
	use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, nil)
	if _, _, code := postUse(st.srv.URL, "n1", st.mem.Token, model.SecretUseResolveRequest{Grant: "x"}); code != 401 {
		t.Fatalf("user session at the node endpoint = %d", code)
	}
	n1.mu.Lock()
	n1.tamper = func(*model.SecretUseResolveRequest) {
		st.rule(o, model.RuleRequest{Subject: "user:" + st.mem.User.ID, Resource: "secret:db", Effect: "deny", Actions: []string{"use"}})
	}
	n1.mu.Unlock()
	if _, eb, code := use(st.mem.Token, model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}, nil); code != 403 || !strings.Contains(eb.Error.Message, "you may not use secret db") {
		t.Fatalf("use lost before the resolve = %d %q", code, eb.Error.Message)
	}
	if countAudit(st.audit(o, st.team.ID), "db", model.AuditUseDenied) != 1 {
		t.Fatal("no use_denied audit for the lost right")
	}

	// The grant expires.
	g := &useGrant{id: "old", expires: st.rl.cfg.Now().Add(-time.Second)}
	st.rl.mu.Lock()
	st.rl.useGrants["old"] = g
	st.rl.mu.Unlock()
	if st.rl.takeUseGrant("old") != nil {
		t.Fatal("an expired grant works")
	}
	st.rl.mu.Lock()
	left := len(st.rl.useGrants)
	st.rl.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d grants left after the calls", left)
	}
}

func TestSecretUseNeedsTheNodeFeature(t *testing.T) {
	st := newSecretsTeam(t, Config{})
	st.create(st.owner.Token, st.team.ID, model.SecretCreateRequest{Name: "db", Value: st.value("db")})
	old := slices.DeleteFunc(model.NodeFeatures(), func(f string) bool { return f == model.FeatureSecretUse })
	un, _ := st.onlineUseNode("old", old)
	var eb model.ErrorBody
	code := st.do(req{method: "POST", path: "/api/v1/nodes/old/api/v1/dens/b1/secrets/use", token: st.owner.Token,
		in: model.SecretUseRequest{Secret: "db", Action: model.SecretUseFile}}, &eb)
	if code != 409 || !strings.Contains(eb.Error.Message, "needs Knoll 0.2.12 on the node") {
		t.Fatalf("old node = %d %q", code, eb.Error.Message)
	}
	if un.calls() != 0 {
		t.Fatal("the old node got the call")
	}
}

func TestUseLocal(t *testing.T) {
	sr := newSecretsRelay(t, Config{})
	owner := sr.signup("owner@example.com")
	team := sr.firstTeam(owner.Token)
	val := sr.value("local")
	sr.create(owner.Token, team.ID, model.SecretCreateRequest{Name: "k", Value: val})
	un := &useNode{secretsNode: &secretsNode{fakeNode: newFakeNode("host")}, features: model.NodeFeatures()}
	var got model.SecretUseResolveResponse
	var useErr error
	un.tamper = func(rq *model.SecretUseResolveRequest) {
		got, useErr = sr.rl.UseLocal(context.Background(), "host", *rq)
		*rq = model.SecretUseResolveRequest{} // the relay already consumed the grant
	}
	if err := sr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", Handler: un.handler()}); err != nil {
		t.Fatal(err)
	}
	sr.waitOnline(owner.Token, team.ID, "host", true)
	sr.do(req{method: "POST", path: "/api/v1/nodes/host/api/v1/dens/b1/secrets/use", token: owner.Token,
		in: model.SecretUseRequest{Secret: "k", Action: model.SecretUseClipboard}}, nil)
	if useErr != nil || string(got.Value) != val {
		t.Fatalf("UseLocal = %v", useErr)
	}
	if _, err := sr.rl.UseLocal(context.Background(), "other", model.SecretUseResolveRequest{}); err == nil {
		t.Fatal("UseLocal for another node id succeeded")
	}
}
