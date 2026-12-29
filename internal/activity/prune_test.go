package activity

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/mburakdonmez/knoll/internal/model"
)

// txHook gets the steps of the transactions of the writer (see fixture.hook).
var txHook atomic.Pointer[func(step, action string, size int64)]

func init() {
	sqlite.MustRegisterScalarFunction("knoll_test_hook", 3, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if fn := txHook.Load(); fn != nil {
			step, _ := args[0].(string)
			action, _ := args[1].(string)
			size, _ := args[2].(int64)
			(*fn)(step, action, size)
		}
		return nil, nil
	})
}

// hook calls fn in the writer, before the commit: "insert" and "delete" for each entry, and "save" one time at the
// end of each transaction that changes entries.
func (f *fixture) hook(fn func(step, action string, size int64)) {
	f.t.Helper()
	f.exec(`CREATE TRIGGER test_insert AFTER INSERT ON events BEGIN SELECT knoll_test_hook('insert', NEW.action, NEW.size); END;
		CREATE TRIGGER test_delete AFTER DELETE ON events BEGIN SELECT knoll_test_hook('delete', OLD.action, OLD.size); END;
		CREATE TRIGGER test_save AFTER UPDATE ON chains WHEN NEW.chain = 2 BEGIN SELECT knoll_test_hook('save', '', 0); END;`)
	txHook.Store(&fn)
	f.t.Cleanup(func() { txHook.Store(nil) })
}

// until waits for a state that another goroutine makes.
func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(stepLimit); !ok(); runtime.Gosched() {
		if time.Now().After(end) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

// holdWriter stops the writer until the caller calls the result.
func (f *fixture) holdWriter() (release func()) {
	running, open := make(chan struct{}), make(chan struct{})
	go f.l.do(func(*sql.Tx) error {
		close(running)
		<-open
		return nil
	})
	<-running
	release = sync.OnceFunc(func() { close(open) })
	f.t.Cleanup(release)
	return release
}

// holdConns takes all connections of db until the caller calls the result.
func (f *fixture) holdConns(db *sql.DB) (release func()) {
	f.t.Helper()
	var conns []*sql.Conn
	for range db.Stats().MaxOpenConnections {
		c, err := db.Conn(context.Background())
		if err != nil {
			f.t.Fatal(err)
		}
		conns = append(conns, c)
	}
	release = sync.OnceFunc(func() {
		for _, c := range conns {
			c.Close()
		}
	})
	f.t.Cleanup(release)
	return release
}

// entries adds n entries of a group that is not detailed, with text bytes of random text.
func (f *fixture) entries(n int, group string, text int) {
	rnd := rand.New(rand.NewPCG(2, uint64(n)))
	for range n {
		e := user("ana@example.com").Event(den, group, "test.entry")
		e.Text = randomText(rnd, text)
		f.l.Add(e)
	}
	f.l.Flush()
}

func background(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}

func (f *fixture) retain() { f.l.retain(den) }

// removals gives the number of the entries about removals, and the sum of their counts.
func (f *fixture) removals(action string) (entries int, count int64) {
	f.t.Helper()
	q := Query{Groups: []string{model.ActivityGroupLog}, Limit: maxLimit}
	for {
		p := f.page(den, q)
		for _, e := range p.Events {
			if e.Action == action {
				entries++
				n, _ := e.Details["count"].(float64)
				count += int64(n)
			}
		}
		if p.Before == 0 {
			return entries, count
		}
		q.Before = p.Before
	}
}

func (f *fixture) verified() model.ActivityVerify {
	f.t.Helper()
	v := f.verify(den)
	if !v.OK {
		f.t.Fatalf("verify: %s", v.Problem)
	}
	return v
}

// atCap checks that a log with a cap of 1 MB kept about 90 % of it.
func (f *fixture) atCap(what string, bytes int64) {
	f.t.Helper()
	if bytes > mb || bytes < mb*85/100 {
		f.t.Errorf("%s: the basic log has %d bytes, want about %d", what, bytes, mb*9/10)
	}
}

// The entry about the new cap starts a cap check of the housekeeping, next to the one of SetSettings.
func TestLowerCapKeepsTheNewestEntries(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(4000, model.ActivityGroupCommands, 800)
	ids := map[string]bool{den: true}
	kick := f.l.kickCh()
	select {
	case <-kick: // of the entries
	default:
	}
	release := f.holdConns(f.l.hdb)
	waits := f.l.hdb.Stats().WaitCount
	housekeeping := background(func() {
		<-kick
		f.l.applyCaps(ids)
	})
	var st model.ActivityStatus
	var err error
	set := background(func() {
		st, err = f.l.SetSettings(den, model.ActivitySettingsRequest{BasicMaxMB: new(1)}, NodeCaller())
	})
	until(t, "both cap checks wait for the database", func() bool { return f.l.hdb.Stats().WaitCount == waits+2 })
	release()
	within(t, "the change of the settings", set)
	within(t, "the housekeeping", housekeeping)
	if err != nil {
		t.Fatal(err)
	}
	f.atCap("the answer", st.BasicBytes)
	if st, err = f.l.Status(den); err != nil {
		t.Fatal(err)
	}
	f.atCap("the end", st.BasicBytes)
	v := f.verified()
	if _, n := f.removals("activity.pruned"); n != v.Chains[chainBasic].Removed || v.Chains[chainLog].Removed != 0 {
		t.Errorf("the log records %d removed entries: %+v", n, v.Chains)
	}
}

func TestTwoCapChecksRemoveOnce(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
	f.entries(700, model.ActivityGroupCommands, 4000)
	release := f.holdWriter()
	check := func() { f.l.applyCaps(map[string]bool{den: true}) }
	one := background(check)
	until(t, "the first removal waits for the writer", func() bool { return len(f.l.ops) == 1 })
	two := background(check)
	until(t, "the second removal waits for the writer", func() bool { return len(f.l.ops) == 2 })
	release()
	within(t, "the first check", one)
	within(t, "the second check", two)
	st, err := f.l.Status(den)
	if err != nil {
		t.Fatal(err)
	}
	f.atCap("two checks", st.BasicBytes)
	v := f.verified()
	if entries, n := f.removals("activity.pruned"); entries != 1 || n != v.Chains[chainBasic].Removed {
		t.Errorf("%d entries record %d removed entries: %+v", entries, n, v.Chains)
	}
}

// The size and the entries of a cap check come from one state, also when a removal commits after the check started.
func TestCapCheckUsesOneState(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
	f.entries(4000, model.ActivityGroupCommands, 800)
	release := f.holdConns(f.l.hdb)
	waits := f.l.hdb.Stats().WaitCount
	check := background(func() { f.l.applyCaps(map[string]bool{den: true}) })
	until(t, "the check waits for the database", func() bool { return f.l.hdb.Stats().WaitCount == waits+1 })
	if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
		t.Fatal(err)
	}
	f.entries(500, model.ActivityGroupCommands, 800)
	release()
	within(t, "the check", check)
	if v := f.verified(); v.Chains[chainBasic].Last-v.Chains[chainBasic].Removed != 500 {
		t.Errorf("the check removed entries of a log below its cap: %+v", v.Chains)
	}
}

func TestTwoRetentionChecksRemoveOnce(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name string
		// start starts a first check, and gives a function that lets it continue, and the number of removals that
		// wait for the writer when the second one waits too.
		start func(f *fixture, check func()) (first <-chan struct{}, release func(), queued int)
	}{
		{"before the removal of the other", func(f *fixture, check func()) (<-chan struct{}, func(), int) {
			release := f.holdWriter()
			return background(check), release, 2
		}},
		{"during the removal of the other", func(f *fixture, check func()) (<-chan struct{}, func(), int) {
			reached, open := make(chan struct{}), make(chan struct{})
			wait := sync.OnceFunc(func() {
				close(reached)
				<-open
			})
			f.hook(func(step, _ string, _ int64) {
				if step == "save" {
					wait()
				}
			})
			release := sync.OnceFunc(func() { close(open) })
			f.t.Cleanup(release)
			first := background(check)
			within(f.t, "the removal", reached)
			return first, release, 1
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			f.entries(10, model.ActivityGroupCommands, 20)
			f.clk.add(20 * day)
			f.entries(30, model.ActivityGroupCommands, 20)
			f.clk.add(11 * day)
			check := func() { f.retain() }
			first, release, queued := tt.start(f, check)
			second := background(check)
			until(t, "the removals wait for the writer", func() bool { return len(f.l.ops) == queued })
			release()
			within(t, "the first check", first)
			within(t, "the second check", second)
			v := f.verified()
			if entries, n := f.removals("activity.pruned"); entries != 1 || n != 10 || v.Chains[chainBasic].Removed != 10 {
				t.Errorf("%d entries record %d removed entries: %+v", entries, n, v.Chains)
			}
		})
	}
}

// Retention removes only a prefix. A wrong time of one entry does not remove a newer entry, and does not keep old ones.
func TestRetentionWithWrongTimes(t *testing.T) {
	for _, tt := range []struct {
		name string
		ages []int // days, in the order of the chain
		want int64 // removed entries
	}{
		{"right times", []int{40, 35, 20, 1}, 2},
		{"an old time between new entries", []int{2, 2, 400, 1}, 0},
		{"an old time after the first new entry", []int{40, 40, 2, 400, 1}, 2},
		{"a time in the future between old entries", []int{40, -4000, 40, 1}, 3},
		{"a time in the future after the old entries", []int{40, 40, -4000, 1}, 2},
		{"only a time in the future", []int{-4000}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			for _, age := range tt.ages {
				e := user("ana@example.com").Event(den, model.ActivityGroupCommands, "exec.run")
				e.Time = f.clk.now().Add(-time.Duration(age) * 24 * time.Hour)
				f.l.Add(e)
			}
			for range 2 { // the second one finds nothing
				f.l.Housekeep()
				if v := f.verified(); v.Chains[chainBasic].Removed != tt.want {
					t.Errorf("%d entries removed, want %d", v.Chains[chainBasic].Removed, tt.want)
				}
			}
		})
	}
}

// A delete of an empty log is an action of a user: the log has an entry of it, and stays correct.
func TestDeleteOfAnEmptyLog(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.add(den, "exec.run", false)
	for range 2 {
		if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
			t.Fatal(err)
		}
		f.verified()
	}
	var counts []any
	for _, e := range f.page(den, Query{}).Events {
		counts = append(counts, e.Details["count"])
	}
	if !slices.Equal(counts, []any{0.0, 1.0}) {
		t.Errorf("counts of the delete entries: %v", counts)
	}
}

// A removal writes one entry, and deletes the rows in many transactions. Other writes run between them.
func TestLargeRemoval(t *testing.T) {
	const maxRows, maxBytes = 100, 1 << 20
	for _, tt := range []struct {
		name, action  string
		entries, text int
		remove        func(f *fixture) error
	}{
		{"size cap", "activity.pruned", 6000, 800, func(f *fixture) error {
			st, err := f.l.SetSettings(den, model.ActivitySettingsRequest{BasicMaxMB: new(1)}, NodeCaller())
			f.atCap("the answer", st.BasicBytes)
			return err
		}},
		{"retention", "activity.pruned", 6000, 20, func(f *fixture) error {
			f.clk.add(31 * 24 * time.Hour)
			f.retain()
			return nil
		}},
		{"retention of large entries", "activity.pruned", 60, 100 << 10, func(f *fixture) error {
			f.clk.add(31 * 24 * time.Hour)
			f.retain()
			return nil
		}},
		{"delete", "activity.delete", 6000, 20, func(f *fixture) error {
			st, err := f.l.Delete(context.Background(), den, NodeCaller())
			if st.BasicBytes > 100<<10 {
				err = fmt.Errorf("the log has %d bytes after the delete: %w", st.BasicBytes, err)
			}
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			f.entries(tt.entries, model.ActivityGroupCommands, tt.text)
			// The first delete of each transaction adds an entry. The writer writes it after this transaction, so the
			// deletes before it are one transaction. Only the writer changes these variables until Verify.
			var rows, total, mostRows, parts int
			var bytes, mostBytes int64
			f.hook(func(step, action string, size int64) {
				switch {
				case step == "delete":
					if rows == 0 {
						f.add(den, "exec.between", false)
					}
					rows++
					total++
					bytes += size
				case step == "insert" && action == "exec.between":
					mostRows, mostBytes = max(mostRows, rows), max(mostBytes, bytes)
					rows, bytes = 0, 0
					parts++
				}
			})
			if err := tt.remove(f); err != nil {
				t.Fatal(err)
			}
			v := f.verified()
			if parts < 2 || mostRows > maxRows || mostBytes > maxBytes {
				t.Errorf("%d transactions deleted %d rows, at most %d rows and %d bytes; want at most %d rows and %d bytes",
					parts, total, mostRows, mostBytes, maxRows, maxBytes)
			}
			if entries, n := f.removals(tt.action); entries != 1 || n != int64(total) || v.Chains[chainBasic].Removed != n {
				t.Errorf("%d entries record %d of %d removed entries: %+v", entries, n, total, v.Chains)
			}
		})
	}
}

// The sweep does the checkpoints outside the writer, so the WAL stays short when the writer does none.
func TestSweepDoesTheCheckpoints(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(6000, model.ActivityGroupCommands, 100)
	if _, err := f.l.wdb.Exec(`PRAGMA wal_checkpoint(TRUNCATE); PRAGMA wal_autocheckpoint = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
		t.Fatal(err)
	}
	f.noRowsLeft()
	info, err := os.Stat(f.path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the WAL has %d bytes", info.Size())
	if info.Size() > 2*mb {
		t.Errorf("the WAL has %d bytes: the sweep did no checkpoint", info.Size())
	}
}

// Knoll can end during a removal: the log is complete then, and the next housekeeping deletes the rest of the rows.
func TestEndDuringARemoval(t *testing.T) {
	for _, tt := range []struct{ name, step string }{
		{"after the removal is in the log", "save"},
		{"between two deletes of rows", "delete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
			f.entries(1500, model.ActivityGroupCommands, 800)
			f.entries(2500, model.ActivityGroupLog, 800) // more than the cap, so the removal goes on in the log chain
			l, closed := f.l, make(chan error, 1)
			stop := sync.OnceFunc(func() {
				go func() { closed <- l.Close() }()
				until(t, "the end of Knoll starts", l.closing.Load)
			})
			f.hook(func(step, _ string, _ int64) {
				if step == tt.step {
					stop()
				}
			})
			l.applyCaps(map[string]bool{den: true})
			if err := within(t, "the end of Knoll", closed); err != nil {
				t.Fatal(err)
			}
			txHook.Store(nil)
			f.open()
			check := func(when string, rowsLeft bool) {
				t.Helper()
				v := f.verified()
				if entries, n := f.removals("activity.pruned"); entries != 1 || n != v.Chains[chainBasic].Removed+v.Chains[chainLog].Removed ||
					v.Chains[chainBasic].Removed != 1500 || v.Chains[chainLog].Removed == 0 {
					t.Errorf("%s: %d entries record %d removed entries: %+v", when, entries, n, v.Chains)
				}
				st, err := f.l.Status(den)
				if err != nil {
					t.Fatal(err)
				}
				f.atCap(when, st.BasicBytes)
				var rows int64
				if err := f.l.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if rowsLeft != (rows > st.Events) || rows < st.Events {
					t.Errorf("%s: %d rows for %d entries", when, rows, st.Events)
				}
			}
			check("after the start", true)
			f.l.Housekeep()
			check("after the housekeeping", false)
		})
	}
}

// A check that waits for its turn uses the settings of the moment when it reads the log.
func TestChecksUseTheNewestSettings(t *testing.T) {
	set := func(f *fixture, req model.ActivitySettingsRequest) {
		if _, err := f.l.SetSettings(den, req, NodeCaller()); err != nil {
			f.t.Error(err)
		}
	}
	for _, tt := range []struct {
		name          string
		before, after model.ActivitySettingsRequest
		check         func(f *fixture)
	}{
		{"size cap", model.ActivitySettingsRequest{}, model.ActivitySettingsRequest{BasicMaxMB: new(50)}, func(f *fixture) {
			set(f, model.ActivitySettingsRequest{BasicMaxMB: new(1)})
		}},
		{"retention", model.ActivitySettingsRequest{BasicRetentionDays: new(1)}, model.ActivitySettingsRequest{BasicRetentionDays: new(30)},
			func(f *fixture) { f.l.Housekeep() }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			set(f, tt.before)
			f.entries(3000, model.ActivityGroupCommands, 800)
			f.clk.add(5 * 24 * time.Hour)
			release := f.holdConns(f.l.hdb)
			waits := f.l.hdb.Stats().WaitCount
			check := background(func() { tt.check(f) })
			until(t, "the check waits for the database", func() bool { return f.l.hdb.Stats().WaitCount == waits+1 })
			set(f, tt.after)
			release()
			within(t, "the check", check)
			if v := f.verified(); v.Chains[chainBasic].Removed != 0 {
				t.Errorf("the check removed %d entries with the old settings", v.Chains[chainBasic].Removed)
			}
		})
	}
}

// Verify compares the file with the state in memory: a change of the entries and of the saved state shows.
func TestVerifyComparesWithTheMemory(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(5, model.ActivityGroupCommands, 20)
	f.exec(`DELETE FROM events WHERE seq = 5;
		UPDATE chains SET head_cseq = 4, head_hash = (SELECT hash FROM events WHERE seq = 4) WHERE chain = 0`)
	if v := f.verify(den); v.OK || !strings.Contains(v.Problem, "newest basic entries were removed") {
		t.Errorf("%+v", v)
	}
}

// A call that saw an open log, and comes to the writer after its end, does not wait for all time.
func TestCallsAfterTheEndOfTheWriter(t *testing.T) {
	f := newFixture(t)
	f.l.Close()
	f.l.closing.Store(false)
	defer f.l.closing.Store(true)
	var err error
	calls := background(func() {
		err = f.l.do(func(*sql.Tx) error { return nil })
		f.l.Flush()
	})
	within(t, "the calls", calls)
	if err == nil {
		t.Error("do gives no error")
	}
}

// A saved anchor that differs from the one in memory does not keep the housekeeping or the end of Knoll.
func TestAnotherAnchorInTheFile(t *testing.T) {
	const change = `UPDATE chains SET anchor_cseq = 5 WHERE chain = 0`
	t.Run("housekeeping", func(t *testing.T) {
		f := newFixture(t)
		f.l.Register(den, "b1", "", nil)
		f.entries(20, model.ActivityGroupCommands, 20)
		f.exec(change)
		f.clk.add(31 * 24 * time.Hour)
		within(t, "the housekeeping", background(f.l.Housekeep))
		if v := f.verified(); v.Chains[chainBasic].Removed != 20 {
			t.Errorf("%d entries removed, want 20", v.Chains[chainBasic].Removed)
		}
	})
	t.Run("end of Knoll", func(t *testing.T) {
		f := newFixture(t)
		f.l.Register(den, "b1", "", nil)
		f.entries(1500, model.ActivityGroupCommands, 20)
		f.exec(change)
		f.clk.add(31 * 24 * time.Hour)
		release := f.holdConns(f.l.hdb)
		waits := f.l.hdb.Stats().WaitCount
		f.l.wg.Add(1) // as the housekeeping: Close waits for it
		check := background(func() {
			defer f.l.wg.Done()
			f.retain()
		})
		until(t, "the check waits for the database", func() bool { return f.l.hdb.Stats().WaitCount == waits+1 })
		closed := make(chan error, 1)
		go func() { closed <- f.l.Close() }()
		until(t, "the end of Knoll starts", f.l.closing.Load)
		release()
		within(t, "the check", check)
		if err := within(t, "the end of Knoll", closed); err != nil {
			t.Fatal(err)
		}
	})
}

// falseEntries writes n copies of an entry to the file, with the chain numbers from cseq down.
func (f *fixture) falseEntries(n int, cseq int64) {
	f.t.Helper()
	f.exec(`WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM i WHERE n + 1 < ?)
		INSERT INTO events (den, seq, chain, cseq, ts, grp, action, actor, session, body, size, hash, fmt)
		SELECT den, 100000 + i.n, chain, ? - i.n, ts, grp, action, actor, session, body, size, hash, fmt
		FROM i, (SELECT * FROM events WHERE chain = 0 ORDER BY cseq DESC LIMIT 1)`, n, cseq)
}

// noRowsLeft checks that the file has only the rows of entries that belong to the log.
func (f *fixture) noRowsLeft() {
	f.t.Helper()
	st, err := f.l.Status(den)
	if err != nil {
		f.t.Fatal(err)
	}
	var rows int64
	if err := f.l.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&rows); err != nil {
		f.t.Fatal(err)
	}
	if rows != st.Events {
		f.t.Errorf("%d rows for %d entries", rows, st.Events)
	}
}

// When no sweep is left to do, a row up to the anchor is not a part of the log, and Verify says so.
func TestVerifyFindsRowsUpToTheAnchor(t *testing.T) {
	for _, cseq := range []int64{10, 5, 0, -1} {
		t.Run(fmt.Sprint("cseq ", cseq), func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			f.entries(10, model.ActivityGroupCommands, 20)
			f.clk.add(20 * 24 * time.Hour)
			f.entries(10, model.ActivityGroupCommands, 20)
			f.clk.add(11 * 24 * time.Hour)
			f.retain()
			f.verified()
			f.falseEntries(1, cseq)
			if v := f.verify(den); v.OK || v.BrokenAt != 100000 {
				t.Errorf("%+v", v)
			}
			f.l.Close()
			f.open()
			f.l.Housekeep()
			f.verified()
			f.noRowsLeft()
		})
	}
}

// Rows with a chain number of 0 or less do not stop the sweep.
func TestSweepOfRowsBeforeTheChain(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(20, model.ActivityGroupCommands, 20)
	f.falseEntries(600, 0)
	if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
		t.Fatal(err)
	}
	f.verified()
	f.noRowsLeft()
}

// A delete that is in the log is done, also when the rows cannot go yet. The next housekeeping deletes them.
func TestDeleteWithAFailedSweep(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(20, model.ActivityGroupCommands, 20)
	f.exec(`CREATE TRIGGER test_full BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
	st, err := f.l.Delete(context.Background(), den, NodeCaller())
	if err != nil || st.Events != 1 {
		t.Errorf("%+v, %v; want the status with one entry", st, err)
	}
	f.verified()
	f.exec(`DROP TRIGGER test_full`)
	f.l.Housekeep()
	f.verified()
	f.noRowsLeft()
	if entries, n := f.removals("activity.delete"); entries != 1 || n != 20 {
		t.Errorf("%d entries record %d removed entries", entries, n)
	}
}

// After a failed sweep, the writes of the den do not try it again each time. The housekeeping does, also after a new start.
func TestWritesAfterAFailedSweep(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint("new start ", restart), func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", nil)
			f.entries(20, model.ActivityGroupCommands, 20)
			var tries atomic.Int64
			fn := func(string, string, int64) { tries.Add(1) }
			txHook.Store(&fn)
			t.Cleanup(func() { txHook.Store(nil) })
			f.exec(`CREATE TRIGGER test_full BEFORE DELETE ON events
				BEGIN SELECT knoll_test_hook('try', '', 0); SELECT RAISE(ABORT, 'disk is full'); END`)
			if _, err := f.l.Delete(context.Background(), den, NodeCaller()); err != nil {
				t.Fatal(err)
			}
			for range 5 {
				f.entries(1, model.ActivityGroupCommands, 20)
				f.l.applyCaps(map[string]bool{den: true})
			}
			if n := tries.Load(); n != 1 {
				t.Errorf("%d tries to delete the rows, want 1", n)
			}
			f.exec(`DROP TRIGGER test_full`)
			if restart {
				f.l.Close()
				f.open()
			}
			f.l.Housekeep()
			f.verified()
			f.noRowsLeft()
		})
	}
}
