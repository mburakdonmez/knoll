package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// A node reports its version with or without "v": the confirm names it with one "v".
func TestNodeUpgradeConfirmVersions(t *testing.T) {
	for _, c := range []struct {
		version, latest, want string
	}{
		{"v0.2.25", "0.2.26", "Upgrade node box from v0.2.25 to v0.2.26?"},
		{"0.2.25", "v0.2.26", "Upgrade node box from v0.2.25 to v0.2.26?"},
		{"v0.2.26", "", "Upgrade node box from v0.2.26 to the newest version?"},
		{"v0.2.26", "0.2.26", "Upgrade node box from v0.2.26 to the newest version?"},
	} {
		hub := apiclienttest.New(t, "tok")
		n := model.NodeSummary{ID: "n1", Name: "box", Online: true, Version: c.version}
		if c.latest != "" {
			n.Update = &model.UpdateStatus{Latest: c.latest}
		}
		hub.AddNode(n)
		res := runTree(t, hub, nodeCommand, "upgrade", "box")
		if res.err == nil || !strings.Contains(res.err.Error(), c.want) {
			t.Fatalf("%s -> %q: %+v", c.version, c.latest, res)
		}
	}
}

// A relay of Knoll 0.3.1 drops waits_until and no_restart from its node list: the question uses the status of the node
// itself. The wait that the local hub keeps for an older node is only in the list.
func TestNodeUpgradeReadsTheWaitFromTheNode(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	wait, none := &model.UpdateStatus{Current: "0.3.2", WaitsUntil: &past}, &model.UpdateStatus{Current: "0.3.2"}
	for _, tt := range []struct {
		name       string
		list, node *model.UpdateStatus
		note       bool
	}{
		{"older relay", none, wait, true},
		{"older relay, no restart", none, &model.UpdateStatus{WaitsUntil: &past, NoRestart: true}, false},
		{"older node", wait, none, true},
		{"no answer", wait, nil, true},
		{"no wait", none, none, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/nodes/n1/api/v1/node" || tt.node == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(model.NodeInfo{ID: "n1", Update: tt.node})
		}))
		var b strings.Builder
		noteWaitOver(&b, nodeUpdate(context.Background(), apiclient.New(srv.URL, "tok"), &model.NodeSummary{ID: "n1", Update: tt.list}))
		srv.Close()
		if (b.Len() > 0) != tt.note {
			t.Errorf("%s: note %q", tt.name, b.String())
		}
	}
}
