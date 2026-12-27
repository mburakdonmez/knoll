package server

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
)

// lockWait is how long a start waits for the server that has the lock: it can be about to end. Tests change it.
var lockWait = 10 * time.Second

// LockPath is the file that a running server locks. Knoll 0.3.2 and older do not know it.
func LockPath(home string) string { return filepath.Join(home, "server.lock") }

// DesktopLockPath is the file that the desktop app locks while it is open. Knoll 0.3.2 and older do not know it.
func DesktopLockPath(home string) string { return filepath.Join(home, "desktop.lock") }

// HomeInUseError is a start with the state folder of a server that runs.
type HomeInUseError struct{ Home string }

func (e *HomeInUseError) Error() string {
	return "Another Knoll server uses the folder " + e.Home + ". Stop that server, or give this one another folder with --home or KNOLL_HOME"
}

// lockHome takes the lock of home. unlock can run more than one time.
func lockHome(ctx context.Context, home string) (unlock func(), err error) {
	deadline := time.Now().Add(lockWait)
	for {
		unlock, err := configfile.TryLock(LockPath(home))
		switch {
		case err == nil:
			return sync.OnceFunc(unlock), nil
		case !errors.Is(err, configfile.ErrLocked):
			slog.Warn("cannot lock the state folder: Knoll does not see a second server with it", "file", LockPath(home), "err", err)
			return func() {}, nil
		case !time.Now().Before(deadline):
			return nil, &HomeInUseError{Home: home}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
