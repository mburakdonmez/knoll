// Package jobs is the node-level queue of long tasks: runtime actions, image
// downloads, loads and builds, and app update downloads.
package jobs

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Spec describes a job to Enqueue.
type Spec struct {
	Kind, Title, Engine, Target string
	// Heavy jobs (runtime, image_load, image_build) run one at a time per Engine.
	Heavy bool
	// After are ids that must end done first. A failed dep fails this job, a canceled dep cancels it.
	After []string
	Run   func(ctx context.Context, report func(*model.Progress)) error
	// Key dedupes: Enqueue of a Key that is queued or running returns that job.
	Key string
	// OnCancel is an optional cleanup after a cancel.
	OnCancel func()
	// NoRetry: a failed or canceled job offers no retry (recordings).
	NoRetry bool
	// DenID is set on Job.DenID (recordings).
	DenID string
	// ID is the job id, when it must be a known one (an update that a new process
	// takes over from the updater). "" makes a new id. Enqueue of a known ID returns that job.
	ID string
	// Started is the start of a job that a new process takes over (its created and started time). Zero: now.
	Started time.Time
}

// Error is a request that names an unknown job (404) or a job in the wrong state (409).
type Error struct {
	Status int
	Code   string
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// HTTPStatus is the response status.
func (e *Error) HTTPStatus() int { return e.Status }

// ErrorCode is the model.Err* code.
func (e *Error) ErrorCode() string { return e.Code }

func notFound(id string) error {
	return &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Msg: fmt.Sprintf("job %q not found", id)}
}

func conflict(format string, args ...any) error {
	return &Error{Status: http.StatusConflict, Code: model.ErrConflict, Msg: fmt.Sprintf(format, args...)}
}

// Option configures a Queue.
type Option func(*Queue)

// WithRetention sets how long finished jobs stay in List (default 1h).
func WithRetention(d time.Duration) Option { return func(q *Queue) { q.retention = d } }

// WithClock replaces time.Now (tests).
func WithClock(now func() time.Time) Option { return func(q *Queue) { q.now = now } }

type entry struct {
	job    model.Job
	spec   Spec
	seq    uint64 // queue position: lower runs first
	cancel context.CancelFunc
	done   chan struct{} // closed when Run returns
	ended  chan struct{} // closed when the job ends; a retry makes a new one
	cause  string        // id of the dep that failed or canceled this job
}

// Queue runs jobs in FIFO order. It is safe for concurrent use.
type Queue struct {
	nodeID    string
	retention time.Duration
	now       func() time.Time

	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	entries map[string]*entry
	seq     uint64
	closed  bool
	holds   int // updates between their last check and the restart (Hold)
}

// New returns a Queue for the node nodeID.
func New(nodeID string, opts ...Option) *Queue {
	ctx, stop := context.WithCancel(context.Background())
	q := &Queue{
		nodeID:    nodeID,
		retention: time.Hour,
		now:       time.Now,
		ctx:       ctx,
		stop:      stop,
		entries:   map[string]*entry{},
	}
	for _, o := range opts {
		o(q)
	}
	return q
}

// Enqueue adds a job at the end of the queue and starts it when it can run. While an update
// holds the queue (Hold), it refuses a job that the restart would lose.
func (q *Queue) Enqueue(s Spec) (model.Job, error) {
	q.mu.Lock()
	if e, ok := q.entries[s.ID]; ok && s.ID != "" {
		j := snapshot(e)
		q.mu.Unlock()
		return j, nil
	}
	if s.Key != "" {
		for _, e := range q.entries {
			if e.spec.Key == s.Key && active(e.job.State) {
				j := snapshot(e)
				q.mu.Unlock()
				return j, nil
			}
		}
	}
	if err := q.held(s.Kind, s.Title); err != nil {
		q.mu.Unlock()
		return model.Job{}, err
	}
	q.prune()
	q.seq++
	e := &entry{
		spec:  s,
		seq:   q.seq,
		ended: make(chan struct{}),
		job: model.Job{
			ID:        cmp.Or(s.ID, newID()),
			Kind:      s.Kind,
			Title:     s.Title,
			NodeID:    q.nodeID,
			Engine:    s.Engine,
			Target:    s.Target,
			DenID:     s.DenID,
			State:     model.JobQueued,
			CreatedAt: cmp.Or(s.Started, q.now()),
		},
	}
	q.entries[e.job.ID] = e
	cleanups := q.schedule()
	j := snapshot(e)
	q.mu.Unlock()
	runAll(cleanups)
	return j, nil
}

// List returns the running jobs, then the queued jobs in run order, then the
// finished jobs newest first.
func (q *Queue) List() []model.Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.list()
}

func (q *Queue) list() []model.Job {
	q.prune()
	var running, queued, finished []*entry
	for _, e := range q.entries {
		switch e.job.State {
		case model.JobRunning:
			running = append(running, e)
		case model.JobQueued:
			queued = append(queued, e)
		default:
			finished = append(finished, e)
		}
	}
	bySeq := func(es []*entry) {
		sort.Slice(es, func(i, j int) bool { return es[i].seq < es[j].seq })
	}
	bySeq(running)
	bySeq(queued)
	sort.Slice(finished, func(i, j int) bool {
		a, b := finished[i].job.FinishedAt, finished[j].job.FinishedAt
		if !a.Equal(*b) {
			return a.After(*b)
		}
		return finished[i].seq > finished[j].seq
	})
	out := make([]model.Job, 0, len(q.entries))
	for _, group := range [][]*entry{running, queued, finished} {
		for _, e := range group {
			out = append(out, snapshot(e))
		}
	}
	return out
}

// Get returns the job id.
func (q *Queue) Get(id string) (model.Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.prune()
	e, ok := q.entries[id]
	if !ok {
		return model.Job{}, false
	}
	return snapshot(e), true
}

// Wait waits until job id ends in any state, or until ctx ends. A job that is not in the list has ended.
func (q *Queue) Wait(ctx context.Context, id string) error {
	q.mu.Lock()
	e, ok := q.entries[id]
	if !ok {
		q.mu.Unlock()
		return nil
	}
	end := e.ended
	q.mu.Unlock()
	select {
	case <-end:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Cancel cancels a queued job at once, or a running job: it cancels the
// job's context and waits until Run returns or ctx ends.
func (q *Queue) Cancel(ctx context.Context, id string) (model.Job, error) {
	q.mu.Lock()
	e, ok := q.entries[id]
	if !ok {
		q.mu.Unlock()
		return model.Job{}, notFound(id)
	}
	switch e.job.State {
	case model.JobQueued:
		cleanups := append([]func(){q.finish(e, model.JobCanceled, "")}, q.schedule()...)
		j := snapshot(e)
		q.mu.Unlock()
		runAll(cleanups)
		return j, nil
	case model.JobRunning:
		e.cancel()
		done := e.done
		q.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return model.Job{}, ctx.Err()
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		return snapshot(e), nil
	default:
		st := e.job.State
		q.mu.Unlock()
		return model.Job{}, conflict("job %s is %s", id, st)
	}
}

// Retry puts a failed or canceled job back at the end of the queue with the
// same id. Its failed or canceled deps and the jobs that ended because of it
// are queued again too, in their old order.
func (q *Queue) Retry(id string) (model.Job, error) {
	q.mu.Lock()
	e, ok := q.entries[id]
	if !ok {
		q.mu.Unlock()
		return model.Job{}, notFound(id)
	}
	if st := e.job.State; !ended(st) {
		q.mu.Unlock()
		return model.Job{}, conflict("job %s is %s", id, st)
	}
	if e.spec.NoRetry {
		why := fmt.Sprintf("The job %s has no retry.", id) // no title: it can have the name of a den
		if e.job.Kind == model.JobAppUpdate {
			why += " Start the update again."
		}
		q.mu.Unlock()
		return model.Job{}, conflict("%s", why)
	}
	if err := q.held(e.job.Kind, e.job.Title); err != nil {
		q.mu.Unlock()
		return model.Job{}, err
	}
	set := map[string]*entry{}
	var addDeps func(*entry)
	addDeps = func(x *entry) {
		if set[x.job.ID] != nil {
			return
		}
		set[x.job.ID] = x
		for _, d := range x.spec.After {
			if de, ok := q.entries[d]; ok && ended(de.job.State) {
				addDeps(de)
			}
		}
	}
	addDeps(e)
	for grew := true; grew; {
		grew = false
		for _, x := range q.entries {
			if set[x.job.ID] == nil && x.cause != "" && set[x.cause] != nil && ended(x.job.State) {
				set[x.job.ID] = x
				grew = true
			}
		}
	}
	retry := make([]*entry, 0, len(set))
	for _, x := range set {
		retry = append(retry, x)
	}
	sort.Slice(retry, func(i, j int) bool { return retry[i].seq < retry[j].seq })
	now := q.now()
	for _, x := range retry {
		q.seq++
		x.seq = q.seq
		x.cause = ""
		x.job.State = model.JobQueued
		x.job.Error = ""
		x.job.Progress = nil
		x.job.QueuedAt = &now
		x.job.StartedAt = nil
		x.job.FinishedAt = nil
		x.ended = make(chan struct{})
	}
	cleanups := q.schedule()
	j := snapshot(e)
	q.mu.Unlock()
	runAll(cleanups)
	return j, nil
}

// Dismiss drops the failed and canceled jobs that match from the queue, and
// returns their ids. Queued, running and done jobs stay.
func (q *Queue) Dismiss(match func(model.Job) bool) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ids []string
	for id, e := range q.entries {
		if ended(e.job.State) && match(e.job) {
			delete(q.entries, id)
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// Find returns the first queued or running job of kind on engine for target.
func (q *Queue) Find(kind, engine, target string) (model.Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var best *entry
	for _, e := range q.entries {
		if active(e.job.State) && e.job.Kind == kind && e.job.Engine == engine && e.job.Target == target {
			if best == nil || e.seq < best.seq {
				best = e
			}
		}
	}
	if best == nil {
		return model.Job{}, false
	}
	return snapshot(best), true
}

// Closed reports whether Close was called: running jobs end because the process stops.
func (q *Queue) Closed() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.closed
}

// Close cancels all jobs and waits until the running ones return. Jobs
// enqueued or retried after Close are canceled at once.
func (q *Queue) Close() {
	q.mu.Lock()
	q.closed = true
	cleanups := q.schedule()
	q.mu.Unlock()
	q.stop()
	q.wg.Wait()
	runAll(cleanups)
}

// schedule settles deps and starts every job that can run. It returns the
// OnCancel hooks of jobs it canceled; call them without the lock.
func (q *Queue) schedule() []func() {
	var cleanups []func()
	if q.closed {
		for _, e := range q.entries {
			if e.job.State == model.JobQueued {
				cleanups = append(cleanups, q.finish(e, model.JobCanceled, ""))
			}
		}
		return cleanups
	}
	for changed := true; changed; {
		changed = false
		queued := make([]*entry, 0, len(q.entries))
		heavyRunning := map[string]bool{}
		for _, e := range q.entries {
			switch {
			case e.job.State == model.JobQueued:
				queued = append(queued, e)
			case e.job.State == model.JobRunning && e.spec.Heavy:
				heavyRunning[e.spec.Engine] = true
			}
		}
		sort.Slice(queued, func(i, j int) bool { return queued[i].seq < queued[j].seq })
		heavyWaits := map[string]bool{}
		for _, e := range queued {
			ready := true
		deps:
			for _, d := range e.spec.After {
				de, ok := q.entries[d]
				if !ok {
					continue // pruned or unknown: nothing to wait for
				}
				switch de.job.State {
				case model.JobFailed:
					q.finish(e, model.JobFailed, de.job.Title+" failed")
					e.cause = d
					break deps
				case model.JobCanceled:
					cleanups = append(cleanups, q.finish(e, model.JobCanceled, ""))
					e.cause = d
					break deps
				case model.JobQueued, model.JobRunning:
					ready = false
				}
			}
			if e.job.State != model.JobQueued {
				changed = true
				continue
			}
			if e.spec.Heavy {
				eng := e.spec.Engine
				if !ready || heavyRunning[eng] || heavyWaits[eng] {
					heavyWaits[eng] = true
					continue
				}
				heavyRunning[eng] = true
			} else if !ready {
				continue
			}
			q.start(e)
		}
	}
	return cleanups
}

func (q *Queue) start(e *entry) {
	ctx, cancel := context.WithCancel(q.ctx)
	now := cmp.Or(e.spec.Started, q.now())
	e.cancel = cancel
	e.done = make(chan struct{})
	e.job.State = model.JobRunning
	e.job.StartedAt = &now
	q.wg.Add(1)
	go q.run(ctx, e, e.done)
}

func (q *Queue) run(ctx context.Context, e *entry, done chan struct{}) {
	defer q.wg.Done()
	defer close(done)
	report := func(p *model.Progress) {
		cp := copyProgress(p)
		q.mu.Lock()
		if e.done == done && e.job.State == model.JobRunning {
			e.job.Progress = cp
		}
		q.mu.Unlock()
	}
	var err error
	if e.spec.Run != nil {
		err = e.spec.Run(ctx, report)
	}
	q.mu.Lock()
	e.cancel()
	var cleanups []func()
	switch {
	case err == nil:
		q.finish(e, model.JobDone, "")
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		cleanups = append(cleanups, q.finish(e, model.JobCanceled, ""))
	default:
		q.finish(e, model.JobFailed, err.Error())
	}
	cleanups = append(cleanups, q.schedule()...)
	q.mu.Unlock()
	runAll(cleanups)
}

// finish ends a job. It returns the cleanup of a canceled one, or nil: call it without the lock. A job without a retry
// does not run again, so the list does not keep what its functions hold.
func (q *Queue) finish(e *entry, state, msg string) (cleanup func()) {
	if state == model.JobCanceled {
		cleanup = e.spec.OnCancel
	}
	if e.spec.NoRetry {
		e.spec.Run, e.spec.OnCancel = nil, nil
	}
	now := q.now()
	e.job.State = state
	e.job.Error = msg
	e.job.FinishedAt = &now
	e.job.Progress = endProgress(e.job.Progress, state)
	close(e.ended)
	return cleanup
}

// endProgress is a copy of p for a finished job: no speed or time left; a
// done job has every step done, an ended one has its active steps failed or pending.
func endProgress(p *model.Progress, state string) *model.Progress {
	if p == nil {
		return nil
	}
	c := *p
	c.Steps = slices.Clone(p.Steps)
	c.BytesPerSec, c.EtaSec = 0, 0
	for i := range c.Steps {
		switch {
		case state == model.JobDone:
			c.Steps[i].State = model.StepDone
		case c.Steps[i].State != model.StepActive:
		case state == model.JobFailed:
			c.Steps[i].State = model.StepFailed
		default:
			c.Steps[i].State = model.StepPending
		}
	}
	if state == model.JobDone {
		c.Percent = 100
	}
	return &c
}

// prune drops finished jobs older than the retention.
func (q *Queue) prune() {
	cut := q.now().Add(-q.retention)
	for id, e := range q.entries {
		if e.job.FinishedAt != nil && e.job.FinishedAt.Before(cut) {
			delete(q.entries, id)
		}
	}
}

func snapshot(e *entry) model.Job {
	j := e.job
	j.Progress = copyProgress(e.job.Progress)
	switch j.State {
	case model.JobQueued, model.JobRunning:
		j.Actions = []string{model.JobActionCancel}
	case model.JobFailed, model.JobCanceled:
		j.Actions = []string{model.JobActionRetry}
		if e.spec.NoRetry {
			j.Actions = []string{}
		}
	default:
		j.Actions = []string{}
	}
	return j
}

func copyProgress(p *model.Progress) *model.Progress {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Steps = append([]model.ProgressStep(nil), p.Steps...)
	return &cp
}

func active(state string) bool { return state == model.JobQueued || state == model.JobRunning }

func ended(state string) bool { return state == model.JobFailed || state == model.JobCanceled }

func runAll(fns []func()) {
	for _, f := range fns {
		if f != nil {
			f()
		}
	}
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "job_" + hex.EncodeToString(b[:])
}
