package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mburakdonmez/knoll/internal/store"
)

// denLock puts the work on one den in order. The callers get the lock in the order of their calls.
//
// A start or a restart holds it until the den is ready, for up to some minutes. A stop or a delete does not wait for
// that: it ends the start or restart (docs/ARCHITECTURE.md, "A stop ends a start"). The steps of a start that can end at
// once use untilStop. The others, whose call the engine can finish after a cancel, use step.
type denLock struct {
	held    chan struct{} // has a value while somebody holds the lock
	changes atomic.Bool   // the holder changes the den (lock, tryLock), not lockQuiet

	setting chan struct{} // has a value while somebody changes delete_on_stop (setDeleteOnStop)

	mu       sync.Mutex
	waits    map[*stopWaiter]struct{}              // the stops and deletes that wait for the lock (lockToStop)
	ends     map[*context.CancelCauseFunc]struct{} // the contexts of untilStop
	now      string                                // the engine call of a start or restart that runs now, "" for none
	open     chan struct{}                         // the last start call to the engine, closed at its end (startContainer); nil: its container ran
	deleting bool                                  // the holder deletes the den because of its DeleteOnStop (claimDelete)
	offs     int                                   // how often the user turned DeleteOnStop off (setDeleteOnStop)
	injects  bool                                  // the background injection runs (reinjectSoon)
	again    chan struct{}                         // has a value when that injection must start again
}

func newDenLock() *denLock {
	return &denLock{held: make(chan struct{}, 1), setting: make(chan struct{}, 1), again: make(chan struct{}, 1),
		waits: map[*stopWaiter]struct{}{}, ends: map[*context.CancelCauseFunc]struct{}{}}
}

func (l *denLock) unlock() {
	l.changes.Store(false)
	<-l.held
}

// stopWait is how long a stop or a delete waits for an engine call of a start or restart that it cannot end. It is longer
// than stopGrace. Tests make it shorter.
var stopWait = 17 * time.Second

// stopWaiter is a stop or a delete (by) that waits for the lock.
type stopWaiter struct {
	by    string
	end   context.CancelCauseFunc // ends the wait with the error of the call
	limit time.Duration           // of the wait for an engine call of a start or restart, 0: the call waits for all work
	late  func(what string) error // the error after limit
	timer *time.Timer             // runs while the engine call does
	ended bool                    // it ended a start or other work
}

// endedError ends the start or restart of a den because of a stop or a delete.
type endedError struct{ by string }

func (e *endedError) Error() string { return "a " + e.by + " came" }

func isEnded(err error) bool {
	var e *endedError
	return errors.As(err, &e)
}

// endedBy is the endedError that ended ctx, or nil.
func endedBy(ctx context.Context) error {
	if cause := context.Cause(ctx); isEnded(cause) {
		return cause
	}
	return nil
}

// endedLocked ends a start or restart when a stop or a delete waits: then it returns the error. Callers hold l.mu.
func (l *denLock) endedLocked() error {
	var first *stopWaiter
	for w := range l.waits {
		if first == nil || w.by == "delete" {
			first = w
		}
	}
	if first == nil {
		return nil
	}
	first.ended = true
	return &endedError{first.by}
}

// stopComes tells that w waits for the lock, until gone. It ends each start and restart that holds the lock or waits for
// it, also one that comes later.
func (l *denLock) stopComes(w *stopWaiter) (gone func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waits[w] = struct{}{}
	for end := range l.ends {
		(*end)(&endedError{w.by})
		delete(l.ends, end)
		w.ended = true
	}
	l.timeLocked(w)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.waits, w)
		if w.timer != nil {
			w.timer.Stop()
		}
	}
}

// timeLocked starts the limit of w when an engine call of a start or restart runs, and stops it when none runs. Callers
// hold l.mu.
func (l *denLock) timeLocked(w *stopWaiter) {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if what := l.now; what != "" && w.limit > 0 {
		w.timer = time.AfterFunc(w.limit, func() { w.end(w.late(what)) })
	}
}

// refuseStops ends the wait of each stop and delete with err: the holder of the lock copies the den. A delete of a removed
// link (no limit) waits, because nobody tries it again.
func (l *denLock) refuseStops(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for w := range l.waits {
		if w.limit > 0 {
			w.end(err)
		}
	}
}

// untilStop returns a ctx that also ends when a stop or a delete comes (endedBy). It is for work that is safe to end at
// each moment.
func (l *denLock) untilStop(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.endedLocked(); err != nil {
		cancel(err)
	}
	l.ends[&cancel] = struct{}{}
	return ctx, func() {
		l.mu.Lock()
		delete(l.ends, &cancel)
		l.mu.Unlock()
		cancel(context.Canceled)
	}
}

// step runs an engine call of a start or restart that must not end early: the engine can finish it after a cancel. It does
// not begin while a stop or a delete waits. what completes "a start or restart that ... now".
func (l *denLock) step(what string, fn func() error) error {
	l.mu.Lock()
	if err := l.endedLocked(); err != nil {
		l.mu.Unlock()
		return err
	}
	l.now = what
	l.mu.Unlock()
	defer l.setStep("")
	return fn()
}

func (l *denLock) setStep(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = what
	for w := range l.waits {
		l.timeLocked(w)
	}
}

// startOpen returns the last start call to the engine while the engine did not end it, else nil. A call that Knoll gave up
// can still start the container.
func (l *denLock) startOpen() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-l.open:
		l.open = nil
	default:
	}
	return l.open
}

func (l *denLock) setOpen(call chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open = call
}

// offCount returns offs.
func (l *denLock) offCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.offs
}

func (r *Runner) denLock(id string) *denLock {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.locks[id]
	if !ok {
		l = newDenLock()
		r.locks[id] = l
	}
	return l
}

// lock serializes lifecycle changes of one den. The den is busy: a sync with the engine leaves its state alone. The wait
// has no end: calls and jobs use lockFor.
func (r *Runner) lock(id string) func() {
	l := r.denLock(id)
	l.held <- struct{}{}
	l.changes.Store(true)
	return l.unlock
}

// lockFor is lock for a caller that can go away: then it does not get the lock. The wait also ends when the runner closes.
func (r *Runner) lockFor(ctx context.Context, id string) (func(), error) {
	l := r.denLock(id)
	if err := r.take(ctx, l); err != nil {
		return nil, err
	}
	l.changes.Store(true)
	return l.unlock, nil
}

// lockQuiet is lockFor for background work that does not start or stop the den. The den is not busy, so a sync saves its
// true state meanwhile: the holder must not write a state that it read before (see store.SetRunningError).
func (r *Runner) lockQuiet(ctx context.Context, id string) (func(), error) {
	l := r.denLock(id)
	if err := r.take(ctx, l); err != nil {
		return nil, err
	}
	return l.unlock, nil
}

// take takes l, or gives an error when ctx or the runner ends.
func (r *Runner) take(ctx context.Context, l *denLock) error {
	select {
	case l.held <- struct{}{}:
		if ctx.Err() != nil || r.ctx.Err() != nil {
			<-l.held
			break
		}
		return nil
	case <-ctx.Done():
	case <-r.ctx.Done():
	}
	if r.ctx.Err() != nil {
		return errClosing
	}
	return context.Cause(ctx)
}

// tryLock is lock when the lock of the den is free. A stop or a delete that waits comes first.
func (r *Runner) tryLock(id string) (func(), bool) {
	l := r.denLock(id)
	l.mu.Lock()
	waits := len(l.waits) > 0
	l.mu.Unlock()
	if waits || !l.try() {
		return nil, false
	}
	return l.unlock, true
}

func (l *denLock) try() bool {
	select {
	case l.held <- struct{}{}:
		l.changes.Store(true)
		return true
	default:
		return false
	}
}

// lockToStop is lockFor for a stop or a delete (by) of den rec that ends a start or restart, after refuse. limit is for an
// engine call that cannot end early (0: none). ended: the call ended a start or other work, see callerLeft.
func (r *Runner) lockToStop(ctx context.Context, rec store.Record, by string, limit time.Duration, refuse func() error) (unlock func(), ended bool, err error) {
	l := r.denLock(rec.ID)
	if l.try() {
		return l.unlock, false, nil
	}
	if err := refuse(); err != nil {
		return nil, false, err
	}
	ctx, end := context.WithCancelCause(ctx)
	defer end(nil)
	w := &stopWaiter{by: by, end: end, limit: limit, late: func(what string) error {
		return conflict("The %s of den %s waits for a start or restart that %s now. The runtime did not end this step in %s, so the %s ended. Try again. "+
			"If this does not help, end the command or close the page that starts the den, then try again.",
			by, rec.Name, what, limit, by)
	}}
	gone := l.stopComes(w)
	if copies := r.notSnapshotting(rec.ID, true); copies != nil { // the copy began after refuse
		l.refuseStops(copies)
	}
	err = r.take(ctx, l)
	gone()
	if err != nil {
		return nil, w.ended, err
	}
	l.changes.Store(true)
	return l.unlock, w.ended, nil
}

// callerLeft is err of a stop or a delete (by) of a den. When its caller went away after the call ended a start, the call
// did something: this error says so, and the activity log gets an entry (SkipEvent).
func callerLeft(by, name string, ended bool, err error) error {
	if !ended || !errors.Is(err, context.Canceled) {
		return err
	}
	return conflict("The caller of the %s of den %s went away. Before that, the %s ended a start or other work of Knoll on the den.", by, name, by)
}
