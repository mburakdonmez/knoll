package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// knollProcess is the engine as one process of Knoll sees it. After kill, the process changes nothing any more, and the
// engine still finishes the calls that it has.
type knollProcess struct {
	*stepEngine
	dead context.Context
	die  context.CancelFunc
}

func (p *knollProcess) call(ctx context.Context, call func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(p.dead, cancel)()
	if p.dead.Err() == nil {
		if err := call(ctx); p.dead.Err() == nil {
			return err
		}
	}
	return fmt.Errorf("%w: the process is dead", backend.ErrUnavailable)
}

func (p *knollProcess) Start(ctx context.Context, id string) error {
	return p.call(ctx, func(ctx context.Context) error { return p.stepEngine.Start(ctx, id) })
}

func (p *knollProcess) Stop(ctx context.Context, id string, grace time.Duration) error {
	return p.call(ctx, func(ctx context.Context) error { return p.stepEngine.Stop(ctx, id, grace) })
}

func (p *knollProcess) Remove(ctx context.Context, id string) error {
	return p.call(ctx, func(ctx context.Context) error { return p.stepEngine.Remove(ctx, id) })
}

func (p *knollProcess) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	return p.call(ctx, func(ctx context.Context) error { return p.stepEngine.RemoveVolumes(ctx, labels) })
}

func (p *knollProcess) Exec(ctx context.Context, id string, o backend.ExecOptions) (res backend.ExecResult, err error) {
	err = p.call(ctx, func(ctx context.Context) (err error) { res, err = p.stepEngine.Exec(ctx, id, o); return err })
	return res, err
}

func (e *stepEngine) process(t *testing.T, home string) (*Runner, *knollProcess) {
	t.Helper()
	dead, die := context.WithCancel(context.Background())
	p := &knollProcess{stepEngine: e, dead: dead, die: die}
	return newEngineTestRunner(t, home, twoEngines(nil, p), Config{Secrets: e}), p
}

// kill ends the process of r as kill -9 does. It returns a home folder with knoll.db as it was at this moment.
func (p *knollProcess) kill(t *testing.T, r *Runner) (home string) {
	t.Helper()
	home = tempHome(t)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(r.cfg.Home, "knoll.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`VACUUM INTO ?`, filepath.Join(home, "knoll.db")); err != nil {
		t.Fatal(err)
	}
	p.die()
	id, err := os.ReadFile(filepath.Join(r.cfg.Home, "node-id"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "node-id"), id, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

// shortRestart makes the limit of the restart short for step. The stop has a limit, and the start with the injection has
// one. The other one stays, and no limit changes for a step that has none ("relay", "ready"): else a slow computer ends
// the restart before it comes to step.
func shortRestart(t *testing.T, step string, limit time.Duration) {
	t.Helper()
	var p *time.Duration
	switch step {
	case "stop":
		p = &restartStopLimit
	case "start", "injection":
		p = &restartStartLimit
	default:
		return
	}
	old := *p
	*p = limit
	t.Cleanup(func() { *p = old })
}

// wantStays checks that den id, its container and its files are there after some sweeps and lists, also in a new process of
// Knoll, which it returns.
func (e *stepEngine) wantStays(t *testing.T, r *Runner, id string) *Runner {
	t.Helper()
	ctx := context.Background()
	for _, when := range []string{"now", "after a restart of Knoll"} {
		for range 3 {
			r.sweepDeleteOnStop(ctx)
			if den, err := r.Get(ctx, id); err != nil {
				t.Fatalf("%s: %v", when, err)
			} else if c := denContainer(e.fakeBackend, id); c == nil || !c.Running && den.State == model.StateRunning {
				t.Fatalf("%s: the den shows %s, container %+v", when, den.State, c)
			}
			if got := leftIn(e.fakeBackend); got != "1 containers, 1 volumes" {
				t.Fatalf("%s: %s", when, got)
			}
		}
		if when == "now" {
			r.Close()
			r = e.runner(t, r.cfg.Home)
		}
	}
	return r
}

// wantTemporary starts den id. Then its restart ended, and the den is deleted when its main process ends.
func (e *stepEngine) wantTemporary(t *testing.T, r *Runner, id string) {
	t.Helper()
	if den, err := r.Start(linkedCtx(), id); err != nil || den.State != model.StateRunning || !den.DeleteOnStop {
		t.Fatalf("start: %+v, %v", den, err)
	}
	r.sweepDeleteOnStop(context.Background())
	e.exit(id)
	r.sweepDeleteOnStop(context.Background())
	wantGone(t, r, e.fakeBackend, id, "its main process ended")
}

// Knoll ends at each step of the restart of a temporary den. This does not prove that the den did not start again: the den
// stays with its files, and the user can start it.
func TestRestartOfATemporaryDenWhenKnollEnds(t *testing.T) {
	noSweep(t)
	for _, step := range []string{"relay", "stop", "start", "injection", "ready"} {
		for _, end := range []string{"kill", "stop of Knoll"} {
			for _, late := range []bool{false, true} { // the engine ends its call after the next start of Knoll
				t.Run(fmt.Sprintf("%s at %s, a late engine %v", end, step, late), func(t *testing.T) {
					if end != "kill" {
						shortRestart(t, step, 200*time.Millisecond)
					}
					e := newStepEngine()
					r, p := e.process(t, tempHome(t))
					b := e.stepDen(t, r, "restart", true, true)
					in, open := e.pause(step)
					defer open()
					restart := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
					within(t, "the step "+step, in)
					home := r.cfg.Home
					if end == "kill" {
						home = p.kill(t, r)
					} else {
						_ = within(t, "the end of Knoll", async(r.Close))
						_ = within(t, "the end of the restart", restart)
					}
					if !late {
						open()
						e.late.Wait()
					}
					r = e.runner(t, home)
					r.sweepDeleteOnStop(context.Background())
					open()
					e.late.Wait()
					e.wantTemporary(t, e.wantStays(t, r, b.ID), b.ID)
				})
			}
		}
	}
}

// A time limit, a lost connection and a silent engine do not prove that a temporary den did not start again.
func TestRestartOfATemporaryDenWithoutAnAnswer(t *testing.T) {
	noSweep(t)
	for _, step := range []string{"stop", "start", "injection"} {
		for _, why := range []string{"limit", "lost connection", "silent engine"} {
			t.Run(why+" at "+step, func(t *testing.T) {
				switch why {
				case "limit":
					shortRestart(t, step, 100*time.Millisecond)
				case "silent engine":
					shortLimits(t, 200*time.Millisecond)
				}
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				waitEngine(t, r, "")
				b := e.stepDen(t, r, "restart", true, true)
				in, open := e.pause(step)
				defer open()
				e.smu.Lock()
				e.drops = why == "lost connection"
				e.smu.Unlock()
				restart := async(func() error { return callOp(r, linkedCtx(), "restart", b.ID) })
				within(t, "the step "+step, in)
				e.setSilent(why == "silent engine")
				err := within(t, "the end of the restart", restart)
				if err == nil || Code(err) == model.ErrNotFound {
					t.Fatalf("restart: %v", err)
				}
				if told := strings.Contains(err.Error(), "the den and its files stay"); told != (step != "stop" && why != "silent engine") {
					t.Errorf("restart: %v", err)
				}
				e.setSilent(false)
				waitFor(t, "the engine", func() bool { _, err := r.Get(context.Background(), b.ID); return err == nil })
				r.sweepDeleteOnStop(context.Background())
				open()
				e.late.Wait()
				e.wantTemporary(t, e.wantStays(t, r, b.ID), b.ID)
			})
		}
	}
}

// The engine answers that the den did not start again. Then the den is deleted, as each temporary den that does not run.
func TestRestartOfATemporaryDenThatDoesNotStart(t *testing.T) {
	noSweep(t)
	for name, fail := range map[string]func(e *stepEngine){
		"the engine refuses the start": func(e *stepEngine) { e.refuses = errors.New("the port is in use") },
		"the container ends":           func(e *stepEngine) { e.dies = true },
		"the container ends before the injection": func(e *stepEngine) {
			hook := func(_ context.Context, o backend.ExecOptions) (backend.ExecResult, error) {
				if len(o.Cmd) < 3 || o.Cmd[2] != secretsSetup {
					return backend.ExecResult{}, nil
				}
				e.set(func() {
					for _, c := range e.conts {
						c.Running = false
					}
				})
				return backend.ExecResult{}, backend.ErrNotRunning
			}
			e.set(func() { e.execHook = hook })
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", true, true)
			e.smu.Lock()
			fail(e)
			e.smu.Unlock()
			if err := callOp(r, linkedCtx(), "restart", b.ID); Code(err) != model.ErrNotFound {
				t.Fatalf("restart: %v", err)
			}
			wantGone(t, r, e.fakeBackend, b.ID, "it did not start again")
		})
	}
}

// The user decides about a temporary den whose restart did not end.
func TestCallsAfterARestartWithoutAnAnswer(t *testing.T) {
	noSweep(t)
	for _, op := range []string{"stop", "delete", "keep", "restart"} {
		t.Run(op, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, "restart", true, true)
			_, open := e.pause("stop")
			e.smu.Lock()
			e.drops = true
			e.smu.Unlock()
			if err := callOp(r, linkedCtx(), "restart", b.ID); err == nil {
				t.Fatal("the restart worked")
			}
			open()
			e.late.Wait()
			r = e.wantStays(t, r, b.ID)
			if op == "keep" {
				if err := keepDen(r, b.ID); err != nil {
					t.Fatal(err)
				}
				e.wantKept(t, r, b.ID)
				return
			}
			if err := callOp(r, linkedCtx(), op, b.ID); err != nil {
				t.Fatal(err)
			}
			if op == "restart" {
				e.wantTemporary(t, r, b.ID)
			} else if got := leftIn(e.fakeBackend); got != "0 containers, 0 volumes" || !isGone(r, b.ID) {
				t.Fatalf("after the %s: %s", op, got)
			}
		})
	}
}
