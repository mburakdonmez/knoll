package runner

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// The engine starts the container of a den in the state error after Knoll got no answer. The den then gets its secrets, also
// when Knoll ended before that, or when the engine does not answer the first look.
func TestSecretsAfterALateStart(t *testing.T) {
	noSweep(t)
	shortReinject(t, time.Minute)
	for _, temporary := range []bool{false, true} {
		for _, why := range []string{"Knoll ends", "the engine is away"} {
			t.Run(fmt.Sprintf("%s, temporary %v", why, temporary), func(t *testing.T) {
				ctx := context.Background()
				e := newStepEngine()
				r := e.runner(t, tempHome(t))
				op := "start"
				if temporary {
					op = "restart"
				}
				b := e.stepDen(t, r, op, temporary, true)
				if !temporary {
					if err := r.store.SetState(ctx, b.ID, model.StateError, msgTestNotReady); err != nil {
						t.Fatal(err)
					}
				}
				var open func()
				if why == "Knoll ends" {
					open = e.givenUp(t, r, op, b.ID)
					r.Close()
					r = e.runner(t, r.cfg.Home)
					if _, err := r.List(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					var in chan struct{}
					in, open = e.pause("start")
					defer open()
					e.smu.Lock()
					e.drops = true
					e.smu.Unlock()
					end := async(func() error { return callOp(r, linkedCtx(), op, b.ID) })
					within(t, "the start call", in)
					e.set(func() { e.inspectErr = errDropped })
					if err := within(t, "the end of the "+op, end); err == nil {
						t.Fatal("the call has no error")
					}
					time.Sleep(50 * time.Millisecond) // some looks fail
				}
				if e.injected() {
					t.Fatal("the secrets are there before the start")
				}
				open()
				e.late.Wait()
				e.set(func() { e.inspectErr = nil })
				waitFor(t, "the secrets", func() bool { _, err := r.List(ctx); return err == nil && e.injected() })
			})
		}
	}
}

// The connection to the engine ends during the first start of a den or during its injection. The container runs, and the
// den gets its secrets.
func TestSecretsOfACreationWithoutAnAnswer(t *testing.T) {
	noSweep(t)
	shortReinject(t, time.Minute)
	for _, step := range []string{"start", "injection"} {
		t.Run(step, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			in, open := e.pause(step)
			defer open()
			e.smu.Lock()
			e.drops = true
			e.smu.Unlock()
			b, err := r.Create(linkedCtx(), model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Secrets: secretRefs()})
			if err != nil {
				t.Fatal(err)
			}
			within(t, "the step "+step, in)
			waitFor(t, "the end of the creation", func() bool { return stored(t, r, b.ID).State == model.StateError })
			open()
			waitFor(t, "the secrets", e.injected)
		})
	}
}

// A stop ends the delete of a due secret file, and then its caller goes away. The den runs on, and the file goes.
func TestDueSecretFileAfterAStopThatWentAway(t *testing.T) {
	noSweep(t)
	for _, during := range []string{"a start", "the background work"} {
		t.Run(during, func(t *testing.T) {
			e := newStepEngine()
			r := e.runner(t, tempHome(t))
			op := "restart" // the den runs
			if during == "a start" {
				op = "start"
			}
			b := e.stepDen(t, r, op, false, false)
			if err := r.store.PutSecretFile(context.Background(), store.SecretFile{DenID: b.ID, Path: stepFile, Inode: "1", DeleteAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
			in, open := e.pause("sweep")
			defer open()
			var start chan error
			if during == "a start" {
				start = async(func() error { return callOp(r, linkedCtx(), "start", b.ID) })
			} else {
				r.scheduleSecretSweep(e, []store.Record{stored(t, r, b.ID)})
			}
			within(t, "the delete of the file", in)
			ctx, cancel := context.WithCancel(linkedCtx())
			defer cancel()
			stop := async(func() error { return callOp(r, ctx, "stop", b.ID) })
			within(t, "the delete of the file by the stop", in)
			cancel()
			if err := within(t, "the stop", stop); err == nil {
				t.Fatal("the stop worked")
			}
			if start != nil {
				wantEnded(t, "start", "stop", within(t, "the start", start))
			}
			open()
			waitFor(t, "the delete of the file", func() bool { return !e.onDisk() && len(pendingFiles(t, r, b.ID)) == 0 })
			if !denContainer(e.fakeBackend, b.ID).Running {
				t.Fatal("the den does not run")
			}
		})
	}
}
