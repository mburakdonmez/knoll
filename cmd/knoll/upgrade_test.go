package main

import (
	"strings"
	"testing"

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
