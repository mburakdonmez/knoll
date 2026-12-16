package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func TestTrackerAggregates(t *testing.T) {
	clock := time.Unix(1000, 0)
	tr := newTracker([]stepSpec{
		{id: "a", label: "A", bytes: 100 << 20}, // 10 s at assumedRate
		{id: "b", label: "B", bytes: 100 << 20},
		{id: "setup", label: "Setup", secs: 20},
		{id: "a", label: "again", secs: 99}, // a repeated id keeps its first place
	})
	tr.now = func() time.Time { return clock }
	p := tr.snapshot()
	if len(p.Steps) != 3 || p.Steps[0].Weight != 25 || p.Steps[2].Weight != 50 || p.BytesTotal != 200<<20 {
		t.Fatalf("plan %+v", p)
	}
	tr.begin("a")
	tr.begin("b")
	tr.resumed("a", 50<<20) // on disk from an earlier run: no speed
	for range 10 {
		clock = clock.Add(time.Second / 2)
		tr.received("a", 2<<20)
		tr.received("b", 2<<20)
	}
	p = tr.snapshot()
	if p.Step != "A, B" || p.BytesDone != 50<<20+40<<20 {
		t.Fatalf("step %q bytes %d", p.Step, p.BytesDone)
	}
	// 4 MB every half second; the first sample is the base: 36 MB in 4.5 s.
	if p.BytesPerSec != 8<<20 {
		t.Fatalf("speed %d, want 8 MB/s", p.BytesPerSec)
	}
	if want := int64((200 - 90 + 7) / 8); p.EtaSec != want {
		t.Fatalf("eta %d, want %d", p.EtaSec, want)
	}
	if want := 25*70.0/100 + 25*20.0/100; p.Percent < want-0.01 || p.Percent > want+0.01 {
		t.Fatalf("percent %v, want %v", p.Percent, want)
	}
	// A stall: the speed falls as the window moves on.
	clock = clock.Add(4 * time.Second)
	if s := tr.snapshot().BytesPerSec; s >= 8<<20 {
		t.Fatalf("stalled speed %d", s)
	}
	tr.done("a")
	tr.done("b")
	tr.begin("setup")
	clock = clock.Add(10 * time.Second)
	p = tr.snapshot()
	if p.BytesPerSec != 0 || p.EtaSec != 0 || p.Step != "Setup" {
		t.Fatalf("after downloads: %+v", p)
	}
	if p.Percent < 74.9 || p.Percent > 75.1 { // 50 + half of setup's 50
		t.Fatalf("percent %v during setup", p.Percent)
	}
	tr.failActive()
	if p := tr.snapshot(); p.Steps[2].State != model.StepFailed || p.Step != "" {
		t.Fatalf("failed: %+v", p.Steps)
	}
}

func TestNilTracker(t *testing.T) {
	var tr *tracker
	tr.begin("x")
	tr.received("x", 1)
	tr.done("x")
	if tr.snapshot() != nil {
		t.Fatal("nil tracker has no progress")
	}
}

func TestFixDaemonJSON(t *testing.T) {
	old := `{
  "data-root": "/var/lib/knoll-engine",
  "hosts": ["unix:///run/knoll-engine.sock"],
  "runtimes": {"runsc": {"path": "/opt/knoll-engine/bin/runsc", "runtimeArgs": ["--platform=systrap"]}}
}`
	fixed, changed, err := fixDaemonJSON([]byte(old))
	if err != nil || !changed {
		t.Fatalf("changed %v err %v", changed, err)
	}
	var d struct {
		DataRoot string   `json:"data-root"`
		Hosts    []string `json:"hosts"`
		Runtimes map[string]struct {
			Path string   `json:"path"`
			Args []string `json:"runtimeArgs"`
		} `json:"runtimes"`
	}
	if err := json.Unmarshal(fixed, &d); err != nil {
		t.Fatal(err)
	}
	rs := d.Runtimes["runsc"]
	if !slices.Equal(rs.Args, runscArgs) || rs.Path != "/opt/knoll-engine/bin/runsc" || d.DataRoot != "/var/lib/knoll-engine" || len(d.Hosts) != 1 {
		t.Fatalf("fixed %s", fixed)
	}
	if again, changed, err := fixDaemonJSON(fixed); err != nil || changed || string(again) != string(fixed) {
		t.Fatalf("a fixed file must stay: changed %v err %v", changed, err)
	}
	// A new install writes the same arguments, so it needs no fix.
	fresh, _ := hostCfg().daemonJSON()
	if _, changed, err := fixDaemonJSON([]byte(fresh)); err != nil || changed {
		t.Fatalf("fresh daemon.json: changed %v err %v", changed, err)
	}
	if _, _, err := fixDaemonJSON([]byte(`{"runtimes":{}}`)); err == nil {
		t.Fatal("want an error without runsc")
	}
	// Output of a remote shell can carry warnings around the file.
	if got := string(jsonObject("warning: x\n{\"a\": {}}\nbye")); got != `{"a": {}}` {
		t.Fatalf("jsonObject = %q", got)
	}
	if !strings.Contains(fresh, "--overlay2=none") || !strings.Contains(fresh, "--allow-suid") {
		t.Fatalf("daemon.json lacks the runsc arguments:\n%s", fresh)
	}
}
