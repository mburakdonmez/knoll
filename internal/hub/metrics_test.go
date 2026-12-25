package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// metricsCalls counts GET /api/v1/metrics/current per fake node id.
var metricsCalls sync.Map

// nodeMetrics answers with one usage per den of nodeDens, with its errors.
func nodeMetrics(id string, w http.ResponseWriter, r *http.Request) {
	n, _ := metricsCalls.LoadOrStore(id, new(int64))
	metricsMu.Lock()
	*n.(*int64)++
	metricsMu.Unlock()
	rec := httptest.NewRecorder()
	nodeDens(id, rec, r)
	if rec.Code != http.StatusOK {
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
		return
	}
	var list []model.Den
	json.Unmarshal(rec.Body.Bytes(), &list)
	cur := model.MetricsCurrent{Node: model.NodeUsage{NodeID: id, CPUs: 8}, Dens: []model.DenUsage{}}
	for _, b := range list {
		cur.Dens = append(cur.Dens, model.DenUsage{DenID: b.ID, Name: b.Name, CPU: 0.25})
	}
	writeJSON(w, http.StatusOK, cur)
}

var metricsMu sync.Mutex

func metricsCallsOf(id string) int64 {
	n, ok := metricsCalls.Load(id)
	if !ok {
		return 0
	}
	metricsMu.Lock()
	defer metricsMu.Unlock()
	return *n.(*int64)
}

// Local node plus relay nodes; an old node gets no call and adds needs_version,
// a slow, offline or refusing node adds an error. A linked den shows once.
func TestMetricsAggregate(t *testing.T) {
	e := newEnv(t)
	e.h.denTimeout = 300 * time.Millisecond
	r1 := newFakeRelay(t, "s1", map[string][]string{"t1": {"n1", "local1", "slow1", "old1"}})
	r2 := newFakeRelay(t, "s2", map[string][]string{"t2": {"down2", "deny2"}})
	e.addProfile("p1", r1, "s1")
	e.addProfile("p2", r2, "s2")
	e.b.links = []model.NodeLink{{ID: "l1", RelayURL: r1.srv.URL, TeamID: "t1", NodeID: "local1"}}

	var list model.MetricsList
	if code, body := e.do("GET", "/api/v1/metrics/current", nil, &list); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	nodes := map[string]model.NodeUsageEntry{}
	for _, n := range list.Nodes {
		nodes[n.NodeRef] = n
	}
	if len(list.Nodes) != 3 || nodes["local1"].Via != "local" || nodes["local1"].Node.CPUs != 8 ||
		nodes[NodeRef("p1", "t1", "n1")].TeamName != "Team t1" || nodes[NodeRef("p1", "t1", "local1")].Via != "self" {
		t.Fatalf("nodes %+v", list.Nodes)
	}
	byName := map[string]model.DenUsageEntry{}
	for _, b := range list.Dens {
		if _, dup := byName[b.Usage.Name]; dup {
			t.Fatalf("den %q listed twice: %+v", b.Usage.Name, list.Dens)
		}
		byName[b.Usage.Name] = b
	}
	if len(list.Dens) != 3 || byName["mine"].Via != "local" || byName["team-work"].Via != "self" || byName["on-n1"].NodeID != "n1" {
		t.Fatalf("dens %+v", list.Dens)
	}
	errs := map[string]model.MetricsListError{}
	for _, x := range list.Errors {
		errs[x.NodeName] = x
	}
	if len(list.Errors) != 4 || errs["slow1"].Error != "the node did not answer in 300ms" || errs["down2"].Error != "node is offline" ||
		errs["deny2"].Error != "you may not view this node" || errs["old1"].NeedsVersion != "0.2.15" || errs["deny2"].NeedsVersion != "" {
		t.Fatalf("errors %+v", list.Errors)
	}
	if n := metricsCallsOf("old1"); n != 0 {
		t.Fatalf("old node got %d calls", n)
	}

	var one model.MetricsList
	e.do("GET", "/api/v1/metrics/current?node="+NodeRef("p1", "t1", "n1"), nil, &one)
	if len(one.Nodes) != 1 || len(one.Dens) != 1 || len(one.Errors) != 0 {
		t.Fatalf("?node=n1: %+v", one)
	}
}
