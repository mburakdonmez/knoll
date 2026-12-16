package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestUsageTools(t *testing.T) {
	hub, cs, ctx := setup(t)
	now := time.Now()
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "big", Kind: model.KindShell, State: model.StateRunning})
	hub.AddDen("n1", model.Den{ID: "dddddddddddd", Name: "off", Kind: model.KindShell, State: model.StateStopped})
	hub.SetDenUsage("aaaaaaaaaaaa", model.DenUsage{At: now, CPU: 0.8, CPULimit: 2, Memory: 100 << 20,
		Notes: []model.MetricNote{{Metric: model.MetricPIDs, Text: "PIDs are host threads."}}})
	hub.SetDenUsage("cccccccccccc", model.DenUsage{At: now, CPU: 0.1, Memory: 900 << 20})
	hub.SetHistory("aaaaaaaaaaaa", model.MetricHistory{Step: 10, Points: []model.MetricPoint{{CPU: 0.2, CPUMax: 0.6}, {CPU: 0.4, CPUMax: 0.4}}})
	hub.SetProcesses("aaaaaaaaaaaa", model.ProcessList{Total: 1, Processes: []model.ProcessUsage{{PID: 9, Command: "xfwm4"}}})
	hub.SetNodeUsage("n1", model.NodeUsage{CPUs: 8, CPU: 1.2, Notes: []model.MetricNote{{Metric: model.MetricEngine, Missing: true, Text: "Linux only."}}})

	res := call(t, ctx, cs, "get_den_usage", map[string]any{"den": "desk", "range": "1h", "processes": true})
	var bu struct {
		Usage     model.DenUsage                           `json:"usage"`
		Range     string                                   `json:"range"`
		Summary   struct{ CPU struct{ Avg, Max float64 } } `json:"summary"`
		Processes *model.ProcessList                       `json:"processes"`
		Notes     []model.MetricNote                       `json:"notes"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &bu) != nil || bu.Usage.CPU != 0.8 || bu.Range != "1h" ||
		bu.Summary.CPU.Max != 0.6 || bu.Summary.CPU.Avg < 0.29 || bu.Summary.CPU.Avg > 0.31 ||
		bu.Processes == nil || bu.Processes.Processes[0].PID != 9 || len(bu.Notes) != 1 || len(bu.Usage.Notes) != 0 {
		t.Fatalf("get_den_usage: %s", text(res))
	}

	res = call(t, ctx, cs, "get_den_usage", map[string]any{"den": "off", "processes": true})
	if res.IsError || strings.Contains(text(res), "processes") || strings.Contains(text(res), "summary") {
		t.Fatalf("stopped den: %s", text(res))
	}
	res = call(t, ctx, cs, "get_den_usage", map[string]any{"den": "desk", "range": "2h"})
	if !res.IsError {
		t.Fatalf("bad range must fail: %s", text(res))
	}

	res = call(t, ctx, cs, "get_node_usage", map[string]any{"node": "n1"})
	var nu struct {
		Node      model.NodeUsage    `json:"node"`
		TopCPU    []model.DenUsage   `json:"top_cpu"`
		TopMemory []model.DenUsage   `json:"top_memory"`
		Notes     []model.MetricNote `json:"notes"`
	}
	if res.IsError || json.Unmarshal([]byte(text(res)), &nu) != nil || nu.Node.CPUs != 8 || len(nu.Notes) != 1 ||
		len(nu.TopCPU) != 2 || nu.TopCPU[0].Name != "desk" || nu.TopMemory[0].Name != "big" {
		t.Fatalf("get_node_usage: %s", text(res))
	}

	hub.SetNodeVersion("n2", "0.2.14")
	res = call(t, ctx, cs, "get_node_usage", map[string]any{"node": "n2"})
	if !res.IsError || !strings.Contains(text(res), "metrics needs Knoll v0.2.15") {
		t.Fatalf("old node: %s", text(res))
	}
}
