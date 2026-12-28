package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
)

// A stop and a delete at each step of a start and a restart. The start or restart ends, the stop or the delete does its
// work, and nothing is left over.
func TestStopAndDeleteAtEachStepOfAStart(t *testing.T) {
	noSweep(t)
	shortLate(t)
	steps := map[string][]string{"start": {"relay", "start", "injection", "ready"}, "restart": {"relay", "stop", "start", "injection", "ready"}}
	engineStep := map[string]bool{"stop": true, "start": true} // the engine can finish it after a cancel
	for op, at := range steps {
		for _, step := range at {
			for _, by := range []string{"stop", "delete"} {
				for _, temporary := range []bool{false, true} {
					for _, secrets := range []bool{true, false} {
						if !secrets && (step == "relay" || step == "injection") {
							continue
						}
						t.Run(fmt.Sprintf("%s of a den, temporary %v, secrets %v, %s at %s", op, temporary, secrets, by, step), func(t *testing.T) {
							ctx := linkedCtx()
							e := newStepEngine()
							r := e.runner(t, tempHome(t))
							b := e.stepDen(t, r, op, temporary, secrets)
							in, open := e.pause(step)
							defer open()
							opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
							within(t, "the step "+step, in)
							var got model.Den
							byEnd := async(func() (err error) {
								if by == "stop" {
									got, err = r.Stop(ctx, b.ID)
									return err
								}
								return r.Delete(ctx, b.ID)
							})
							if engineStep[step] {
								waitsForLock(t, r, b.ID)
								select {
								case err := <-byEnd:
									t.Fatalf("the %s did not wait for the engine: %v", by, err)
								default:
								}
								open()
							}
							wantEnded(t, op, by, within(t, "the end of the "+op, opEnd))
							if err := within(t, "the end of the "+by, byEnd); err != nil {
								t.Fatalf("%s: %v", by, err)
							}
							open()
							if by == "stop" && (got.State != model.StateStopped || got.Deleted != temporary) {
								t.Errorf("stop answers %s, deleted %v", got.State, got.Deleted)
							}
							r.act.Flush()
							page, err := r.act.Query(ctx, b.ID, activity.Query{Groups: []string{model.ActivityGroupLifecycle}})
							if err != nil {
								t.Fatal(err)
							}
							if slices.ContainsFunc(page.Events, func(ev model.ActivityEvent) bool { return ev.Action == "den.delete" }) {
								t.Errorf("the den was also deleted by itself: %+v", page.Events) // the API writes the entry of the call
							}
							want := model.StateStopped
							if temporary || by == "delete" {
								want = ""
							}
							e.wantDen(t, r, b.ID, want)
						})
					}
				}
			}
		}
	}
}

// A delete at each step of a creation. The engine finishes each call after that, and nothing is left over.
func TestDeleteAtEachStepOfACreation(t *testing.T) {
	noSweep(t)
	shortLate(t)
	for _, step := range []string{"pull", "create", "relay", "start", "injection", "ready"} {
		for _, temporary := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, temporary %v", step, temporary), func(t *testing.T) {
				ctx := linkedCtx()
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				in, open := e.pause(step)
				defer open()
				req := model.CreateDenRequest{Kind: model.KindShell, Name: "dev", DeleteOnStop: temporary, Secrets: secretRefs()}
				if step == "pull" {
					req.Image = "example/dev:1"
				}
				b, err := r.Create(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				within(t, "the step "+step, in)
				if err := within(t, "the delete", async(func() error { return r.Delete(ctx, b.ID) })); err != nil {
					t.Fatal(err)
				}
				open()
				e.wantDen(t, r, b.ID, "")
			})
		}
	}
}

func shortStopWait(t *testing.T) {
	t.Helper()
	old := stopWait
	stopWait = 50 * time.Millisecond
	t.Cleanup(func() { stopWait = old })
}

// A step that the engine does not end: the stop or the delete answers 409 and changes nothing, and the start goes on.
func TestStopWhenAStepDoesNotEnd(t *testing.T) {
	for op, steps := range map[string][]string{"start": {"start"}, "restart": {"stop", "start"}} {
		for _, step := range steps {
			for _, by := range []string{"stop", "delete"} {
				t.Run(fmt.Sprintf("%s at the %s of a %s", by, step, op), func(t *testing.T) {
					shortStopWait(t)
					ctx := linkedCtx()
					e := newStepEngine()
					r := e.runner(t, tempHome(t))
					b := e.stepDen(t, r, op, false, true)
					in, open := e.pause(step)
					defer open()
					opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
					within(t, "the step "+step, in)
					err := within(t, by, async(func() error { return callOp(r, ctx, by, b.ID) }))
					if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), step+"s its container") || !strings.Contains(err.Error(), "den dev") {
						t.Fatalf("%s: %v", by, err)
					}
					open()
					if err := within(t, "the end of the "+op, opEnd); err != nil {
						t.Fatalf("the refused %s ended the %s: %v", by, op, err)
					}
					e.wantDen(t, r, b.ID, model.StateRunning)
				})
			}
		}
	}
	// The dens of a removed link have no caller that tries again.
	t.Run("the delete of a removed link waits", func(t *testing.T) {
		shortStopWait(t)
		shortLate(t)
		ctx := linkedCtx()
		e := newStepEngine()
		r := e.runner(t, tempHome(t))
		b := e.stepDen(t, r, "restart", false, true)
		in, open := e.pause("start")
		defer open()
		opEnd := async(func() error { return callOp(r, ctx, "restart", b.ID) })
		within(t, "the start", in)
		del := async(func() error { return r.Delete(WithReachableOnly(ctx), b.ID) })
		waitsForLock(t, r, b.ID)
		time.Sleep(2 * stopWait)
		open()
		wantEnded(t, "restart", "delete", within(t, "the end of the restart", opEnd))
		if err := within(t, "the delete", del); err != nil {
			t.Fatal(err)
		}
		e.wantDen(t, r, b.ID, "")
	})
}

// Knoll gave up a start call, and the engine finishes it later. A stop never says "stopped" before that.
func TestStopWaitsForAStartThatKnollGaveUp(t *testing.T) {
	for _, op := range []string{"start", "restart"} {
		t.Run(op, func(t *testing.T) {
			shortStopWait(t)
			limit := restartStartLimit
			restartStartLimit = 50 * time.Millisecond
			t.Cleanup(func() { restartStartLimit = limit })
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			b := e.stepDen(t, r, op, false, false)
			in, open := e.pause("start")
			defer open()
			ctx, cancel := context.WithCancel(linkedCtx())
			defer cancel()
			opEnd := async(func() error { return callOp(r, ctx, op, b.ID) })
			within(t, "the start", in)
			if op == "start" {
				cancel() // the caller goes away. A restart has its own limit
			}
			if err := within(t, "the end of the "+op, opEnd); err == nil {
				t.Fatal("the call has no error")
			}
			if den, err := r.Stop(linkedCtx(), b.ID); Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "still starts the container") {
				t.Fatalf("stop: %s, %v", den.State, err)
			}
			stop := async(func() error { return callOp(r, linkedCtx(), "stop", b.ID) })
			open()
			for err := within(t, "the stop", stop); err != nil; err = callOp(r, linkedCtx(), "stop", b.ID) {
				if Code(err) != model.ErrConflict {
					t.Fatal(err)
				}
			}
			e.wantDen(t, r, b.ID, model.StateStopped)
		})
	}
}
