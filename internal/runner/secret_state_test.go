package runner

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// After an engine or node start, Knoll puts secrets back and deletes secret files in the background. A container
// that ends or goes away during this work shows its true state at once, and the end of the work keeps that state.
func TestSecretWorkDoesNotHideTheState(t *testing.T) {
	old := deleteOnStopPoll
	deleteOnStopPoll = time.Hour // the test sweeps itself
	t.Cleanup(func() { deleteOnStopPoll = old })
	ctx := context.Background()

	// Each work starts, holds the lock of the den, closes in, and waits for block.
	blockExec := func(f *fakeBackend, fs *secretsFS, script string, in, block chan struct{}) {
		tell := sync.OnceFunc(func() { close(in) })
		f.set(func() {
			f.execHook = func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
				if len(opts.Cmd) > 2 && opts.Cmd[2] == script {
					tell()
					<-block
				}
				return fs.exec(ctx, opts)
			}
		})
	}
	works := map[string]func(t *testing.T, r *Runner, f *fakeBackend, fs *secretsFS, rec store.Record, in, block chan struct{}){
		"delete of a secret file": func(t *testing.T, r *Runner, f *fakeBackend, fs *secretsFS, rec store.Record, in, block chan struct{}) {
			if err := r.store.PutSecretFile(ctx, store.SecretFile{DenID: rec.ID, Path: "/tmp/x", Inode: "1", DeleteAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			blockExec(f, fs, secretUseSweep, in, block)
			r.scheduleSecretSweep(f, []store.Record{rec})
		},
		"wait for the relay": func(_ *testing.T, r *Runner, f *fakeBackend, _ *secretsFS, rec store.Record, in, block chan struct{}) {
			r.cfg.Secrets = &slowResolver{in: in, block: block}
			r.scheduleReinject(f, []store.Record{rec})
		},
		"last step of the injection": func(t *testing.T, r *Runner, f *fakeBackend, fs *secretsFS, rec store.Record, in, block chan struct{}) {
			// A success clears this error.
			if err := r.store.SetState(ctx, rec.ID, model.StateRunning, msgNotInjected+"the link is down"); err != nil {
				t.Fatal(err)
			}
			blockExec(f, fs, secretsFinish, in, block)
			r.scheduleReinject(f, []store.Record{rec})
		},
	}
	events := map[string]struct {
		do     func(t *testing.T, f *fakeBackend, c *fakeContainer)
		state  model.DenState
		msg    string
		reason string // of the delete of a temporary den
	}{
		"removed": {func(t *testing.T, f *fakeBackend, c *fakeContainer) {
			if err := f.Remove(ctx, c.ID); err != nil {
				t.Fatal(err)
			}
		}, model.StateError, msgContainerGone, msgContainerGone},
		"ended": {func(_ *testing.T, f *fakeBackend, c *fakeContainer) {
			f.set(func() { c.Running, c.ExitCode = false, 3 })
		}, model.StateStopped, "", "its main process ended (exit code 3)"},
	}
	for work, start := range works {
		for event, e := range events {
			for _, temporary := range []bool{false, true} {
				name := work + ", " + event
				if temporary {
					name += ", temporary"
				}
				t.Run(name, func(t *testing.T) {
					r, f, fs, b := secretDen(t, model.StateRunning, temporary)
					in, block := make(chan struct{}), make(chan struct{})
					release := sync.OnceFunc(func() { close(block) })
					defer release()
					start(t, r, f, fs, stored(t, r, b.ID), in, block)
					<-in
					e.do(t, f, denContainer(f, b.ID))
					if got := getDen(t, r, b.ID); got.State != e.state || got.Error != e.msg {
						t.Fatalf("during the work the den shows %s %q, want %s %q", got.State, got.Error, e.state, e.msg)
					}
					release()
					r.lock(b.ID)() // the work ended
					if temporary {
						r.sweepDeleteOnStop(ctx)
						wantGone(t, r, f, b.ID, e.reason)
						return
					}
					if got := stored(t, r, b.ID); got.State != e.state || got.Error != e.msg {
						t.Fatalf("after the work the den has %s %q, want %s %q", got.State, got.Error, e.state, e.msg)
					}
				})
			}
		}
	}
}

// Most dens have no secret files. The sweep after an engine start then does not touch the lock of the den, so it
// holds up no delete of a temporary den and no move.
func TestSweepWithoutSecretFilesNeedsNoLock(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b := shellDen(t, r, "dev")
	unlock := r.lock(b.ID)
	defer unlock()
	r.scheduleSecretSweep(f, []store.Record{stored(t, r, b.ID)})
	closed := make(chan struct{})
	go func() {
		r.Close() // waits for the sweep
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the sweep waits for the lock of the den")
	}
}
