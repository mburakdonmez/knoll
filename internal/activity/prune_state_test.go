package activity

import (
	"context"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func (f *fixture) calculate(check pruneCheck) *removal {
	f.t.Helper()
	r, err := f.l.calculate(den, check)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) move(r *removal) bool {
	f.t.Helper()
	done, err := f.l.moveAnchors(den, func(b *denState) ([numChains]cut, bool) { return r.cuts, r.fits(b) }, func(int64) model.ActivityEvent {
		return f.l.event(den, NodeCaller(), "activity.pruned", "Removed", map[string]any{})
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return done
}

// change changes the state of the den in memory only, so no check of the caps starts.
func (f *fixture) change(fn func(b *denState)) {
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	fn(f.l.dens[den])
}

// A calculation is not used when another removal commits during it.
func TestRemovalDuringACalculation(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
	f.entries(700, model.ActivityGroupCommands, 4000)
	first := f.calculate(capCheck)
	check := capCheck
	check.find = func(r *removal) error {
		if !f.move(first) {
			t.Error("the first removal does not fit")
		}
		return capCuts(r)
	}
	second := f.calculate(check)
	if first.cuts[chainBasic].count == 0 || second.cuts[chainBasic].count == 0 {
		t.Fatalf("the calculations found nothing: %+v, %+v", first.cuts, second.cuts)
	}
	if f.move(second) {
		t.Error("a calculation from before another removal was used")
	}
	f.l.sweep(den)
	if entries, _ := f.removals("activity.pruned"); entries != 1 {
		t.Errorf("%d entries about removals, want 1", entries)
	}
	f.verified()
}

// Only a change that makes the result wrong makes a new calculation necessary.
func TestCalculationFits(t *testing.T) {
	settings := &model.ActivitySettings{BasicMaxMB: 1}
	for _, tt := range []struct {
		name   string
		check  pruneCheck
		change func(f *fixture)
		want   bool
	}{
		{"new entries", capCheck, func(f *fixture) { f.entries(5, model.ActivityGroupCommands, 20) }, true},
		{"cap, other settings", capCheck, func(f *fixture) {
			f.change(func(b *denState) {
				b.settings.DetailedMaxMB++
				b.settings.BasicRetentionDays++
				b.settings.ClipboardText = !b.settings.ClipboardText
			})
		}, true},
		{"cap, new cap", capCheck, func(f *fixture) { f.change(func(b *denState) { b.settings.BasicMaxMB++ }) }, false},
		{"retention, new cap", retentionCheck, func(f *fixture) { f.change(func(b *denState) { b.settings.BasicMaxMB++ }) }, true},
		{"retention, new basic retention", retentionCheck, func(f *fixture) { f.change(func(b *denState) { b.settings.BasicRetentionDays++ }) }, false},
		{"retention, new detailed retention", retentionCheck, func(f *fixture) { f.change(func(b *denState) { b.settings.DetailedRetentionDays++ }) }, false},
		{"new log with the same den id", capCheck, func(f *fixture) {
			f.l.MarkDeleted(den)
			if err := f.l.Register(den, "b1", "", settings); err != nil {
				f.t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", settings)
			f.entries(5, model.ActivityGroupCommands, 20)
			r := f.calculate(tt.check)
			tt.change(f)
			f.change(func(b *denState) {
				if got := r.fits(b); got != tt.want {
					t.Errorf("fits is %v, want %v", got, tt.want)
				}
			})
		})
	}
}

// Changes of a limit during each calculation do not keep a check: it leaves the entries for the next check, and sweeps.
func TestLimitOfCalculations(t *testing.T) {
	for _, tt := range []struct {
		name    string
		changes int
		removed bool
	}{
		{"two changes", 2, true},
		{"changes all the time", 10, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.l.Register(den, "b1", "", &model.ActivitySettings{BasicMaxMB: 1})
			f.entries(700, model.ActivityGroupCommands, 4000)
			f.change(func(b *denState) { b.unswept = true })
			n := 0
			check := capCheck
			check.limits = func(s model.ActivitySettings) [2]int { return [2]int{s.BasicMaxMB, s.DetailedMaxMB} }
			check.find = func(r *removal) error {
				if n++; n <= tt.changes {
					f.change(func(b *denState) { b.settings.DetailedMaxMB++ })
				}
				return capCuts(r)
			}
			f.l.prune(den, check)
			if n != 3 {
				t.Errorf("%d calculations, want 3", n)
			}
			f.change(func(b *denState) {
				if b.unswept {
					t.Error("the check did not sweep")
				}
			})
			if v := f.verified(); (v.Chains[chainBasic].Removed > 0) != tt.removed {
				t.Errorf("%d entries removed", v.Chains[chainBasic].Removed)
			}
			f.l.trimBasic(den)
			st, err := f.l.Status(den)
			if err != nil {
				t.Fatal(err)
			}
			f.atCap("after the next check", st.BasicBytes)
		})
	}
}

// Verify takes the state in memory and the state of the file in one step of the writer. Removals and new entries
// directly before and after this step are not a problem of the log.
func TestVerifyUsesOneMoment(t *testing.T) {
	f := newFixture(t)
	f.l.Register(den, "b1", "", nil)
	f.entries(10, model.ActivityGroupCommands, 20)
	f.clk.add(20 * 24 * time.Hour)
	f.entries(10, model.ActivityGroupCommands, 20)
	f.clk.add(11 * 24 * time.Hour)

	release := f.holdWriter()
	var s *snapshot
	var err error
	started := background(func() { s, err = f.l.snapshot(context.Background(), den) })
	step := within(t, "the step of Verify in the writer", f.l.ops)
	release()
	if step.fn == nil {
		t.Fatal("Verify does not read in the writer")
	}
	f.retain() // removes 10 entries and writes one
	stepErr := step.fn(nil)
	f.clk.add(20 * 24 * time.Hour)
	f.retain() // removes the other 10
	f.entries(5, model.ActivityGroupCommands, 20)
	step.res <- stepErr
	within(t, "the start of Verify", started)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	v, err := s.verify(context.Background())
	if err != nil || !v.OK || v.Checked != 11 || v.Latest != 21 || v.Chains[chainBasic].Removed != 10 {
		t.Errorf("%+v, %v", v, err)
	}
	if v := f.verified(); v.Chains[chainBasic].Removed != 20 {
		t.Errorf("%d entries removed, want 20", v.Chains[chainBasic].Removed)
	}
}
