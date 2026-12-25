package hub

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// nodeDens: through a relay (X-Knoll-Team) only the link's dens; ids "slow…" answer after 2 s, "deny…" 403.
func nodeDens(id string, w http.ResponseWriter, r *http.Request) {
	team := r.Header.Get("X-Knoll-Team")
	switch {
	case strings.HasPrefix(id, "slow"):
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
			return
		}
	case strings.HasPrefix(id, "deny"):
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not view this node")
		return
	}
	linked := model.Den{ID: "111111111111", Name: "team-work", NodeID: id, Labels: map[string]string{"knoll.link": "l1"}}
	if team != "" {
		linked.Tags = []string{"ci"}
		linked.Allowed = []string{model.ActionView}
		linked.CreatedBy = &model.User{ID: "u2", Email: "ann@example.com"}
		if id != "local1" {
			linked.ID, linked.Name = fmt.Sprintf("%x", sha256.Sum256([]byte(id)))[:12], "on-"+id
		}
		writeJSON(w, http.StatusOK, []model.Den{linked})
		return
	}
	writeJSON(w, http.StatusOK, []model.Den{{ID: "222222222222", Name: "mine", NodeID: id}, linked})
}

// Local node plus every profile and team; failing nodes add errors. A linked den of this node shows once, with its team.
func TestDensAggregate(t *testing.T) {
	e := newEnv(t)
	e.h.denTimeout = 300 * time.Millisecond
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1", "local1", "slow1"}})
	r2 := newFakeRelay(t, "s2", map[string][]string{"t2": {"n2", "down2", "deny2"}})
	e.addProfile("p1", r1, "s1")
	e.addProfile("p2@relay:7780", r2, "s2")
	e.b.links = []model.NodeLink{{ID: "l1", RelayURL: r1.srv.URL, TeamID: "t1", NodeID: "local1"}}

	start := time.Now()
	var list model.DenList
	if code, body := e.do("GET", "/api/v1/dens", nil, &list); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Fatalf("the slow node held the answer for %s", took)
	}
	byName := map[string]model.DenEntry{}
	for _, b := range list.Dens {
		if _, dup := byName[b.Den.Name]; dup {
			t.Fatalf("den %q listed twice: %+v", b.Den.Name, list.Dens)
		}
		byName[b.Den.Name] = b
	}
	if len(list.Dens) != 4 {
		t.Fatalf("dens %+v", list.Dens)
	}
	if m := byName["mine"]; m.NodeRef != "local1" || m.Via != "local" || m.Profile != "" || m.TeamID != "" {
		t.Fatalf("local den %+v", m)
	}
	tw := byName["team-work"]
	if tw.NodeRef != NodeRef("p1", "t1", "local1") || tw.Via != "self" || tw.TeamName != "Team t1" || tw.Profile != "p1" ||
		tw.RelayURL != r1.srv.URL || tw.Den.CreatedBy == nil || len(tw.Den.Allowed) != 1 || tw.Den.Tags[0] != "ci" {
		t.Fatalf("linked den %+v", tw)
	}
	if n1 := byName["on-n1"]; n1.NodeRef != NodeRef("p1", "t1", "n1") || n1.NodeName != "n1" || n1.TeamID != "t1" {
		t.Fatalf("n1 %+v", n1)
	}
	if n2 := byName["on-n2"]; n2.NodeRef != NodeRef("p2@relay:7780", "t2", "n2") || n2.RelayURL != r2.srv.URL {
		t.Fatalf("n2 %+v", n2)
	}
	errs := map[string]string{}
	for _, x := range list.Errors {
		errs[x.NodeName] = x.Error
	}
	if len(list.Errors) != 3 || errs["slow1"] != "the node did not answer in 300ms" || errs["down2"] != "node is offline" ||
		errs["deny2"] != "you may not view this node" {
		t.Fatalf("errors %+v", list.Errors)
	}

	// ?node= keeps one node, by its ref as GET /api/v1/nodes gives it or unescaped.
	for _, ref := range []string{NodeRef("p2@relay:7780", "t2", "n2"), "p2@relay:7780:t2:n2"} {
		var one model.DenList
		e.do("GET", "/api/v1/dens?node="+strings.ReplaceAll(ref, "@", "%40"), nil, &one)
		if len(one.Dens) != 1 || one.Dens[0].Den.Name != "on-n2" || len(one.Errors) != 0 {
			t.Fatalf("?node=%s: %+v", ref, one)
		}
	}

	// This machine through the relay is the same node: its node page also
	// lists the dens made here that no team sees, each den once.
	var self model.DenList
	e.do("GET", "/api/v1/dens?node="+strings.ReplaceAll(NodeRef("p1", "t1", "local1"), "@", "%40"), nil, &self)
	names := map[string]string{}
	for _, b := range self.Dens {
		names[b.Den.Name] = b.Via
	}
	if len(self.Dens) != 2 || names["team-work"] != "self" || names["mine"] != "local" {
		t.Fatalf("?node=self: %+v", self.Dens)
	}
	// The local node page keeps its own list.
	var loc model.DenList
	e.do("GET", "/api/v1/dens?node=local1", nil, &loc)
	if len(loc.Dens) != 2 {
		t.Fatalf("?node=local1: %+v", loc.Dens)
	}
}

// Two profiles on one relay in one team see the same den once.
func TestDensAggregateOneDenPerRelayTeam(t *testing.T) {
	e := newEnv(t)
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1"}})
	e.addProfile("a", r1, "s1")
	e.addProfile("b", r1, "s1")
	var list model.DenList
	if code, body := e.do("GET", "/api/v1/dens", nil, &list); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	n := 0
	for _, b := range list.Dens {
		if b.NodeID == "n1" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("dens %+v", list.Dens)
	}
}

// Without the relay, linked dens of this node still show from the local list.
func TestDensAggregateKeepsLinkedWhenRelayFails(t *testing.T) {
	e := newEnv(t)
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"local1"}})
	e.addProfile("p1", r1, "s1")
	e.b.links = []model.NodeLink{{ID: "l1", RelayURL: r1.srv.URL, TeamID: "t1", NodeID: "local1"}}
	r1.failDens.Store(true)
	var list model.DenList
	e.do("GET", "/api/v1/dens", nil, &list)
	if len(list.Dens) != 2 || len(list.Errors) != 1 || list.Errors[0].Error != "node did not answer" {
		t.Fatalf("%+v", list)
	}
	for _, b := range list.Dens {
		if b.Via != "local" {
			t.Fatalf("%+v", b)
		}
	}
}
