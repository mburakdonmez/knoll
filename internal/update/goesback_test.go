package update

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// GoesBack finds the run that ends the `knoll serve` of a terminal, and BackgroundServer the server that it leaves.
func TestGoesBack(t *testing.T) {
	const pid = 4242
	now := time.Now()
	run := func(change func(*RunFile)) *RunFile {
		f := NewRunFile(RunRequest{ID: "job_1", From: "0.2.90", To: "0.2.91", Kind: KindCLI, PID: pid, Start: StartServer}, now)
		change(f)
		return f
	}
	startOld := func(f *RunFile) {
		f.Run.Progress.Steps = append(f.Run.Progress.Steps, model.ProgressStep{ID: StepStartOld, State: model.StepActive})
	}
	for _, c := range []struct {
		name            string
		f               *RunFile
		stopped, failed bool
	}{
		{"the updater starts the old version", run(startOld), true, true},
		{"the new version did not start", run(func(f *RunFile) { f.RestartAt = &now }), false, true},
		{"no restart yet", run(func(*RunFile) {}), false, false},
		{"a package that cannot go back", run(func(f *RunFile) { f.RestartAt, f.Request.Kind = &now, KindDeb }), false, false},
		{"a service", run(func(f *RunFile) { startOld(f); f.RestartAt, f.Request.Service = &now, []string{"systemctl"} }), false, false},
		{"another server", run(func(f *RunFile) { startOld(f); f.RestartAt, f.Request.PID = &now, 1 }), false, false},
		{"the desktop app", run(func(f *RunFile) { startOld(f); f.RestartAt, f.Request.Start = &now, StartApp }), false, false},
		{"the run ended", run(func(f *RunFile) { startOld(f); f.RestartAt, f.Run.State = &now, model.UpdateRunRolledBack }), false, false},
	} {
		home := t.TempDir()
		if GoesBack(home, pid, true) != nil || BackgroundServer(home) != 0 {
			t.Fatal("a home without a run")
		}
		if err := WriteRun(home, c.f); err != nil {
			t.Fatal(err)
		}
		if got := []bool{GoesBack(home, pid, false) != nil, GoesBack(home, pid, true) != nil}; !slices.Equal(got, []bool{c.stopped, c.failed}) {
			t.Errorf("%s: stopped, failed: %v", c.name, got)
		}
	}

	home := t.TempDir()
	for _, c := range []struct{ server, want int }{{os.Getpid(), os.Getpid()}, {deadPID(t), 0}, {0, 0}} {
		if err := WriteRun(home, run(func(f *RunFile) { f.ServerPID = c.server })); err != nil {
			t.Fatal(err)
		}
		if got := BackgroundServer(home); got != c.want {
			t.Errorf("server %d: %d", c.server, got)
		}
	}
}
