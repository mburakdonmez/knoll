package activity

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type disk struct {
	mu          sync.Mutex
	free, total uint64
}

func (d *disk) bytes() (uint64, uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.free, d.total
}

func (d *disk) set(free uint64) {
	d.mu.Lock()
	d.free = free
	d.mu.Unlock()
}

type fixture struct {
	t    *testing.T
	l    *Log
	clk  *clock
	disk *disk
	path string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, clk: &clock{t: time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)}, disk: &disk{free: 500, total: 1000}}
	f.path = filepath.Join(t.TempDir(), "activity.db")
	f.open()
	return f
}

func (f *fixture) open() {
	l, err := Open(Options{Path: f.path, Now: f.clk.now, DiskBytes: f.disk.bytes, PruneEvery: -1})
	if err != nil {
		f.t.Fatal(err)
	}
	f.l = l
	f.t.Cleanup(func() { l.Close() })
}

func user(email string) Caller {
	return Caller{Actor: model.ActivityActor{Kind: model.ActorUser, ID: "u-" + email, Email: email, Label: email}, Via: "relay"}
}

func (f *fixture) add(id, action string, detailed bool) {
	e := user("ana@example.com").Event(id, model.ActivityGroupCommands, action)
	e.Detailed, e.Text = detailed, action
	if detailed {
		e.Group = model.ActivityGroupInput
	}
	f.l.Add(e)
}

func (f *fixture) page(id string, q Query) model.ActivityPage {
	f.t.Helper()
	f.l.Flush()
	p, err := f.l.Query(context.Background(), id, q)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) verify(id string) model.ActivityVerify {
	f.t.Helper()
	v, err := f.l.Verify(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	db, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q, args...); err != nil {
		f.t.Fatal(err)
	}
}

const den = "0123456789ab"

func TestQueryFiltersAndPaging(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	for i := range 5 {
		f.add(den, fmt.Sprintf("exec.run.%d", i), false)
	}
	e := user("bo@example.com").Event(den, model.ActivityGroupFiles, "file.upload")
	e.Target, e.Text = "/tmp/report.pdf", "Uploaded"
	f.l.Add(e)
	f.add(den, "terminal.input", true)

	p := f.page(den, Query{Limit: 3})
	if len(p.Events) != 3 || p.Events[0].Action != "file.upload" || p.Before == 0 || p.Latest != 6 {
		t.Fatalf("first page %+v", p)
	}
	older := f.page(den, Query{Limit: 3, Before: p.Before})
	if len(older.Events) != 3 || older.Events[0].Seq != p.Before-1 {
		t.Fatalf("older page %+v", older)
	}
	if got := f.page(den, Query{Groups: []string{model.ActivityGroupFiles}}); len(got.Events) != 1 {
		t.Fatalf("group filter %+v", got)
	}
	if got := f.page(den, Query{Actor: "BO@"}); len(got.Events) != 1 {
		t.Fatalf("actor filter %+v", got)
	}
	if got := f.page(den, Query{Text: "report.pdf"}); len(got.Events) != 1 {
		t.Fatalf("search %+v", got)
	}
	if got := f.page(den, Query{After: 5}); len(got.Events) != 1 {
		t.Fatalf("after: basic only %+v", got)
	}
	// A basic den never stores detailed entries.
	if got := f.page(den, Query{Detailed: true, Groups: []string{model.ActivityGroupInput}}); len(got.Events) != 0 {
		t.Fatalf("detailed entry in basic mode %+v", got)
	}
}

func TestHashChainDetectsEditsAndRemovals(t *testing.T) {
	cases := []struct {
		name, sql string
		want      string
	}{
		{"edited", `UPDATE events SET body = knoll_test_pack(replace(knoll_activity_body(fmt, body), 'exec.run', 'exec.ran')) WHERE seq = 3`, "entry 3 was changed"},
		{"removed", `DELETE FROM events WHERE seq = 3`, "missing"},
		{"newest removed", `DELETE FROM events WHERE seq = 5`, "newest"},
		{"moved", `UPDATE events SET body = knoll_test_pack(replace(knoll_activity_body(fmt, body), '"seq":2,', '"seq":9,')) WHERE seq = 2`, "does not match"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			for range 5 {
				f.add(den, "exec.run", false)
			}
			if v := f.verify(den); !v.OK || v.Checked != 5 {
				t.Fatalf("before: %+v", v)
			}
			f.l.Close()
			f.exec(c.sql)
			f.open()
			v := f.verify(den)
			if v.OK || !strings.Contains(v.Problem, c.want) {
				t.Fatalf("after %s: %+v", c.name, v)
			}
		})
	}
}

func TestDeleteKeepsLogEntriesAndChain(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed})
	mode := model.ActivityBasic
	f.add(den, "exec.run", false)
	f.add(den, "terminal.input", true)
	if _, err := f.l.SetSettings(den, model.ActivitySettingsRequest{Mode: &mode}, user("ana@example.com")); err != nil {
		t.Fatal(err)
	}
	st, err := f.l.Delete(context.Background(), den, user("ana@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	p := f.page(den, Query{Detailed: true})
	var actions []string
	for _, e := range p.Events {
		actions = append(actions, e.Action)
	}
	if strings.Join(actions, ",") != "activity.delete,activity.mode" || st.Events != 2 {
		t.Fatalf("after delete: %v %+v", actions, st)
	}
	if p.Events[0].Details["count"] != float64(2) {
		t.Fatalf("delete entry %+v", p.Events[0])
	}
	if v := f.verify(den); !v.OK {
		t.Fatalf("verify %+v", v)
	}
	// A forged anchor (entries removed without the log's record) shows.
	f.l.Close()
	f.exec(`UPDATE chains SET anchor_hash = 'x' WHERE chain = 0`)
	f.open()
	if v := f.verify(den); v.OK {
		t.Fatalf("forged anchor passes: %+v", v)
	}
}

func TestRetentionAndCaps(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed, BasicRetentionDays: 2, DetailedRetentionDays: 1})
	f.add(den, "exec.run", false)
	f.add(den, "terminal.input", true)
	f.clk.add(36 * time.Hour)
	f.add(den, "exec.run", false)
	f.l.Housekeep()
	p := f.page(den, Query{Detailed: true})
	var basic, detailed, pruned int
	for _, e := range p.Events {
		switch {
		case e.Detailed:
			detailed++
		case e.Action == "activity.pruned":
			pruned++
		case e.Action == "exec.run":
			basic++
		}
	}
	if basic != 2 || detailed != 0 || pruned != 1 {
		t.Fatalf("after 36 h: basic %d detailed %d pruned %d", basic, detailed, pruned)
	}
	f.clk.add(24 * time.Hour)
	f.l.Housekeep()
	if v := f.verify(den); !v.OK || v.Chains[0].Removed != 1 || v.Chains[1].Removed != 1 {
		t.Fatalf("verify after retention %+v", v)
	}

	// The basic cap removes the oldest basic entries.
	one := 1
	if _, err := f.l.SetSettings(den, model.ActivitySettingsRequest{BasicMaxMB: &one}, user("ana@example.com")); err != nil {
		t.Fatal(err)
	}
	for i := range 400 {
		e := user("ana@example.com").Event(den, model.ActivityGroupCommands, "exec.run")
		e.Target, e.Text = fmt.Sprint(i), noise(4000)
		f.l.Add(e)
	}
	f.l.Flush()
	f.l.Housekeep()
	st, _ := f.l.Status(den)
	if st.BasicBytes > mb || st.BasicBytes < mb/2 {
		t.Fatalf("basic bytes after the cap: %d", st.BasicBytes)
	}
	if v := f.verify(den); !v.OK {
		t.Fatalf("verify after the cap %+v", v)
	}
}

func TestConcurrentBasicCapsDoNotPruneTwice(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	payload := noise(4000)
	for i := range 800 {
		e := user("ana@example.com").Event(den, model.ActivityGroupCommands, "exec.run")
		e.Target, e.Text = fmt.Sprint(i), payload
		f.l.Add(e)
		if (i+1)%100 == 0 {
			f.l.Flush()
		}
	}

	f.l.mu.Lock()
	f.l.dens[den].settings.BasicMaxMB = 1
	f.l.mu.Unlock()
	before, err := f.l.Status(den)
	if err != nil || before.BasicBytes <= 2*mb {
		t.Fatalf("fixture must hold more than two caps of entries: %d bytes, %v", before.BasicBytes, err)
	}

	// Hold the writer until both checks have reached it. With an outside
	// query, both checks can plan a removal from the same starting entries.
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- f.l.do(func(*sql.Tx) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			f.l.applyCaps(map[string]bool{den: true})
			done <- struct{}{}
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(f.l.ops) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(f.l.ops) < 2 {
		t.Fatal("both cap checks must reach the writer")
	}
	unblock()
	if err := <-writerDone; err != nil {
		t.Fatal(err)
	}
	<-done
	<-done

	after, err := f.l.Status(den)
	if err != nil || after.BasicBytes < mb*8/10 || after.BasicBytes > mb {
		t.Fatalf("basic log after two cap checks = %d bytes, %v; want around 90%% of the cap", after.BasicBytes, err)
	}
	if v := f.verify(den); !v.OK {
		t.Fatalf("verify after the cap: %+v", v)
	}
}

func TestDetailedCapAndDiskGuardPause(t *testing.T) {
	f := newFixture(t)
	one := 1
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed, DetailedMaxMB: one})
	for range 200 {
		e := user("ana@example.com").Event(den, model.ActivityGroupInput, "terminal.input")
		e.Detailed, e.Details = true, map[string]any{"text": noise(8000)}
		f.l.Add(e)
	}
	f.l.Flush()
	f.l.Housekeep()
	st, _ := f.l.Status(den)
	if st.Paused != model.ActivityPausedCap || st.Capturing || f.l.Detailed(den) || !strings.Contains(st.PausedMessage, "cap") {
		t.Fatalf("cap: %+v", st)
	}
	before := st.DetailedBytes
	f.add(den, "terminal.input", true)
	f.l.Flush()
	if st, _ = f.l.Status(den); st.DetailedBytes != before {
		t.Fatalf("detailed entry written while paused")
	}
	// A bigger cap resumes it.
	ten := 10
	if st, _ = f.l.SetSettings(den, model.ActivitySettingsRequest{DetailedMaxMB: &ten}, user("ana@example.com")); st.Paused != "" || !st.Capturing {
		t.Fatalf("after a bigger cap: %+v", st)
	}

	// Less than 5 % free disk pauses it.
	f.disk.set(40)
	f.l.Housekeep()
	if st, _ = f.l.Status(den); st.Paused != model.ActivityPausedDisk || st.DiskFreePct != 4 {
		t.Fatalf("disk low: %+v", st)
	}
	f.disk.set(400)
	f.l.Housekeep()
	if st, _ = f.l.Status(den); st.Paused != "" {
		t.Fatalf("disk ok again: %+v", st)
	}
	var actions []string
	for _, e := range f.page(den, Query{Groups: []string{model.ActivityGroupLog}}).Events {
		actions = append(actions, e.Action)
	}
	if strings.Join(actions, ",") != "activity.resumed,activity.paused,activity.resumed,activity.settings,activity.paused" {
		t.Fatalf("log entries %v", actions)
	}
}

func TestDeletedDenKeptSevenDays(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "link-1", nil)
	f.add(den, "exec.run", false)
	f.l.MarkDeleted(den)
	f.clk.add(6 * 24 * time.Hour)
	f.l.Housekeep()
	if link, _, ok := f.l.Scope(den); !ok || link != "link-1" {
		t.Fatal("log gone before 7 days")
	}
	f.clk.add(2 * 24 * time.Hour)
	f.l.Housekeep()
	if f.l.Known(den) {
		t.Fatal("log kept after 7 days")
	}
}

func TestSettingsValidationAndDefaults(t *testing.T) {
	f := newFixture(t)
	bad := "loud"
	zero := 0
	if _, err := f.l.SetDefaults(model.ActivitySettingsRequest{Mode: &bad}); err == nil {
		t.Fatal("bad mode accepted")
	}
	if _, err := f.l.SetDefaults(model.ActivitySettingsRequest{BasicMaxMB: &zero}); err == nil {
		t.Fatal("zero cap accepted")
	}
	det := model.ActivityDetailed
	if _, err := f.l.SetDefaults(model.ActivitySettingsRequest{Mode: &det}); err != nil {
		t.Fatal(err)
	}
	f.l.Register(den, "b1", "", nil)
	if f.l.Mode(den) != model.ActivityDetailed {
		t.Fatal("new den ignores the node default")
	}
	f.l.Close()
	f.open()
	if f.l.Defaults().Mode != model.ActivityDetailed || f.l.Mode(den) != model.ActivityDetailed {
		t.Fatal("defaults lost after a restart")
	}
}

func TestExportFormats(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.add(den, "exec.run", false)
	f.add(den, "exec.run", false)
	f.l.Flush()
	var jb, cb bytes.Buffer
	if err := f.l.Export(context.Background(), den, Query{}, "jsonl", &jb); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(jb.String()), "\n")
	var first model.ActivityEvent
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || first.Seq != 1 || first.Hash == "" {
		t.Fatalf("jsonl %q", jb.String())
	}
	if err := f.l.Export(context.Background(), den, Query{}, "csv", &cb); err != nil {
		t.Fatal(err)
	}
	if rows := strings.Count(cb.String(), "\n"); rows != 3 || !strings.HasPrefix(cb.String(), "seq,time,group,action") {
		t.Fatalf("csv %q", cb.String())
	}
}

func TestWaitWakesOnNewEntry(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	done := make(chan struct{})
	go func() {
		f.l.Wait(context.Background(), den, 0, 5*time.Second)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	f.add(den, "exec.run", false)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Wait did not wake")
	}
}

func TestLabels(t *testing.T) {
	cases := map[string]model.ActivityActor{
		"ana@example.com":                 {Kind: model.ActorUser, Email: "ana@example.com", Client: "ui"},
		"CLI via ana@example.com":         {Kind: model.ActorUser, Email: "ana@example.com", Client: "cli"},
		"MCP via ana@example.com":         {Kind: model.ActorUser, Email: "ana@example.com", Client: "mcp"},
		"agent:codex via ana@example.com": {Kind: model.ActorUser, Email: "ana@example.com", Client: "mcp", Agent: "codex"},
		"token ci (ana@example.com)":      {Kind: model.ActorUser, Email: "ana@example.com", Token: "ci"},
		"Local user":                      {Kind: model.ActorLocal, Client: "ui"},
		"MCP (local)":                     {Kind: model.ActorLocal, Client: "mcp"},
		"node":                            {Kind: model.ActorNode},
		"relay for ana@example.com":       {Kind: model.ActorRelay, Email: "ana@example.com"},
		"agent:claude-code via u-1":       {Kind: model.ActorUser, ID: "u-1", Agent: "claude-code"},
		"agent:claude-code (local)":       {Kind: model.ActorLocal, Agent: "claude-code"},
		"hub (local)":                     {Kind: model.ActorLocal, Client: "hub"},
		"hub via ana@example.com":         {Kind: model.ActorUser, Email: "ana@example.com", Client: "hub"},
	}
	for want, a := range cases {
		if got := Label(a); got != want {
			t.Errorf("Label(%+v) = %q, want %q", a, got, want)
		}
	}
	if CleanClient("Claude Code") != "" || CleanClient("Claude-Code") != "claude-code" || CleanClient(strings.Repeat("a", 41)) != "" {
		t.Error("CleanClient")
	}
}
