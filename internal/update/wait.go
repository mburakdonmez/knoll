package update

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
)

// reasonTime is how long the status shows why an install waits, also when the job ends at once: a client that follows the
// update reads the status every second or two.
const reasonTime = 5 * time.Second

// busyTime is how long one look at the runtimes takes at most: a runtime that hangs must not stop an update or a quit.
const busyTime = 5 * time.Second

// waiting is an install that waits after its download.
type waiting struct {
	what string    // jobs.Waiting, or the runtime that starts
	job  bool      // a job blocks the install, else a runtime
	at   time.Time // the refusal
}

func waitPath(home string) string { return filepath.Join(home, "updates", "wait.json") }

// ReadWait is the wait of the update of home. It is a file: the desktop app looks for jobs when it quits, and `knoll
// update` is a process of its own. Without the file, each of them would start the wait again.
func ReadWait(home string) (w jobs.UpdateWait) {
	b, err := os.ReadFile(waitPath(home))
	if err != nil || json.Unmarshal(b, &w) != nil {
		return jobs.UpdateWait{}
	}
	return w
}

// Refuse notes that the update of version from in home waits for what (jobs.Waiting), and returns the refusal.
func Refuse(home, from, what string, now time.Time) error {
	w := ReadWait(home)
	end := w.Refuse(from, now)
	b, err := json.Marshal(w)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(waitPath(home)), 0o700)
	}
	if err == nil {
		err = configfile.WriteAtomic(waitPath(home), b, 0o600)
	}
	why := jobs.WaitReason(what, end.Sub(now))
	if err != nil {
		return conflict("%s. Knoll cannot save the start of the wait: %v", why, err)
	}
	return conflict("%s", why)
}

// restarts reports whether an install with mode restarts this process. Only then do its jobs make the install wait: a
// system install in auto mode restarts only the other services, and the package of the .deb restarts knoll.service.
func (m *Manager) restarts(ctx context.Context, mode runMode) bool {
	return mode.start != StartNone || m.cfg.Plan.Method == model.UpdateMethodDeb && UserServiceActive(ctx, m.runner())
}

func (m *Manager) waitOver() bool {
	return ReadWait(m.cfg.Home).Over(m.current.String(), m.cfg.Now())
}

func (m *Manager) refuse(what string) error {
	return Refuse(m.cfg.Home, m.current.String(), what, m.cfg.Now())
}

// waits is why no update may start now, or nil: the check at the click. A restart must not lose a job, and must not stop
// a runtime that starts without one. The install checks again (hold).
func (m *Manager) waits(ctx context.Context) error {
	if m.waitOver() {
		return nil
	}
	if m.cfg.Jobs != nil {
		if j, ok := m.cfg.Jobs.RestartBlocker(); ok {
			return m.refuse(jobs.Waiting(j))
		}
	}
	if what := m.busy(ctx); what != "" {
		return m.refuse(what)
	}
	return nil
}

// busy is Config.Busy, or "" when it does not answer within busyTime or before ctx ends. The call itself can wait for a
// lock that does not look at its context.
func (m *Manager) busy(ctx context.Context) string {
	if m.cfg.Busy == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, m.busyTime)
	defer cancel()
	what := make(chan string, 1)
	go func() { what <- m.cfg.Busy(ctx) }()
	select {
	case w := <-what:
		return w
	case <-ctx.Done():
		return ""
	}
}

// hold is the last check before every install that restarts Knoll and every restart: the same rule as waits. w is what
// blocks, or nil. From this check on, the job queue refuses the jobs that the restart would lose, until release. A
// process that ends does not need release. The look at the runtimes comes first, because it can take busyTime, and the
// queue must stay open for that time.
func (m *Manager) hold(ctx context.Context) (release func(), w *waiting) {
	over := m.waitOver()
	if over {
		m.log.Info("the update does not wait longer for jobs")
	} else if what := m.busy(ctx); what != "" {
		return nil, &waiting{what: what}
	}
	if m.cfg.Jobs == nil {
		return func() {}, nil
	}
	release, j, ok := m.cfg.Jobs.Hold(over)
	if !ok {
		return nil, &waiting{what: jobs.Waiting(j), job: true}
	}
	return release, nil
}

const downloadedText = ". The update is downloaded."

// wait ends an update job whose install must wait for w. The state is error, so that every client that follows the
// update ends, also an older one. The download stays for the next try. Status shows the reason as long as it is true.
// The steps of the download passed, so they end as done: a job that fails marks its active step as failed.
func (m *Manager) wait(w *waiting, report func(*model.Progress)) error {
	why := m.refuse(w.what)
	w.at = m.cfg.Now()
	m.mu.Lock()
	if m.progress != nil {
		for i, s := range m.progress.Steps {
			if s.ID == StepFetch || s.ID == StepStage {
				m.progress.Steps[i].State = model.StepDone
			}
		}
	}
	m.mu.Unlock()
	m.report(report)
	m.mu.Lock()
	m.state, m.err, m.progress, m.planned, m.waiting = model.UpdateError, why.Error()+downloadedText, nil, nil, w
	m.mu.Unlock()
	m.log.Info("the update waits", "reason", why)
	return fmt.Errorf("%w%s", why, downloadedText)
}

// waitStatus is the state and the error of an install that waits, now: ready when nothing blocks it any more. A runtime
// has no cheap look, so its reason stays until the next check or try. end is the end of the wait. Caller holds m.mu.
func (m *Manager) waitStatus(end time.Time) (state, errText string) {
	now, what := m.cfg.Now(), m.waiting.what
	if now.Sub(m.waiting.at) < reasonTime {
		return m.state, m.err
	}
	if m.waiting.job {
		j, ok := m.cfg.Jobs.RestartBlocker()
		if !ok {
			return model.UpdateReady, ""
		}
		what = jobs.Waiting(j)
	}
	if !now.Before(end) {
		return model.UpdateReady, ""
	}
	return m.state, jobs.WaitReason(what, end.Sub(now)) + downloadedText
}
