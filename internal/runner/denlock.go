package runner

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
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
	waits    map[string]int                        // "stop" and "delete": the calls that wait for the lock (lockToStop)
	ends     map[*context.CancelCauseFunc]struct{} // the contexts of untilStop
	now      string                                // the step of a start or restart that runs now, "" for none
	open     chan struct{}                         // the last start call to the engine, closed at its end (startContainer)
	deleting bool                                  // the holder deletes the den because of its DeleteOnStop (claimDelete)
}

func newDenLock() *denLock {
	return &denLock{held: make(chan struct{}, 1), setting: make(chan struct{}, 1), waits: map[string]int{}, ends: map[*context.CancelCauseFunc]struct{}{}}
}

func (l *denLock) unlock() {
	l.changes.Store(false)
	<-l.held
}

// stopWait is how long a stop or a delete waits for a step of a start or restart that it cannot end. It is longer than
// stopGrace. Tests make it shorter.
var stopWait = 17 * time.Second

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

// endedLocked is the error of a start or restart while a stop or a delete waits. Callers hold l.mu.
func (l *denLock) endedLocked() error {
	for _, by := range []string{"delete", "stop"} {
		if l.waits[by] > 0 {
			return &endedError{by}
		}
	}
	return nil
}

// stopComes tells that a stop or a delete (by) waits for the lock, until gone. It ends each start and restart that holds
// the lock or waits for it, also one that comes later.
func (l *denLock) stopComes(by string) (gone func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waits[by]++
	for end := range l.ends {
		(*end)(&endedError{by})
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.waits[by]--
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

// step runs a step of a start or restart that must not end early: the engine can finish its call after a cancel. It does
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
}

func (l *denLock) stepNow() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now
}

// startEnds waits until the engine ended the last start call. A call that Knoll gave up can still start the container.
func (l *denLock) startEnds(ctx context.Context) error {
	l.mu.Lock()
	open := l.open
	l.mu.Unlock()
	if open == nil {
		return nil
	}
	select {
	case <-open:
		return nil
	default:
	}
	select {
	case <-open:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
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
	if err := r.take(ctx, l, nil); err != nil {
		return nil, err
	}
	l.changes.Store(true)
	return l.unlock, nil
}

// lockQuiet is lockFor for background work that does not start or stop the den. The den is not busy, so a sync saves its
// true state meanwhile: the holder must not write a state that it read before (see store.SetRunningError).
func (r *Runner) lockQuiet(ctx context.Context, id string) (func(), error) {
	l := r.denLock(id)
	if err := r.take(ctx, l, nil); err != nil {
		return nil, err
	}
	return l.unlock, nil
}

var errStopWait = errors.New("the wait for the lock of a den took too long")

// take takes l, or gives an error when ctx or the runner ends, or errStopWait when limit comes.
func (r *Runner) take(ctx context.Context, l *denLock, limit <-chan time.Time) error {
	select {
	case l.held <- struct{}{}:
		if ctx.Err() != nil || r.ctx.Err() != nil {
			<-l.held
			break
		}
		return nil
	case <-ctx.Done():
	case <-r.ctx.Done():
	case <-limit:
		return errStopWait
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
	waits := l.endedLocked() != nil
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

// lockToStop is lockFor for a stop or a delete (by). It ends a start or restart of the den. Before that, refuse makes the
// checks that refuse the call: a refused call ends nothing. The wait for a step of a start or restart that cannot end
// early has a limit (0: none), and the wait for other work has none.
func (r *Runner) lockToStop(ctx context.Context, id, by string, limit time.Duration, refuse func() error) (func(), error) {
	l := r.denLock(id)
	if l.try() {
		return l.unlock, nil
	}
	if err := refuse(); err != nil {
		return nil, err
	}
	defer l.stopComes(by)()
	var late <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		late = t.C
	}
	err := r.take(ctx, l, late)
	if err == errStopWait {
		if what := l.stepNow(); what != "" {
			return nil, conflict("The %s of den %s waits for a start or restart that %s now. The runtime did not end this step in %s, so the %s ended. Try again.",
				by, r.denName(id), what, limit, by)
		}
		err = r.take(ctx, l, nil) // no step of a start holds the lock, and no start can get it now
	}
	if err != nil {
		return nil, err
	}
	l.changes.Store(true)
	return l.unlock, nil
}

// denName is the name of den id for a text, or the id when the den is gone.
func (r *Runner) denName(id string) string {
	if rec, err := r.store.Get(r.ctx, id); err == nil {
		return rec.Name
	}
	return id
}
