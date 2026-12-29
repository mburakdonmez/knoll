package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"

	"github.com/mburakdonmez/knoll/internal/configfile"
)

// Windows has no exec: a `knoll serve` that restarts into the new version is another process then. The server names this
// process for the updater, so that the updater can end a new version that does not answer.

// restarted is the process of the new version. Windows uses the id of an ended process again, so its start is here too.
type restarted struct {
	PID     int   `json:"pid"`
	Started int64 `json:"started"` // in nanoseconds since 1970
}

func restartedPath(home, id string) string {
	return filepath.Join(UpdaterDir(home, id), "restarted.json")
}

// Restarted tells the updater of the `knoll serve` of process pid that the process next takes the place of this server.
// It does nothing when no updater asked for the restart. The caller holds a handle of next.
func Restarted(home string, pid, next int) error {
	f := terminalRun(home, pid)
	if f == nil || f.RestartAt == nil {
		return nil
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(next))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	started, err := processStart(h)
	if err != nil {
		return err
	}
	b, err := json.Marshal(restarted{PID: next, Started: started})
	if err != nil {
		return err
	}
	path := restartedPath(home, f.Run.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return configfile.WriteAtomic(path, b, 0o600)
}

func processStart(h windows.Handle) (int64, error) {
	var start, exit, kernel, user windows.Filetime
	err := windows.GetProcessTimes(h, &start, &exit, &kernel, &user)
	return start.Nanoseconds(), err
}

// holdPID keeps the id of process pid from another process until release: Windows gives an id again only after the last
// handle of its process closes. same reports whether the process is the one that wrote pid into the run file at requested:
// it runs, and it started before that time. After a step back of the clock, a later process can have an earlier start.
// So a time of the request that is still to come counts as a doubt, and then same is false.
func holdPID(pid int, requested time.Time) (release func(), same bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return func() {}, false // it ended already
	}
	started, err := processStart(h)
	same = err == nil && !requested.IsZero() && time.Unix(0, started).Before(requested) && !requested.After(time.Now())
	return func() { windows.CloseHandle(h) }, same
}

// endRestarted ends the process that the server started in its place, unless serves reports that this process answers.
// A server of Knoll 0.3.3 or older does not name it: then nothing changes.
func (u *Updater) endRestarted(serves func(pid int) bool) {
	b, err := os.ReadFile(restartedPath(u.Home, u.Req.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var p restarted
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil {
		u.Log.Warn("read the process of the new server", "err", err)
		return
	}
	if serves(p.PID) {
		return
	}
	ended, err := p.end(serverStop)
	switch {
	case err != nil:
		u.note("The new server (process %d) did not end: %v", p.PID, err)
		u.stuck = p.PID
	case ended:
		u.note("Ended the new server (process %d)", p.PID)
	}
}

// end ends the process p and waits for its end. It reports false when p ended before, also when another process has its
// id now. One handle is for the check and for the end, so no other process can come between them.
func (p restarted) end(timeout time.Duration) (bool, error) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(p.PID))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return false, nil // no process has this id, or one of another user
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(h)
	if started, err := processStart(h); err != nil || started != p.Started {
		return false, err
	}
	if ev, err := windows.WaitForSingleObject(h, 0); err == nil && ev == windows.WAIT_OBJECT_0 {
		return false, nil
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return false, err
	}
	if ev, err := windows.WaitForSingleObject(h, uint32(timeout.Milliseconds())); err != nil || ev != windows.WAIT_OBJECT_0 {
		return false, fmt.Errorf("it still runs after %s", timeout)
	}
	return true, nil
}
