package activity

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// stepLimit ends a step that waits for something that does not come.
const stepLimit = 30 * time.Second

func randomText(rnd *rand.Rand, n int) string {
	var sb strings.Builder
	for sb.Len() < n {
		fmt.Fprintf(&sb, "%016x", rnd.Uint64())
	}
	return sb.String()[:n]
}

// fill adds n entries with text bytes of random text: a third is detailed, a tenth is of the log chain.
func (f *fixture) fill(n, text int) {
	rnd := rand.New(rand.NewPCG(1, uint64(n)))
	for i := range n {
		e := user([]string{"ana@example.com", "bo@example.com"}[i/7%2]).Event(den, model.ActivityGroupCommands, "exec.run")
		switch {
		case i%3 == 0:
			e.Group, e.Action, e.Detailed = model.ActivityGroupInput, "terminal.input", true
		case i%10 == 1:
			e.Group, e.Action = model.ActivityGroupLog, "activity.test"
		case i%10 == 2:
			e.Group, e.Action = model.ActivityGroupFiles, "file.upload"
			e.Details = map[string]any{"path": "/tmp/<a>&b", "bytes": i}
		}
		e.Session, e.Text = fmt.Sprint("s", i%4), randomText(rnd, text)+"\n\"quoted\", ü"
		f.l.Add(e)
		if i%1000 == 999 {
			f.l.Flush() // the queue drops detailed entries when it is full
		}
	}
	f.l.Flush()
}

// want is the export of q, built from the pages of Query.
func (f *fixture) want(q Query, format string) string {
	f.t.Helper()
	q.Limit = maxLimit
	var evs []model.ActivityEvent
	for {
		p := f.page(den, q)
		evs = append(evs, p.Events...)
		if p.Before == 0 {
			break
		}
		q.Before = p.Before
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	cw := csv.NewWriter(&out)
	if format == "csv" {
		_ = cw.Write(strings.Split("seq,time,group,action,detailed,actor,via,ip,session,target,result,error,text,details,hash", ","))
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		if format != "csv" {
			_ = enc.Encode(e)
			continue
		}
		details := ""
		if len(e.Details) > 0 {
			raw, _ := json.Marshal(e.Details)
			details = string(raw)
		}
		_ = cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.Time.Format(time.RFC3339Nano), e.Group, e.Action, strconv.FormatBool(e.Detailed),
			e.Actor.Label, e.Via, e.IP, e.Session, e.Target, e.Result, e.Error, e.Text, details, e.Hash})
	}
	cw.Flush()
	return out.String()
}

// A log of many pages exports the same bytes as one read of it, with each filter.
func TestExportOfManyPages(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed})
	start := f.clk.now()
	f.fill(700, 20)
	f.clk.add(time.Hour)
	f.fill(20, 40<<10)
	f.fill(2, 600<<10) // more than one page of bytes each
	f.clk.add(time.Hour)
	f.fill(600, 20)
	for name, q := range map[string]Query{
		"basic":    {},
		"detailed": {Detailed: true},
		"floor":    {Detailed: true, Floor: 400},
		"since":    {Since: start.Add(time.Minute)},
		"until":    {Detailed: true, Until: start.Add(time.Minute)},
		"group":    {Groups: []string{model.ActivityGroupFiles, model.ActivityGroupLog}},
		"actor":    {Detailed: true, Actor: "bo@"},
		"session":  {Detailed: true, Session: "s3"},
		"text":     {Detailed: true, Text: "FILE.UPLOAD"},
		"nothing":  {Session: "none"},
	} {
		for _, format := range []string{"jsonl", "csv"} {
			if format == "csv" && name != "detailed" && name != "nothing" {
				continue // the filters do not depend on the format
			}
			want := f.want(q, format)
			var got bytes.Buffer
			q.Before, q.After = 5, 3 // an export does not use them
			if err := f.l.Export(context.Background(), den, q, format, &got); err != nil {
				t.Fatalf("%s %s: %v", name, format, err)
			}
			q.Before, q.After = 0, 0
			if got.String() != want {
				t.Errorf("%s %s: %d bytes, want %d", name, format, got.Len(), len(want))
			}
		}
	}
}

// gate is the output of an export. It accepts some writes, and holds the next one until open.
type gate struct {
	bytes.Buffer
	accept  int
	reached chan struct{}
	open    chan struct{}
}

func (g *gate) Write(p []byte) (int, error) {
	if g.accept == 0 {
		close(g.reached)
		<-g.open
	}
	g.accept--
	return g.Buffer.Write(p)
}

// exportWhile starts an export, runs during in the write after the first accept writes, and gives the result.
// JSON Lines has one write for each entry.
func (f *fixture) exportWhile(q Query, format string, accept int, during func()) (string, error) {
	f.t.Helper()
	g := &gate{accept: accept, reached: make(chan struct{}), open: make(chan struct{})}
	res := make(chan error, 1)
	go func() { res <- f.l.Export(context.Background(), den, q, format, g) }()
	release := sync.OnceFunc(func() { close(g.open) })
	defer release()
	select {
	case <-g.reached:
	case err := <-res:
		f.t.Fatalf("the export ended before the write: %v", err)
	case <-time.After(stepLimit):
		f.t.Fatal("the export does not come to the write")
	}
	during()
	release()
	err := within(f.t, "the end of the export", res)
	return g.String(), err
}

func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(stepLimit):
		t.Fatalf("timed out: %s", what)
		panic("unreachable")
	}
}

// During a write, an export has no database connection. Entries that come then are not in it.
func TestExportHoldsNothingDuringAWrite(t *testing.T) {
	for _, format := range []string{"jsonl", "csv"} {
		f := newFixture(t)
		f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed})
		f.fill(1300, 200)
		q := Query{Detailed: true}
		want := f.want(q, format)
		got, err := f.exportWhile(q, format, 0, func() {
			if n := f.l.db.Stats().InUse; n != 0 {
				t.Errorf("%s: the export holds %d connections", format, n)
			}
			f.fill(1300, 200)
		})
		if err != nil || got != want {
			t.Errorf("%s: %d bytes, want %d, err %v", format, len(got), len(want), err)
		}
	}
}

// An export ends with an error when entries go that it did not read yet, and only then.
func TestRemovalDuringAnExport(t *testing.T) {
	const day = 24 * time.Hour
	detailed := &model.ActivitySettings{Mode: model.ActivityDetailed}
	pass := func(d time.Duration) func(*fixture) {
		return func(f *fixture) { f.clk.add(d); f.l.Housekeep() }
	}
	oldAndNew := func(f *fixture) {
		f.fill(300, 20)
		f.clk.add(20 * day)
		f.fill(1300, 20)
	}
	all := func(f *fixture) { f.fill(1600, 20) }
	removeLog := func(f *fixture) {
		if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
			f.t.Fatal(err)
		}
	}
	mine := func(f *fixture, n int) {
		for range n {
			e := user("ana@example.com").Event(den, model.ActivityGroupFiles, "file.upload")
			e.Session = "mine"
			f.l.Add(e)
		}
	}
	for _, tt := range []struct {
		name string
		fill func(*fixture)
		q    Query
		do   func(*fixture)
		cut  bool
	}{
		{"retention of entries that were read", oldAndNew, Query{}, pass(11 * day), false},
		{"retention of entries that were not read", all, Query{}, pass(31 * day), true},
		{"retention of a chain that is not in the export", all, Query{}, pass(8 * day), false},
		{"retention of one chain of the export", all, Query{Detailed: true}, pass(8 * day), true},
		{"retention of entries that the filter leaves out", func(f *fixture) {
			mine(f, 500)
			f.fill(300, 20)
			f.clk.add(20 * day)
			mine(f, 700)
			f.l.Flush()
		}, Query{Session: "mine"}, pass(11 * day), false},
		{"size cap", func(f *fixture) { f.fill(1600, 3000) }, Query{}, func(f *fixture) {
			if _, err := f.l.SetSettings(den, model.ActivitySettingsRequest{BasicMaxMB: new(1)}, NodeCaller()); err != nil {
				f.t.Fatal(err)
			}
		}, true},
		{"delete of the log", all, Query{}, removeLog, true},
		{"delete of the log after the last read", func(f *fixture) { f.fill(100, 20) }, Query{}, removeLog, false},
		{"end of the log of a deleted den", all, Query{}, func(f *fixture) {
			f.l.MarkDeleted(den)
			f.clk.add(8 * day)
			f.l.Housekeep()
			if f.l.Known(den) {
				f.t.Fatal("the log is still there")
			}
		}, true},
		{"new log with the same den id", all, Query{}, func(f *fixture) {
			f.l.MarkDeleted(den)
			if err := f.l.Register(den, "b2", "", detailed); err != nil {
				f.t.Fatal(err)
			}
			f.clk.add(time.Second)
			all(f)
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", detailed)
			tt.fill(f)
			want := f.want(tt.q, "jsonl")
			got, err := f.exportWhile(tt.q, "jsonl", 0, func() { tt.do(f) })
			switch {
			case !tt.cut && (err != nil || got != want):
				t.Errorf("%d bytes, want %d, err %v", len(got), len(want), err)
			case tt.cut && !errors.Is(err, errRemoved):
				t.Errorf("err %v, want %v", err, errRemoved)
			case tt.cut && !strings.HasPrefix(want, got):
				t.Error("the cut export is not a start of the full one")
			}
		})
	}
}

// A removal of entries that the export read, also in a later page, does not end it.
func TestRemovalOfReadPages(t *testing.T) {
	const day = 24 * time.Hour
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.fill(1350, 20) // 900 basic entries: all of page 1 and most of page 2
	f.clk.add(20 * day)
	kept := f.clk.now()
	f.fill(1350, 20)
	want := f.want(Query{}, "jsonl")
	got, err := f.exportWhile(Query{}, "jsonl", 950, func() {
		f.clk.add(11 * day)
		f.l.Housekeep()
		if st, err := f.l.Status(den); err != nil || st.Oldest == nil || st.Oldest.Before(kept) {
			t.Errorf("retention did not remove the old entries: %+v, %v", st, err)
		}
	})
	if err != nil || got != want {
		t.Errorf("%d bytes, want %d, err %v", len(got), len(want), err)
	}
}

// Writes, retention and the size cap work during long reads.
func TestWritesDuringLongReads(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
	f.add(den, "exec.run", false)
	f.l.Flush()
	for range f.l.db.Stats().MaxOpenConnections {
		rows, err := f.l.db.Query(`SELECT seq FROM events`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
	}
	done := make(chan error, 1)
	go func() {
		f.add(den, "exec.run", false)
		if err := f.l.Register("ba9876543210", "b2", "", nil); err != nil {
			done <- err
			return
		}
		failed := errors.New("failed on purpose")
		if err := f.l.do(func(*sql.Tx) error { return failed }); !errors.Is(err, failed) {
			done <- fmt.Errorf("a failed write gives %v", err)
			return
		}
		basic := func() chainState {
			f.l.mu.RLock()
			defer f.l.mu.RUnlock()
			return f.l.dens[den].chains[chainBasic]
		}
		f.fill(1000, 4000)
		full := basic()
		f.l.Housekeep()
		if s := basic(); full.bytes <= mb || s.bytes > mb || s.count == 0 {
			done <- fmt.Errorf("the size cap: %d bytes before, %d bytes after", full.bytes, s.bytes)
			return
		}
		f.clk.add(31 * 24 * time.Hour)
		f.add(den, "exec.run", false)
		f.l.Housekeep()
		if s := basic(); s.count != 1 {
			done <- fmt.Errorf("%d entries after retention, want 1", s.count)
			return
		}
		f.l.MarkDeleted(den)
		if !f.l.Deleted(den) || !f.l.Known("ba9876543210") {
			done <- errors.New("the state after the writes is wrong")
			return
		}
		done <- nil
	}()
	if err := within(t, "the writes during long reads", done); err != nil {
		t.Fatal(err)
	}
}

// The writer and the housekeeping do not wait for the connection of each other.
func TestWritesDuringHousekeeping(t *testing.T) {
	t.Run("a long read of the housekeeping", func(t *testing.T) {
		f := newFixture(t)
		f.l.Register(den, "b1", "", nil)
		f.add(den, "exec.run", false)
		f.l.Flush()
		rows, err := f.l.hdb.Query(`SELECT seq FROM events`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		done := make(chan error, 1)
		go func() {
			f.add(den, "exec.run", false)
			f.l.Flush()
			err := f.l.Register("ba9876543210", "b2", "", nil)
			f.l.MarkDeleted(den)
			done <- err
		}()
		if err := within(t, "the writes during a read of the housekeeping", done); err != nil {
			t.Fatal(err)
		}
		if p := f.page(den, Query{}); len(p.Events) != 2 || !f.l.Deleted(den) || !f.l.Known("ba9876543210") {
			t.Errorf("the state after the writes is wrong: %+v", p)
		}
	})
	t.Run("a long write", func(t *testing.T) {
		f := newFixture(t)
		f.l.Register(den, "b1", "", nil)
		f.add(den, "exec.run", false)
		f.l.Flush()
		tx, err := f.l.wdb.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE dens SET name = 'b3'`); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.l.retain(den, Defaults, f.clk.now()) // nothing to remove: only the reads
			f.l.trimBasic("ba9876543210", 1)
		}()
		within(t, "the reads of the housekeeping during a write", done)
	})
}

// The queries of an export use the order of an index with each filter: no page reads or sorts the rest of the log.
func TestExportQueryPlans(t *testing.T) {
	f := newFixture(t)
	now := f.clk.now()
	for name, q := range map[string]Query{
		"basic":   {},
		"all":     {Detailed: true},
		"since":   {Since: now},
		"range":   {Since: now, Until: now},
		"group":   {Groups: []string{"files", "log"}},
		"session": {Session: "s1"},
		"actor":   {Actor: "ana"},
		"filters": {Detailed: true, Since: now, Until: now, Groups: []string{"files"}, Session: "s1", Actor: "ana", Text: "x"},
	} {
		x := newExportReader(f.l.db, den, q)
		x.q.After, x.q.Before = 500, 1000
		plan := func(query string, args []any) string {
			rows, err := f.l.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var steps []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				steps = append(steps, detail)
			}
			return strings.Join(steps, "; ")
		}
		check := func(what, got, want string) {
			if !strings.Contains(got, want) || strings.Contains(got, "TEMP B-TREE") {
				t.Errorf("%s: %s uses %q, want %q and no sort", name, what, got, want)
			}
		}
		check("a page", plan(x.pageQuery()), "PRIMARY KEY (den=? AND seq>? AND seq<?)")
		check("the next entry of a chain", plan(x.nextQuery(chainBasic)), "events_chain (den=? AND chain=? AND cseq>?)")
	}
}

// A page has a limit of entries and of bytes, and a large entry has a page of its own.
func TestExportPageLimits(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{Mode: model.ActivityDetailed})
	f.fill(1100, 20)
	f.fill(40, 40<<10)
	f.fill(2, 600<<10)
	x := newExportReader(f.l.db, den, Query{Detailed: true})
	n, large := 0, 0
	for more := true; more; {
		var page []storedEvent
		var err error
		if page, more, err = x.page(context.Background()); err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, s := range page {
			size += len(s.body)
		}
		if len(page) > exportRows || size > exportBytes && len(page) != 1 {
			t.Errorf("a page has %d entries with %d bytes", len(page), size)
		}
		if size > exportBytes {
			large++
		}
		n += len(page)
	}
	if n != 1142 || large != 2 {
		t.Errorf("%d entries, %d large pages", n, large)
	}
}
