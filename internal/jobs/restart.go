package jobs

import (
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// RestartLimit is how long an update waits for one job, from the start of the job, or from the time it was queued
// while it waits. The largest image file (276 MB) needs 6 hours only below 100 kbit/s, and a slow build takes about an
// hour. After the limit the job counts as stuck: the next try updates, and the restart cancels the job. A retry of the
// job starts the time again.
const RestartLimit = 6 * time.Hour

// LostAtRestart reports whether a restart of Knoll loses a job of kind: the queue is in memory. The update itself
// does not count, and a recording continues in a new part. Every other kind counts, a new one too.
func LostAtRestart(kind string) bool {
	return kind != model.JobAppUpdate && kind != model.JobRecording
}

// Lost are the jobs of js that a restart cancels now.
func Lost(js []model.Job) []model.Job {
	var lost []model.Job
	for _, j := range js {
		if active(j.State) && LostAtRestart(j.Kind) {
			lost = append(lost, j)
		}
	}
	return lost
}

// BlocksRestart reports whether an update must wait for j at the time now.
func BlocksRestart(j model.Job, now time.Time) bool {
	if !active(j.State) || !LostAtRestart(j.Kind) {
		return false
	}
	since := j.CreatedAt
	switch {
	case j.StartedAt != nil:
		since = *j.StartedAt
	case j.QueuedAt != nil:
		since = *j.QueuedAt
	}
	return now.Round(0).Sub(since) < RestartLimit // the wall clock: the machine can sleep while the job runs
}

// RestartBlocker is the first job of js that BlocksRestart.
func RestartBlocker(js []model.Job, now time.Time) (model.Job, bool) {
	for _, j := range js {
		if BlocksRestart(j, now) {
			return j, true
		}
	}
	return model.Job{}, false
}

// Waiting says which job an update waits for. A node shows these words to every team that shares it, so a job of a den
// has no names of dens: only the callers who may see the den see its title in the job list.
func Waiting(j model.Job) string {
	what := fmt.Sprintf("The job %q", j.Title)
	switch {
	case j.Kind == model.JobDenClone:
		what = "A den clone"
	case j.DenID != "":
		what = "A job of a den"
	}
	if j.State == model.JobQueued {
		return what + " waits in the queue"
	}
	return what + " runs"
}

// WaitReason is the refusal of an update: what it waits for (Waiting), what the user can do, and what happens after left,
// the rest of the wait.
func WaitReason(what string, left time.Duration) string {
	return fmt.Sprintf("%s, and a restart of Knoll cancels it. Wait until it ends, or cancel it, then try again. "+
		"Knoll waits at most %s. After that, the next try runs, and the restart cancels each job that still runs", what, hoursMinutes(left))
}

// WaitOver is what a user must know before an update whose wait is over.
const WaitOver = "The first refusal was more than 6 hours ago, so Knoll does not wait: the restart cancels each job that still runs"

// hoursMinutes is d as "5 hours 1 minute", rounded up.
func hoursMinutes(d time.Duration) string {
	m := max(int((d+time.Minute-1)/time.Minute), 1)
	unit := func(n int, name string) string {
		if n == 1 {
			return "1 " + name
		}
		return fmt.Sprintf("%d %ss", n, name)
	}
	switch {
	case m < 60:
		return unit(m, "minute")
	case m%60 == 0:
		return unit(m/60, "hour")
	}
	return unit(m/60, "hour") + " " + unit(m%60, "minute")
}

// waitMemory is how long an UpdateWait lasts after its last refusal: a user who quits the desktop app only some times a
// week still gets the update. An older refusal must not cancel new jobs without a word.
const waitMemory = 7 * 24 * time.Hour

// UpdateWait is the wait of one update for jobs. Its first refusal starts the time, and the update waits RestartLimit
// from there, whatever jobs come: neither a new job nor a gap between two jobs starts the time again. So nobody who can
// start jobs keeps an update away. The wait ends with the version From, and waitMemory after the last refusal.
type UpdateWait struct {
	From  string    `json:"from"` // the version that waits for its update
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// End is the end of the wait of version from. ok is false when no update of it waits.
func (w UpdateWait) End(from string, now time.Time) (end time.Time, ok bool) {
	if w.First.IsZero() || w.From != from || w.First.After(now) || now.Sub(w.Last) > waitMemory {
		return time.Time{}, false
	}
	return w.First.Add(RestartLimit), true
}

// Over reports whether the update of version from waited long enough: it runs now, and the restart cancels the jobs.
func (w UpdateWait) Over(from string, now time.Time) bool {
	end, ok := w.End(from, now)
	return ok && !now.Before(end)
}

// Refuse notes a refusal, and returns the end of the wait.
func (w *UpdateWait) Refuse(from string, now time.Time) time.Time {
	now = now.Round(0) // the wall clock: the machine can sleep during the wait
	if _, ok := w.End(from, now); !ok {
		w.From, w.First = from, now
	}
	w.Last = now
	return w.First.Add(RestartLimit)
}

// RestartBlocker is the first running or queued job that an update must wait for.
func (q *Queue) RestartBlocker() (model.Job, bool) { return RestartBlocker(q.List(), q.now()) }

// Hold is the last check before an install or a restart. When a job blocks it, ok is false and blocker is that job. over:
// the update waited long enough (UpdateWait.Over), so no job blocks it.
// With ok, the queue refuses each new job that a restart loses, from the same step on until release: no job can start
// between the check and the restart. Call release when no restart comes.
func (q *Queue) Hold(over bool) (release func(), blocker model.Job, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j, blocked := RestartBlocker(q.list(), q.now()); blocked && !over {
		return nil, j, false
	}
	q.holds++
	return sync.OnceFunc(func() {
		q.mu.Lock()
		q.holds--
		q.mu.Unlock()
	}), model.Job{}, true
}

// held is the refusal of a job of kind while an update holds the queue, or nil.
func (q *Queue) held(kind, title string) error {
	if q.holds == 0 || !LostAtRestart(kind) {
		return nil
	}
	return &Error{Status: http.StatusConflict, Code: model.ErrConflict,
		Msg: fmt.Sprintf("Knoll installs an update and restarts, so the job %q cannot start now. Try again after the update.", title)}
}
