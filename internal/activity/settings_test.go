package activity

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// queued starts fn and waits until its work is number n in the queue of the stopped writer.
func (f *fixture) queued(n int, fn func()) <-chan struct{} {
	f.t.Helper()
	done := background(fn)
	until(f.t, "the work is in the queue", func() bool { return len(f.l.ops) == n })
	return done
}

// Two changes of the settings at the same time both stay, and each entry has the values from before and after its change.
func TestTwoSettingsChangesAtTheSameTime(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	want := f.l.Defaults()
	want.BasicMaxMB, want.BasicRetentionDays, want.DetailedRetentionDays = 20, 5, 3
	set := func(req model.ActivitySettingsRequest) func() {
		return func() {
			if _, err := f.l.SetSettings(den, req, NodeCaller()); err != nil {
				t.Error(err)
			}
		}
	}
	release := f.holdWriter()
	first := f.queued(1, set(model.ActivitySettingsRequest{BasicMaxMB: new(10), DetailedRetentionDays: new(3)}))
	second := f.queued(2, set(model.ActivitySettingsRequest{BasicMaxMB: new(20), BasicRetentionDays: new(5)}))
	release()
	within(t, "the first change", first)
	within(t, "the second change", second)

	from := map[any]any{} // by the new cap
	for _, e := range f.page(den, Query{Groups: []string{model.ActivityGroupLog}}).Events {
		if c, ok := e.Details["basic_max_mb"].(map[string]any); ok {
			from[c["to"]] = c["from"]
		}
	}
	if len(from) != 2 || from[10.0] != 50.0 || from[20.0] != 10.0 {
		t.Errorf("old caps by new cap: %v, want 50 for 10 and 10 for 20", from)
	}
	check := func(when string) {
		t.Helper()
		if st, err := f.l.Status(den); err != nil || st.Settings != want {
			t.Errorf("%s: %+v, %v; want %+v", when, st.Settings, err, want)
		}
	}
	check("in memory")
	f.l.Close()
	f.open()
	check("in the file")
}

// A transaction that fails directly before a change makes a new state in memory. The change goes into this one.
func TestSettingsChangeAfterAFailedTransaction(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(3000, model.ActivityGroupCommands, 800)
	release := f.holdWriter()
	failed := f.queued(1, func() { f.l.do(func(*sql.Tx) error { return errors.New("disk is full") }) })
	var st model.ActivityStatus
	var err error
	change := f.queued(2, func() {
		st, err = f.l.SetSettings(den, model.ActivitySettingsRequest{BasicMaxMB: new(1)}, NodeCaller())
	})
	release()
	within(t, "the failed transaction", failed)
	within(t, "the change", change)
	if err != nil || st.Settings.BasicMaxMB != 1 {
		t.Errorf("the answer has a cap of %d MB, %v; want 1", st.Settings.BasicMaxMB, err)
	}
	f.atCap("after the change", st.BasicBytes)
	f.verified()
}

// A refused change writes nothing, and does not make the log read the state of all dens again.
func TestRefusedSettingsChange(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(3, model.ActivityGroupCommands, 20)
	before, err := f.l.Status(den)
	if err != nil {
		t.Fatal(err)
	}
	state := func() *denState {
		f.l.mu.RLock()
		defer f.l.mu.RUnlock()
		return f.l.dens[den]
	}
	b := state()
	_, err = f.l.SetSettings(den, model.ActivitySettingsRequest{BasicRetentionDays: new(5), BasicMaxMB: new(0)}, NodeCaller())
	if bad := (*BadRequest)(nil); !errors.As(err, &bad) {
		t.Errorf("a cap of 0: %v, want a bad request", err)
	}
	if _, err := f.l.SetSettings("no-den", model.ActivitySettingsRequest{}, NodeCaller()); !errors.Is(err, ErrUnknown) {
		t.Errorf("an unknown den: %v", err)
	}
	f.l.Flush()
	if state() != b {
		t.Error("the log read its state again")
	}
	if st, err := f.l.Status(den); err != nil || st.Settings != before.Settings || st.Events != before.Events {
		t.Errorf("%+v, %v; want %+v", st, err, before)
	}
}
