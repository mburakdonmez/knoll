package engine

import "github.com/mburakdonmez/knoll/internal/model"

// Step is one planned step of a long action outside this package. A download
// has Bytes; any other step has Secs, its expected time. Weights follow the
// expected time, with downloads at 10 MB/s.
type Step struct {
	ID, Label string
	Bytes     int64
	Secs      float64
}

// Tracker is the progress of one long action: steps, bytes, speed and ETA.
// It is safe for concurrent use. A nil Tracker does nothing.
type Tracker struct{ t *tracker }

// NewTracker plans steps. A repeated id keeps its first place.
func NewTracker(steps []Step) *Tracker {
	specs := make([]stepSpec, len(steps))
	for i, s := range steps {
		specs[i] = stepSpec{id: s.ID, label: s.Label, bytes: s.Bytes, secs: s.Secs}
	}
	return &Tracker{t: newTracker(specs)}
}

func (t *Tracker) inner() *tracker {
	if t == nil {
		return nil
	}
	return t.t
}

// Begin marks a step active.
func (t *Tracker) Begin(id string) { t.inner().begin(id) }

// Done marks a step done.
func (t *Tracker) Done(id string) { t.inner().done(id) }

// FailActive marks the active steps failed, after an error.
func (t *Tracker) FailActive() { t.inner().failActive() }

// Resumed sets the bytes of a download that are already on disk. They do not
// count for the speed.
func (t *Tracker) Resumed(id string, done int64) { t.inner().resumed(id, done) }

// Received adds n moved bytes to a step.
func (t *Tracker) Received(id string, n int64) { t.inner().received(id, n) }

// Snapshot is the progress as the API shows it.
func (t *Tracker) Snapshot() *model.Progress { return t.inner().snapshot() }
