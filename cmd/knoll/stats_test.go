package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestHumanUnits(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1 KiB", 1536: "1.5 KiB", 100 << 20: "100 MiB", 3 << 30: "3 GiB"} {
		if got := humanBytes(n); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", n, got, want)
		}
	}
	for r, want := range map[float64]string{0: "0 B/s", 950: "950 B/s", 1234: "1.2 kB/s", 3_400_000: "3.4 MB/s", 2e9: "2 GB/s"} {
		if got := humanRate(r); got != want {
			t.Errorf("humanRate(%v) = %q, want %q", r, got, want)
		}
	}
}

func statsHub(t *testing.T) *apiclienttest.Hub {
	hub := newHub(t)
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "off", Kind: model.KindShell, State: model.StateStopped})
	hub.AddNode(model.NodeSummary{ID: "n2", Name: "away", Online: false})
	now := time.Now()
	hub.SetDenUsage("aaaaaaaaaaaa", model.DenUsage{At: now, CPU: 0.5, CPULimit: 1, NodeCPUs: 12,
		Memory: 100 << 20, MemoryLimit: 512 << 20, NetRxRate: 1234, NetTxRate: 300, BlockWriteRate: 4100, PIDs: 12,
		DiskRW: 1 << 30, DiskAt: &now, Notes: []model.MetricNote{{Metric: model.MetricPIDs, Text: "PIDs are host threads."}}})
	hub.SetDenUsage("bbbbbbbbbbbb", model.DenUsage{At: now, CPU: 0.25, NodeCPUs: 12, Memory: 900 << 20, MemoryLimit: 8 << 30})
	hub.SetNodeUsage("n1", model.NodeUsage{CPUs: 12, CPU: 1.5, Memory: 6 << 30, MemoryTotal: 16 << 30, DiskTotal: 500 << 30, DiskFree: 200 << 30,
		UptimeSec: 3 * 86400, OS: "linux", Dens: 2, DensCPU: 0.75, DensMemory: 1000 << 20,
		Engines: []model.EngineUsage{{ID: "docker", Dens: 2, CPU: 0.75, MemoryUsed: 1000 << 20, Images: 2 << 30}}})
	return hub
}

func TestDenStats(t *testing.T) {
	hub := statsHub(t)
	hub.SetHistory("aaaaaaaaaaaa", model.MetricHistory{Step: 300, CPULimit: 1, Points: []model.MetricPoint{
		{CPU: 0.2, CPUMax: 0.5, Memory: 100 << 20, MemoryMax: 200 << 20, NetRxRate: 1000, PIDs: 10, Disk: 1 << 30},
		{CPU: 0.4, CPUMax: 0.9, Memory: 300 << 20, MemoryMax: 300 << 20, NetRxRate: 3000, PIDs: 20, Disk: 2 << 30},
	}})
	hub.SetProcesses("aaaaaaaaaaaa", model.ProcessList{Total: 2, Processes: []model.ProcessUsage{{PID: 7, User: "knoll", Command: "python3 app.py", CPU: 0.4, Memory: 50 << 20}}})
	res := runTree(t, hub, denCommand, "stats", "dev", "--range", "24h", "--processes")
	if res.err != nil {
		t.Fatal(res.err, res.stderr)
	}
	for _, want := range []string{
		"dev (aaaaaaaaaaaa) on laptop: running",
		"50.0%  0.50 / 1  100 MiB / 512 MiB  19.5%  1.2 kB/s / 300 B/s  0 B/s / 4.1 kB/s  12    1 GiB",
		"Last 24h (step 5m, 2 points)",
		"CPU          0.30 cores (30.0%)  0.90 cores (90.0%)",
		"Memory       200 MiB             300 MiB",
		"Net rx       2 kB/s              3 kB/s",
		"PIDs         15                  20",
		"Disk (last)  2 GiB",
		"Top processes (1 of 2)",
		"7    knoll  0.40  50 MiB  python3 app.py",
		"Note (pids): PIDs are host threads.",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, res.stdout)
		}
	}
	if q := hub.HistoryQueries(); len(q) != 1 || !strings.Contains(q[0], "step=300") {
		t.Fatalf("history queries %q", q)
	}

	res = runTree(t, hub, denCommand, "stats", "dev", "--json", "--range", "1h")
	var st denStats
	if err := json.Unmarshal([]byte(res.stdout), &st); err != nil || st.Usage.CPU != 0.5 || st.Summary == nil || st.Summary.Points != 2 || st.Range != "1h" || st.Processes != nil {
		t.Fatalf("json %v: %s", err, res.stdout)
	}

	// A stopped den shows dashes and no processes.
	res = runTree(t, hub, denCommand, "stats", "off", "--processes")
	if res.err != nil || !strings.Contains(res.stdout, "off (cccccccccccc) on laptop: stopped") || !strings.Contains(res.stdout, "-      -      -") || strings.Contains(res.stdout, "Top processes") {
		t.Fatalf("stopped: %v\n%s", res.err, res.stdout)
	}
	if res := runTree(t, hub, denCommand, "stats", "dev", "--range", "2h"); res.err == nil || !strings.Contains(res.err.Error(), "unknown range") {
		t.Fatalf("bad range: %v", res.err)
	}
}

func TestDenStatsOldNode(t *testing.T) {
	hub := statsHub(t)
	hub.SetNodeVersion("n1", "0.2.14")
	res := runTree(t, hub, denCommand, "stats", "dev")
	if !apiclient.IsNeedsUpgrade(res.err) {
		t.Fatalf("old node: %v", res.err)
	}
}

func TestNodeStats(t *testing.T) {
	hub := statsHub(t)
	res := runTree(t, hub, nodeCommand, "stats", "n1")
	if res.err != nil {
		t.Fatal(res.err)
	}
	for _, want := range []string{
		"laptop: 12 CPUs, linux, up 3d",
		"CPU             1.50 cores (12.5%)",
		"Memory          6 GiB / 16 GiB",
		"Disk            200 GiB free of 500 GiB",
		"Dens            2 running",
		"Runtime docker  2 dens, 0.75 cores, 1000 MiB",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, res.stdout)
		}
	}
	res = runTree(t, hub, nodeCommand, "stats", "--json")
	var cur model.MetricsCurrent
	if err := json.Unmarshal([]byte(res.stdout), &cur); err != nil || cur.Node.CPUs != 12 || len(cur.Dens) != 3 {
		t.Fatalf("json %v: %s", err, res.stdout)
	}
}

func TestStatsList(t *testing.T) {
	hub := statsHub(t)
	res := runTree(t, hub, statsCommand)
	if res.err != nil {
		t.Fatal(res.err)
	}
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "ID") || !strings.Contains(lines[0], "NODE") ||
		!strings.HasPrefix(lines[1], "aaaaaaaaaaaa  dev   laptop") || !strings.HasPrefix(lines[2], "bbbbbbbbbbbb  desk  laptop") ||
		lines[3] != "node away (n2): node is offline" {
		t.Fatalf("stats:\n%s", res.stdout)
	}
	res = runTree(t, hub, statsCommand, "--sort", "memory")
	if lines := strings.Split(res.stdout, "\n"); !strings.HasPrefix(lines[1], "bbbbbbbbbbbb") {
		t.Fatalf("by memory:\n%s", res.stdout)
	}
	res = runTree(t, hub, statsCommand, "--json")
	var list model.MetricsList
	if err := json.Unmarshal([]byte(res.stdout), &list); err != nil || len(list.Dens) != 2 || len(list.Errors) != 1 || len(list.Nodes) != 1 {
		t.Fatalf("json %v: %s", err, res.stdout)
	}
	if res := runTree(t, hub, statsCommand, "--sort", "pids"); res.err == nil {
		t.Fatal("--sort pids: no error")
	}
}

// --watch renders again after each interval and stops on Ctrl-C. Not a
// terminal: no clear codes.
func TestWatchStats(t *testing.T) {
	old := statsInterval
	statsInterval = time.Millisecond
	t.Cleanup(func() { statsInterval = old })
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	n := 0
	err := watchStats(ctx, &out, true, func(w io.Writer) error {
		n++
		if n == 3 {
			cancel()
		}
		_, err := io.WriteString(w, "x\n")
		return err
	})
	if err != nil || n != 3 || out.String() != "x\n\nx\n\nx\n" {
		t.Fatalf("n=%d err=%v out=%q", n, err, out.String())
	}
}
