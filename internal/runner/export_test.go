package runner

import (
	"context"
	"database/sql"
	"path/filepath"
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

// NewTerminalRunner is NewFakeRunner with an engine that opens terminals with open.
func NewTerminalRunner(t *testing.T, open func() (backend.PTY, error)) *Runner {
	t.Helper()
	f := seedImages(newFake())
	f.ptyHook = open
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

// DamageLog makes the entries of den id in the activity log unreadable.
func DamageLog(t *testing.T, r *Runner, id string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(r.cfg.Home, "activity.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE events SET fmt = 99 WHERE den = ?`, id); err != nil {
		t.Fatal(err)
	}
}

// SetSecrets gives a runner the answers of a relay.
func SetSecrets(r *Runner, s SecretResolver) { r.cfg.Secrets = s }

// NewFilesRunner is a runner whose den id has its files in the folder root of this machine.
func NewFilesRunner(t *testing.T) (r *Runner, id, root string) {
	t.Helper()
	r, l, id := fsRunner(t)
	return r, id, l.root
}

// NewArchiveRunner is a runner with one den and the archive of it. nothingNew checks that no other den, image or file came.
func NewArchiveRunner(t *testing.T) (r *Runner, archive []byte, nothingNew func()) {
	t.Helper()
	f := cloneFake()
	r = newTestRunner(t, tempHome(t), f, Config{})
	src := cloneSourceDen(t, r, f, "dev")
	archive = exportArchive(t, r, src.ID, false)
	imgs := cloneImages(f)
	return r, archive, func() { t.Helper(); archiveLeftNothing(t, r, f, 1, imgs) }
}
