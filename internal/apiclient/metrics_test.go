package apiclient_test

import (
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestMetricsCalls(t *testing.T) {
	hub, c := recordHub(t)
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "away", Online: false})
	hub.SetNodeUsage("n1", model.NodeUsage{CPUs: 8, CPU: 1.5})
	hub.SetDenUsage(deskID, model.DenUsage{CPU: 0.5, Memory: 1 << 20})
	hub.SetHistory(deskID, model.MetricHistory{Step: 10, Points: []model.MetricPoint{{CPU: 0.25}}})
	hub.SetProcesses(deskID, model.ProcessList{Total: 3, Processes: []model.ProcessUsage{{PID: 1}, {PID: 2}, {PID: 3}}})
	ctx := ctx(t)

	list, err := c.MetricsCurrent(ctx, "")
	if err != nil || len(list.Nodes) != 1 || list.Nodes[0].Node.CPUs != 8 || len(list.Dens) != 2 || len(list.Errors) != 1 || list.Errors[0].NodeRef != "n2" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if one, err := c.MetricsCurrent(ctx, "n1"); err != nil || len(one.Errors) != 0 || len(one.Nodes) != 1 {
		t.Fatalf("?node=n1: %+v %v", one, err)
	}
	cur, err := c.NodeMetricsCurrent(ctx, "n1")
	if err != nil || cur.Node.CPU != 1.5 || len(cur.Dens) != 2 {
		t.Fatalf("node current: %+v %v", cur, err)
	}
	to := time.Unix(1_800_000_000, 0)
	h, err := c.DenMetricsHistory(ctx, "n1", deskID, to.Add(-time.Hour), to, 10)
	if err != nil || h.DenID != deskID || len(h.Points) != 1 {
		t.Fatalf("history: %+v %v", h, err)
	}
	if _, err := c.NodeMetricsHistory(ctx, "n1", time.Time{}, time.Time{}, 0); err != nil {
		t.Fatal(err)
	}
	q := hub.HistoryQueries()
	if len(q) != 2 || q[0] != "from=1799996400&step=10&to=1800000000" || q[1] != "" {
		t.Fatalf("queries %q", q)
	}
	p, err := c.DenProcesses(ctx, "n1", deskID, 2)
	if err != nil || p.Total != 3 || len(p.Processes) != 2 {
		t.Fatalf("processes: %+v %v", p, err)
	}
}

func TestMetricsOnOldNodeNeedsUpgrade(t *testing.T) {
	hub, c := recordHub(t)
	hub.SetNodeVersion("n1", "0.2.14")
	ctx := ctx(t)
	calls := map[string]func() error{
		"current": func() error { _, err := c.NodeMetricsCurrent(ctx, "n1"); return err },
		"node":    func() error { _, err := c.NodeMetricsHistory(ctx, "n1", time.Time{}, time.Time{}, 0); return err },
		"den": func() error {
			_, err := c.DenMetricsHistory(ctx, "n1", deskID, time.Time{}, time.Time{}, 0)
			return err
		},
		"processes": func() error { _, err := c.DenProcesses(ctx, "n1", deskID, 0); return err },
	}
	for name, call := range calls {
		if err := call(); !apiclient.IsNeedsUpgrade(err) || !strings.Contains(err.Error(), "metrics needs Knoll v0.2.15") {
			t.Errorf("%s on 0.2.14: %v", name, err)
		}
	}
	list, err := c.MetricsCurrent(ctx, "")
	if err != nil || len(list.Errors) != 1 || list.Errors[0].NeedsVersion != "0.2.15" {
		t.Fatalf("list: %+v %v", list, err)
	}
}

func TestMetricsRange(t *testing.T) {
	for name, want := range map[string]int{"1h": 10, "24h": 300, "7d": 1800, "30d": 7200, "1y": 86400} {
		if _, step, err := apiclient.MetricsRange(name); err != nil || step != want {
			t.Errorf("%s = %d %v", name, step, err)
		}
	}
	if _, _, err := apiclient.MetricsRange("2h"); err == nil {
		t.Fatal("2h: no error")
	}
}
