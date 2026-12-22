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
// hour. After the limit the job counts as stuck: the update runs, and the restart cancels the job. A retry starts the
// time again.
const RestartLimit = 6 * time.Hour

// LostAtRestart reports whether a restart of Knoll loses a job of kind: the queue is in memory. The update itself
// does not count, and a recording continues in a new part. Every other kind counts, a new one too.
func LostAtRestart(kind string) bool {
	return kind != model.JobAppUpdate && kind != model.JobRecording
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
	return now.Sub(since) < RestartLimit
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

// WaitReason says why an update waits for j, and what the user can do.
func WaitReason(j model.Job) string {
	does := "runs"
	if j.State == model.JobQueued {
		does = "waits in the queue"
	}
	return fmt.Sprintf("The job %q %s, and a restart of Knoll cancels it. Wait until the job ends, or cancel it, then update. "+
		"An update waits at most %.0f hours for a job", j.Title, does, RestartLimit.Hours())
}

// RestartBlocker is the first running or queued job that an update must wait for.
func (q *Queue) RestartBlocker() (model.Job, bool) { return RestartBlocker(q.List(), q.now()) }

// Hold is the last check before an install or a restart. When a job blocks it, ok is false and blocker is that job.
// Else the queue refuses each new job that a restart loses, from the same step on until release: no job can start
// between the check and the restart. Call release when no restart comes.
func (q *Queue) Hold() (release func(), blocker model.Job, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if j, blocked := RestartBlocker(q.list(), q.now()); blocked {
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
