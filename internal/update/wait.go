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

// waitPoll is how often a waiting install looks if the reason is still true. A client that follows the update reads the
// status every second or two, so it sees the reason before it goes.
const waitPoll = 5 * time.Second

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

// restarts reports whether an install with mode restarts a Knoll. Only then do jobs make it wait: the package of the .deb
// restarts knoll.service, and a system install restarts its services.
func (m *Manager) restarts(mode runMode) bool {
	switch m.cfg.Plan.Method {
	case model.UpdateMethodDeb:
		return true
	case model.UpdateMethodSystem:
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.root == nil || len(m.root.Units) > 0 {
			return true
		}
	}
	return mode.start != StartNone
}

func (m *Manager) waitOver() bool {
	return ReadWait(m.cfg.Home).Over(m.current.String(), m.cfg.Now())
}

// blocked is what a restart must wait for now, or "": a job that the restart loses, or a runtime that starts without one.
func (m *Manager) blocked(ctx context.Context) string {
	if m.cfg.Jobs != nil {
		if j, ok := m.cfg.Jobs.RestartBlocker(); ok {
			return jobs.Waiting(j)
		}
	}
	if m.cfg.Busy != nil {
		return m.cfg.Busy(ctx)
	}
	return ""
}

func (m *Manager) refuse(what string) error {
	return Refuse(m.cfg.Home, m.current.String(), what, m.cfg.Now())
}

// waits is why no update may start now, or nil: the check at the click. The install checks again (hold).
func (m *Manager) waits(ctx context.Context) error {
	if m.waitOver() {
		return nil
	}
	if what := m.blocked(ctx); what != "" {
		return m.refuse(what)
	}
	return nil
}

// hold is the last check before every install that restarts Knoll and every restart: the same rule as waits. From this
// check on, the job queue refuses the jobs that the restart would lose, until release. A process that ends does not need
// release.
func (m *Manager) hold(ctx context.Context) (release func(), err error) {
	over := m.waitOver()
	release = func() {}
	if m.cfg.Jobs != nil {
		r, j, ok := m.cfg.Jobs.Hold(over)
		if !ok {
			return nil, m.refuse(jobs.Waiting(j))
		}
		release = r
	}
	if over {
		m.log.Info("the update does not wait longer for jobs")
		return release, nil
	}
	if m.cfg.Busy != nil {
		if what := m.cfg.Busy(ctx); what != "" {
			release()
			return nil, m.refuse(what)
		}
	}
	return release, nil
}

// wait ends the update job id whose install must wait: why (hold). The state is error, so that every client that follows
// the update ends, also an older one. The download stays: the next try installs it, and so do auto mode and the quit of
// the desktop app.
func (m *Manager) wait(id string, why error) error {
	next := "The update is downloaded and ready to install"
	if m.settings().Mode == model.UpdateModeAuto && !m.cfg.Desktop && !m.relayHost() {
		next = "A later check installs the update"
	}
	err := fmt.Errorf("%w. %s", why, next)
	m.mu.Lock()
	m.state, m.err, m.progress, m.planned, m.waiting = model.UpdateError, err.Error(), nil, nil, id
	m.mu.Unlock()
	m.log.Info("the update waits", "reason", why)
	go m.watchWait(id, next)
	return err
}

// watchWait keeps the reason of the waiting update id true. When nothing blocks the install any more, the reason goes and
// the update is ready.
func (m *Manager) watchWait(id, next string) {
	t := time.NewTicker(m.waitPoll)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
		}
		why := ""
		if end, ok := ReadWait(m.cfg.Home).End(m.current.String(), m.cfg.Now()); ok && !m.waitOver() {
			ctx, cancel := context.WithTimeout(m.ctx, 5*time.Second)
			if what := m.blocked(ctx); what != "" {
				why = jobs.WaitReason(what, end.Sub(m.cfg.Now())) + ". " + next
			}
			cancel()
		}
		m.mu.Lock()
		if m.waiting != id {
			m.mu.Unlock()
			return // another try or a newer version took over
		}
		m.err = why
		if why == "" {
			m.state, m.waiting = model.UpdateReady, ""
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
	}
}
