package runner

import (
	"context"
	"testing"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The machine running the tests may have little free disk: the guard has its own tests.
func init() { activityDisk = func() (uint64, uint64) { return 500 << 30, 1000 << 30 } }

// NewFakeRunner is a runner on an in-memory engine with ready images, for
// the tests of package runner_test. exec answers every exec when not nil.
func NewFakeRunner(t *testing.T, exec func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error)) *Runner {
	t.Helper()
	f := seedImages(newFake())
	f.execHook = exec
	return newTestRunner(t, tempHome(t), f, Config{})
}

// AfterRemove calls fn each time after the Docker engine of a NewFakeRunner removed a container.
func AfterRemove(r *Runner, fn func()) {
	f := r.conns[model.EngineDocker].be.(*fakeBackend)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = fn
}

// WaitState waits until den id has state want.
func WaitState(t *testing.T, r *Runner, id string, want model.DenState) model.Den {
	t.Helper()
	return waitState(t, r, id, want)
}

// LogRecordingEnd is logRecordingEnd for the tests of package runner_test.
func (r *Runner) LogRecordingEnd(rc model.Recording) { r.logRecordingEnd(rc) }

// SetSecrets gives a runner the answers of a relay.
func SetSecrets(r *Runner, s SecretResolver) { r.cfg.Secrets = s }
