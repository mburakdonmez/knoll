package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// cloneRoutes are stubs of the clone calls of the Node API (docs/ARCHITECTURE.md),
// with the grant checks of a real node.
func (f *fakeNode) cloneRoutes(mux *http.ServeMux) {
	j := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, status int, code, detail, msg string) {
		j(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Detail: detail, Message: msg}})
	}
	note := func(r *http.Request) {
		f.mu.Lock()
		f.lastHdr = r.Header.Clone()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
	}
	// incoming is the grant check of /api/v1/clones/{cid}...: header = cid and a prepared clone.
	incoming := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		note(r)
		cid := r.PathValue("cid")
		f.mu.Lock()
		_, ok := f.clones[cid]
		f.mu.Unlock()
		if r.Header.Get(model.CloneGrantHeader) != cid || !ok {
			fail(w, 403, model.ErrForbidden, "", "clones into a node come through the relay")
			return "", false
		}
		return cid, true
	}
	mux.HandleFunc("POST /api/v1/dens/{id}/clone", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		f.mu.Lock()
		src, ok := f.dens[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			fail(w, 404, model.ErrNotFound, "", "no such den")
			return
		}
		var in model.CloneRequest
		json.NewDecoder(r.Body).Decode(&in)
		clone := model.Den{Name: src.Name + "-copy"}
		switch grant := r.Header.Get(model.CloneGrantHeader); {
		case grant != "" && in.Node != "":
			clone.ID = grant
		case grant != "":
			fail(w, 400, model.ErrBadRequest, "", "a clone grant for this node")
			return
		case in.Node != "":
			fail(w, 403, model.ErrForbidden, "", "Update the relay")
			return
		default:
			f.mu.Lock()
			f.next++
			clone = model.Den{ID: fmt.Sprintf("%012x", f.next+0xc00000), NodeID: f.id, Name: clone.Name, Kind: src.Kind,
				State: model.StateCreating, Tags: []string{"forged"}}
			f.dens[clone.ID] = clone
			f.mu.Unlock()
		}
		j(w, http.StatusAccepted, model.CloneResponse{Job: model.Job{ID: "job_clone", Kind: model.JobDenClone}, Clone: clone})
	})
	mux.HandleFunc("POST /api/v1/clones/check", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		j(w, 200, model.ClonePlan{Engine: "builtin", Name: "x-copy", Steps: []string{"commit"}, Blockers: []model.CloneProblem{}, Warnings: []model.CloneProblem{}})
	})
	mux.HandleFunc("POST /api/v1/clones", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		var m model.CloneManifest
		json.NewDecoder(r.Body).Decode(&m)
		if m.CloneID == "" || r.Header.Get(model.CloneGrantHeader) != m.CloneID {
			fail(w, 403, model.ErrForbidden, "", "clones into a node come through the relay")
			return
		}
		b := model.Den{ID: m.CloneID, NodeID: f.id, Name: m.Den.Name, Kind: m.Den.Kind, State: model.StateCreating,
			Labels: map[string]string{"source": m.Source, "source_node": m.SourceNode, "isolation": m.Isolation}}
		f.mu.Lock()
		if f.clones == nil {
			f.clones = map[string][]model.CloneSection{}
		}
		f.clones[m.CloneID] = []model.CloneSection{}
		f.dens[b.ID] = b
		f.mu.Unlock()
		j(w, http.StatusCreated, b)
	})
	mux.HandleFunc("PUT /api/v1/clones/{cid}/sections/{name}", func(w http.ResponseWriter, r *http.Request) {
		cid, ok := incoming(w, r)
		if !ok {
			return
		}
		dec, err := zstd.NewReader(r.Body, zstd.WithDecoderMaxWindow(32<<20), zstd.WithDecoderConcurrency(1))
		if err != nil {
			fail(w, 400, model.ErrBadRequest, "", err.Error())
			return
		}
		defer dec.Close()
		h := sha256.New()
		n, err := io.Copy(h, dec)
		if err != nil {
			fail(w, 400, model.ErrBadRequest, "", "zstd: "+err.Error())
			return
		}
		s := model.CloneSection{Name: r.PathValue("name"), Bytes: n, SHA256: hex.EncodeToString(h.Sum(nil))}
		f.mu.Lock()
		f.clones[cid] = append(f.clones[cid], s)
		f.mu.Unlock()
		j(w, 200, s)
	})
	mux.HandleFunc("POST /api/v1/clones/{cid}/finish", func(w http.ResponseWriter, r *http.Request) {
		cid, ok := incoming(w, r)
		if !ok {
			return
		}
		var fin model.CloneFinish
		json.NewDecoder(r.Body).Decode(&fin)
		f.mu.Lock()
		defer f.mu.Unlock()
		if !slices.Equal(fin.Sections, f.clones[cid]) {
			delete(f.clones, cid)
			delete(f.dens, cid)
			fail(w, 409, model.ErrConflict, model.DetailChecksum, "section checksum differs")
			return
		}
		b := f.dens[cid]
		b.State = model.StateRunning
		f.dens[cid] = b
		j(w, 200, b)
	})
	mux.HandleFunc("GET /api/v1/clones/{cid}", func(w http.ResponseWriter, r *http.Request) {
		cid, ok := incoming(w, r)
		if !ok {
			return
		}
		state := model.CloneStateReceiving
		f.mu.Lock()
		if f.dens[cid].State == model.StateRunning {
			state = model.CloneStateFinished
		}
		f.mu.Unlock()
		j(w, 200, model.CloneState{ID: cid, State: state})
	})
	mux.HandleFunc("DELETE /api/v1/clones/{cid}", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		cid := r.PathValue("cid")
		if r.Header.Get(model.CloneGrantHeader) != cid {
			fail(w, 403, model.ErrForbidden, "", "clones into a node come through the relay")
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.keepClones {
			fail(w, 409, model.ErrConflict, "", "this node still removes the clone")
			return
		}
		delete(f.clones, cid)
		delete(f.dens, cid)
		w.WriteHeader(204)
	})
}

// onlineNodeToken registers and connects a fake node that reports features,
// and returns its node token too.
func (tr *testRelay) onlineNodeToken(token, teamID, nodeID string, features []string) (*fakeNode, string) {
	tr.t.Helper()
	reg, code := tr.register(token, teamID, model.RegisterNodeRequest{NodeID: nodeID, Name: nodeID})
	if code != 200 {
		tr.t.Fatalf("register %s = %d", nodeID, code)
	}
	fn := newFakeNode(nodeID)
	fn.features = features
	connectNode(tr.t, tr.srv.URL, reg.NodeToken, fn.handler())
	tr.waitOnline(token, teamID, nodeID, true)
	return fn, reg.NodeToken
}

// cloneTeam is a team with two clone-capable nodes and a source den on
// n1 that the member created and the owner tagged "blue".
type cloneTeam struct {
	tr         *testRelay
	team       model.Team
	owner, mem model.Session
	n1, n2     *fakeNode
	tok1, tok2 string // node tokens
	src        string
}

func newCloneTeam(t *testing.T, cfg Config) *cloneTeam {
	tr := newTestRelay(t, cfg)
	c := &cloneTeam{tr: tr}
	c.owner = tr.signup("owner@example.com")
	c.team = tr.firstTeam(c.owner.Token)
	c.mem = tr.join(c.owner.Token, c.team.ID, "mem@example.com", model.RoleMember)
	c.n1, c.tok1 = tr.onlineNodeToken(c.owner.Token, c.team.ID, "n1", model.NodeFeatures())
	c.n2, c.tok2 = tr.onlineNodeToken(c.owner.Token, c.team.ID, "n2", model.NodeFeatures())
	var b model.Den
	if code := tr.call("POST", "/api/v1/nodes/n1/api/v1/dens", c.mem.Token, model.CreateDenRequest{Kind: model.KindShell, Name: "src"}, &b); code != 201 {
		t.Fatalf("create source = %d", code)
	}
	c.src = b.ID
	tags := []string{"blue"}
	tr.want(200, "", req{method: "PATCH", path: "/api/v1/nodes/n1/dens/" + c.src, token: c.owner.Token, in: model.TagsRequest{Tags: &tags}})
	return c
}

// clone is POST dens/{src}/clone on n1 through the relay.
func (c *cloneTeam) clone(s model.Session, in model.CloneRequest, out any) int {
	c.tr.t.Helper()
	return c.tr.call("POST", "/api/v1/nodes/n1/api/v1/dens/"+c.src+"/clone", s.Token, in, out)
}

// nodeCall is a node-token call of node n1 on the relay; body is JSON, or raw bytes.
func (c *cloneTeam) nodeCall(method, path, token string, body any, out any) (int, model.ErrorBody) {
	c.tr.t.Helper()
	var rd io.Reader
	switch v := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(v)
	default:
		b, _ := json.Marshal(v)
		rd = bytes.NewReader(b)
	}
	r, _ := http.NewRequest(method, c.tr.srv.URL+path, rd)
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		c.tr.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var eb model.ErrorBody
	if resp.StatusCode >= 300 {
		json.Unmarshal(raw, &eb)
	} else if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.tr.t.Fatalf("%s %s: decode %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, eb
}

func zstdOf(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		t.Fatal(err)
	}
	enc.Write(raw)
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sectionOf(name string, raw []byte) model.CloneSection {
	sum := sha256.Sum256(raw)
	return model.CloneSection{Name: name, Bytes: int64(len(raw)), SHA256: hex.EncodeToString(sum[:])}
}

func TestCloneGrantNeedsCreateOnTarget(t *testing.T) {
	c := newCloneTeam(t, Config{})
	tr := c.tr
	clonePath := "/api/v1/nodes/n1/api/v1/dens/" + c.src + "/clone"
	tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + c.team.ID + "/rules", token: c.owner.Token,
		in: model.RuleRequest{Subject: "user:" + c.mem.User.ID, Resource: "node:n2", Actions: []string{"create"}, Effect: "deny"}})
	var eb model.ErrorBody
	if code := c.clone(c.mem, model.CloneRequest{Node: "n2"}, &eb); code != 403 || eb.Error.Detail != model.DetailMissingPermission || eb.Error.Permission != model.ActionCreate {
		t.Fatalf("clone without create on the target = %d %+v", code, eb)
	}
	c.n1.mu.Lock()
	refused := slices.Contains(c.n1.calls, "POST "+clonePath[len("/api/v1/nodes/n1"):])
	c.n1.mu.Unlock()
	if refused {
		t.Fatal("the source node got a refused clone")
	}
	// The member may still clone on the source node, where it has create.
	var same model.CloneResponse
	if code := c.clone(c.mem, model.CloneRequest{}, &same); code != 202 || same.Clone.ID == "" {
		t.Fatalf("same-node clone = %d %+v", code, same)
	}

	eb = model.ErrorBody{}
	if code := c.clone(c.owner, model.CloneRequest{Node: "n9"}, &eb); code != 400 || eb.Error.Detail != model.DetailOtherTeam {
		t.Fatalf("clone to a node of no team = %d %+v", code, eb)
	}
	tr.onlineNode(c.owner.Token, c.team.ID, "n3") // reports no features: an old node
	eb = model.ErrorBody{}
	if code := c.clone(c.owner, model.CloneRequest{Node: "n3"}, &eb); code != 409 || eb.Error.Detail != model.DetailNeedsUpgrade {
		t.Fatalf("clone to a node without clone = %d %+v", code, eb)
	}

	// The owner may: the source node gets the grant and the target node id.
	// A client copy of the grant header never reaches the node.
	var out model.CloneResponse
	code := tr.do(req{method: "POST", path: clonePath, token: c.owner.Token, in: model.CloneRequest{Node: "n2"},
		hdr: http.Header{model.CloneGrantHeader: {"forged000000"}}}, &out)
	grant := c.n1.header().Get(model.CloneGrantHeader)
	if code != 202 || len(grant) != 12 || grant == "forged000000" || out.Clone.ID != grant {
		t.Fatalf("clone to n2 = %d %+v, grant header %q", code, out, grant)
	}
	tr.do(req{method: "POST", path: clonePath, token: c.owner.Token, in: model.CloneRequest{},
		hdr: http.Header{model.CloneGrantHeader: {"forged000000"}}}, nil)
	if h := c.n1.header().Get(model.CloneGrantHeader); h != "" {
		t.Fatalf("same-node clone sent grant header %q", h)
	}
	// Users cannot reach the incoming clone calls with a grant of their own.
	tr.do(req{method: "POST", path: "/api/v1/nodes/n2/api/v1/clones", token: c.owner.Token,
		in: model.CloneManifest{CloneID: grant}, hdr: http.Header{model.CloneGrantHeader: {grant}}}, nil)
	if h := c.n2.header().Get(model.CloneGrantHeader); h != "" || c.n2.count() != 0 {
		t.Fatalf("user call to POST /api/v1/clones passed grant %q, n2 has %d dens", h, c.n2.count())
	}
}

func TestCloneQuotaReserved(t *testing.T) {
	c := newCloneTeam(t, Config{Plans: true, PollInterval: 100 * time.Millisecond}) // free: 5 dens
	tr := c.tr
	c.n1.add(3)
	waitFor(t, "dens synced", func() bool { return tr.firstTeam(c.owner.Token).Usage.Dens == 4 })
	create := func(want int, code string) {
		t.Helper()
		tr.want(want, code, req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: c.owner.Token, in: model.CreateDenRequest{Kind: model.KindShell}})
	}
	var out model.CloneResponse
	if code := c.clone(c.owner, model.CloneRequest{Node: "n2"}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	cid := out.Clone.ID
	create(403, model.ErrQuotaExceeded) // the grant holds the last slot
	var eb model.ErrorBody
	if code := c.clone(c.owner, model.CloneRequest{Node: "n2"}, &eb); code != 403 || eb.Error.Code != model.ErrQuotaExceeded {
		t.Fatalf("second clone at the limit = %d %+v", code, eb)
	}
	if code := c.clone(c.owner, model.CloneRequest{}, &eb); code != 403 || eb.Error.Code != model.ErrQuotaExceeded {
		t.Fatalf("same-node clone at the limit = %d %+v", code, eb)
	}
	// After prepare the slot is free, and the target node lists the clone instead.
	if code, eb := c.nodeCall("POST", "/api/v1/nodes/n1/clones/"+cid+"/prepare", c.tok1, model.CloneManifest{Den: model.Den{Name: "src-copy"}}, nil); code != 201 {
		t.Fatalf("prepare = %d %+v", code, eb)
	}
	create(403, model.ErrQuotaExceeded)
	// Abort removes the clone on the target node and ends the grant.
	if code, eb := c.nodeCall("POST", "/api/v1/nodes/n1/clones/"+cid+"/abort", c.tok1, nil, nil); code != 204 {
		t.Fatalf("abort = %d %+v", code, eb)
	}
	if c.n2.count() != 0 {
		t.Fatal("abort left the clone on n2")
	}
	tr.clock.add(time.Second) // rows recorded before the next list may be dropped
	create(201, "")
	if code, _ := c.nodeCall("GET", "/api/v1/nodes/n1/clones/"+cid, c.tok1, nil, nil); code != 404 {
		t.Fatalf("state after abort = %d", code)
	}
}

// A target node that still removes the clone refuses the abort: the clone keeps its creator and its tags until the node does
// not list it any more.
func TestCloneAbortThatTheNodeRefuses(t *testing.T) {
	c := newCloneTeam(t, Config{})
	var out model.CloneResponse
	if code := c.clone(c.owner, model.CloneRequest{Node: "n2"}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	cid := out.Clone.ID
	base := "/api/v1/nodes/n1/clones/" + cid
	if code, eb := c.nodeCall("POST", base+"/prepare", c.tok1, model.CloneManifest{Den: model.Den{Name: "src-copy"}}, nil); code != 201 {
		t.Fatalf("prepare = %d %+v", code, eb)
	}
	c.n2.mu.Lock()
	c.n2.keepClones = true
	c.n2.mu.Unlock()
	if code, eb := c.nodeCall("POST", base+"/abort", c.tok1, nil, nil); code != 409 || eb.Error.Message != "this node still removes the clone" {
		t.Fatalf("abort = %d %+v", code, eb)
	}
	m, err := c.tr.rl.store.denMeta(context.Background(), c.team.ID, "n2", cid)
	if err != nil || m.CreatorID == "" || !slices.Equal(m.Tags, []string{"blue"}) {
		t.Fatalf("the clone has %+v %v", m, err)
	}
}

func TestCloneFinishRecordsCreatorAndTags(t *testing.T) {
	c := newCloneTeam(t, Config{})
	tr := c.tr
	var out model.CloneResponse
	if code := c.clone(c.mem, model.CloneRequest{Node: "n2", Isolation: model.RuntimeRunsc}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	cid := out.Clone.ID
	base := "/api/v1/nodes/n1/clones/" + cid
	// Only the source node's token works, and only for its own grants.
	if code, _ := c.nodeCall("GET", base, c.tok2, nil, nil); code != 403 {
		t.Fatalf("state with another node's token = %d", code)
	}
	if code, _ := c.nodeCall("GET", "/api/v1/nodes/n2/clones/"+cid, c.tok2, nil, nil); code != 404 {
		t.Fatalf("state of a grant of another source node = %d", code)
	}
	if code, _ := c.nodeCall("GET", base, "", nil, nil); code != 401 {
		t.Fatalf("state without a token = %d", code)
	}

	// The relay sets the ids and the requested isolation of the manifest; the source node cannot pick them.
	var prepared model.Den
	if code, eb := c.nodeCall("POST", base+"/prepare", c.tok1, model.CloneManifest{CloneID: "000000000000", Source: "other", SourceNode: "n9",
		Isolation: model.RuntimeRunc, Den: model.Den{Name: "src-copy", Kind: model.KindShell}}, &prepared); code != 201 {
		t.Fatalf("prepare = %d %+v", code, eb)
	}
	if prepared.ID != cid || prepared.Labels["source"] != c.src || prepared.Labels["source_node"] != "n1" ||
		prepared.Labels["isolation"] != model.RuntimeRunsc {
		t.Fatalf("prepared = %+v", prepared)
	}
	if h := c.n2.header(); h.Get("X-Knoll-User") != c.mem.User.ID || h.Get(model.HeaderUserEmail) != "mem@example.com" ||
		h.Get("X-Knoll-Team") != c.team.ID || h.Get("Authorization") != "" {
		t.Fatalf("target headers %v", h)
	}

	rootfs := bytes.Repeat([]byte("layer "), 200<<10)
	home := []byte("home tar")
	var got model.CloneSection
	if code, eb := c.nodeCall("PUT", base+"/sections/rootfs", c.tok1, zstdOf(t, rootfs), &got); code != 200 || got != sectionOf("rootfs", rootfs) {
		t.Fatalf("send rootfs = %d %+v %+v", code, eb, got)
	}
	if code, _ := c.nodeCall("PUT", base+"/sections/etc", c.tok1, zstdOf(t, home), nil); code != 400 {
		t.Fatalf("send of an unknown section = %d", code)
	}
	if code, eb := c.nodeCall("PUT", base+"/sections/home", c.tok1, zstdOf(t, home), &got); code != 200 || got != sectionOf("home", home) {
		t.Fatalf("send home = %d %+v %+v", code, eb, got)
	}
	// From prepare on the creating clone belongs to the cloning user.
	var creating model.Den
	if code := tr.call("GET", "/api/v1/nodes/n2/api/v1/dens/"+cid, c.mem.Token, nil, &creating); code != 200 ||
		creating.State != model.StateCreating || creating.CreatedBy == nil || creating.CreatedBy.ID != c.mem.User.ID {
		t.Fatalf("creating clone = %d %+v", code, creating)
	}
	var done model.Den
	fin := model.CloneFinish{Sections: []model.CloneSection{sectionOf("rootfs", rootfs), sectionOf("home", home)}}
	if code, eb := c.nodeCall("POST", base+"/finish", c.tok1, fin, &done); code != 200 || done.State != model.StateRunning {
		t.Fatalf("finish = %d %+v %+v", code, eb, done)
	}
	var b model.Den
	if code := tr.call("GET", "/api/v1/nodes/n2/api/v1/dens/"+cid, c.mem.Token, nil, &b); code != 200 ||
		b.CreatedBy == nil || b.CreatedBy.ID != c.mem.User.ID || !slices.Equal(b.Tags, []string{"blue"}) {
		t.Fatalf("clone on n2 = %d %+v", code, b)
	}
	// A lost finish answer: the state still answers; abort never removes a finished clone.
	var st model.CloneState
	if code, _ := c.nodeCall("GET", base, c.tok1, nil, &st); code != 200 || st.State != model.CloneStateFinished {
		t.Fatalf("state after finish = %d %+v", code, st)
	}
	if code, eb := c.nodeCall("POST", base+"/abort", c.tok1, nil, nil); code != 409 || c.n2.count() != 1 {
		t.Fatalf("abort after finish = %d %+v, n2 has %d dens", code, eb, c.n2.count())
	}
	if code, _ := c.nodeCall("PUT", base+"/sections/home", c.tok1, zstdOf(t, home), nil); code != 409 {
		t.Fatalf("send after finish = %d", code)
	}

	// The same node: the relay records the creator and the tags from the answer.
	var same model.CloneResponse
	if code := c.clone(c.mem, model.CloneRequest{Node: "n1"}, &same); code != 202 {
		t.Fatalf("same-node clone = %d", code)
	}
	b = model.Den{}
	if code := tr.call("GET", "/api/v1/nodes/n1/api/v1/dens/"+same.Clone.ID, c.mem.Token, nil, &b); code != 200 ||
		b.CreatedBy == nil || b.CreatedBy.ID != c.mem.User.ID || !slices.Equal(b.Tags, []string{"blue"}) {
		t.Fatalf("same-node clone = %d %+v", code, b)
	}
}

func TestCloneGrantRechecksTheUser(t *testing.T) {
	c := newCloneTeam(t, Config{})
	var out model.CloneResponse
	if code := c.clone(c.mem, model.CloneRequest{Node: "n2"}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	c.tr.want(201, "", req{method: "POST", path: "/api/v1/teams/" + c.team.ID + "/rules", token: c.owner.Token,
		in: model.RuleRequest{Subject: "user:" + c.mem.User.ID, Resource: "dens:*", Actions: []string{"use"}, Effect: "deny"}})
	code, eb := c.nodeCall("POST", "/api/v1/nodes/n1/clones/"+out.Clone.ID+"/prepare", c.tok1, model.CloneManifest{}, nil)
	if code != 403 || c.n2.count() != 0 {
		t.Fatalf("prepare after use was denied = %d %+v, n2 has %d dens", code, eb, c.n2.count())
	}
}

func TestCloneGrantExpires(t *testing.T) {
	c := newCloneTeam(t, Config{Plans: true, PollInterval: 100 * time.Millisecond})
	tr := c.tr
	c.n1.add(3)
	waitFor(t, "dens synced", func() bool { return tr.firstTeam(c.owner.Token).Usage.Dens == 4 })
	var out model.CloneResponse
	if code := c.clone(c.owner, model.CloneRequest{Node: "n2"}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	create := req{method: "POST", path: "/api/v1/nodes/n1/api/v1/dens", token: c.owner.Token, in: model.CreateDenRequest{Kind: model.KindShell}}
	tr.want(403, model.ErrQuotaExceeded, create)
	tr.clock.add(cloneGrantIdle - time.Minute)
	if code, _ := c.nodeCall("GET", "/api/v1/nodes/n1/clones/"+out.Clone.ID, c.tok1, nil, nil); code != 403 {
		t.Fatalf("state of a grant in use = %d (the stub node refuses: nothing prepared)", code)
	}
	tr.clock.add(cloneGrantIdle - time.Minute) // a use keeps the grant
	tr.want(403, model.ErrQuotaExceeded, create)
	tr.clock.add(2 * time.Minute)
	if code, _ := c.nodeCall("POST", "/api/v1/nodes/n1/clones/"+out.Clone.ID+"/prepare", c.tok1, model.CloneManifest{}, nil); code != 404 {
		t.Fatalf("prepare after expiry = %d", code)
	}
	tr.want(201, "", create)
}

func TestCloneLocalHostNode(t *testing.T) {
	tr := newTestRelay(t, Config{OwnerEmail: "op@example.com"})
	host := newFakeNode("host")
	host.features = model.NodeFeatures()
	if err := tr.rl.AttachLocal(LocalNode{ID: "host", Name: "host", Handler: host.handler()}); err != nil {
		t.Fatal(err)
	}
	op := tr.signup("op@example.com")
	tr.waitOnline(op.Token, "", "host", true)
	team := tr.firstTeam(op.Token)
	n2, _ := tr.onlineNodeToken(op.Token, team.ID, "n2", model.NodeFeatures())
	var src model.Den
	if code := tr.call("POST", "/api/v1/nodes/host/api/v1/dens", op.Token, model.CreateDenRequest{Kind: model.KindShell, Name: "src"}, &src); code != 201 {
		t.Fatalf("create = %d", code)
	}
	var out model.CloneResponse
	if code := tr.call("POST", "/api/v1/nodes/host/api/v1/dens/"+src.ID+"/clone", op.Token, model.CloneRequest{Node: "n2"}, &out); code != 202 {
		t.Fatalf("clone = %d", code)
	}
	ctx := context.Background()
	cid := out.Clone.ID
	if _, err := tr.rl.PrepareCloneLocal(ctx, "n2", cid, model.CloneManifest{}); err == nil {
		t.Fatal("prepare for a node that is not the host node worked")
	}
	b, err := tr.rl.PrepareCloneLocal(ctx, "host", cid, model.CloneManifest{Den: model.Den{Name: "src-copy"}})
	if err != nil || b.ID != cid {
		t.Fatalf("prepare = %+v %v", b, err)
	}
	home := []byte("home tar")
	s, err := tr.rl.SendCloneLocal(ctx, "host", cid, model.CloneSectionHome, bytes.NewReader(zstdOf(t, home)))
	if err != nil || s != sectionOf("home", home) {
		t.Fatalf("send = %+v %v", s, err)
	}
	if st, err := tr.rl.CloneStateLocal(ctx, "host", cid); err != nil || st.State != model.CloneStateReceiving {
		t.Fatalf("state = %+v %v", st, err)
	}
	_, err = tr.rl.FinishCloneLocal(ctx, "host", cid, model.CloneFinish{Sections: []model.CloneSection{sectionOf("home", []byte("other"))}})
	var ae *apiclient.Error
	if !errors.As(err, &ae) || ae.Status != 409 || ae.Detail != model.DetailChecksum || n2.count() != 0 {
		t.Fatalf("finish with a wrong checksum = %v, n2 has %d dens", err, n2.count())
	}
	if err := tr.rl.AbortCloneLocal(ctx, "host", cid); err != nil {
		t.Fatalf("abort = %v", err)
	}
	if _, err := tr.rl.CloneStateLocal(ctx, "host", cid); !apiclient.IsNotFound(err) {
		t.Fatalf("state after abort = %v", err)
	}
}

// A clone with delete_on_stop needs the node feature on the target, as a create with it.
func TestCloneDeleteOnStopNeedsTheNodeFeature(t *testing.T) {
	c := newCloneTeam(t, Config{})
	tr := c.tr
	n3, _ := tr.onlineNodeToken(c.owner.Token, c.team.ID, "n3", []string{model.FeatureClone})
	var eb model.ErrorBody
	if code := c.clone(c.owner, model.CloneRequest{Node: "n3", DeleteOnStop: true}, &eb); code != 409 || eb.Error.Detail != model.DetailNeedsUpgrade {
		t.Fatalf("clone with delete_on_stop to a node without the feature = %d %+v", code, eb)
	}
	if n := c.n1.count(); n != 1 || n3.count() != 0 {
		t.Fatalf("a refused clone made dens: n1 %d, n3 %d", n, n3.count())
	}
	var out model.CloneResponse
	if code := c.clone(c.mem, model.CloneRequest{Node: "n2", DeleteOnStop: true}, &out); code != 202 {
		t.Fatalf("clone with delete_on_stop to a node with the feature = %d", code)
	}
}
