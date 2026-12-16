package engine

import (
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// stepSpec is one planned step of a long action. A download has bytes; any
// other step has secs, its expected time. Weights follow the expected time,
// with downloads at assumedRate.
type stepSpec struct {
	id, label string
	bytes     int64
	secs      float64
}

// assumedRate is the download speed for the step weights (10 MB/s).
const assumedRate = 10 << 20

// rateWindow is the time over which the download speed is measured.
const rateWindow = 5 * time.Second

type rateSample struct {
	at    time.Time
	moved int64
}

// tracker is the progress of one action. All steps are known at the start.
// It is safe for concurrent use (parallel downloads).
type tracker struct {
	mu      sync.Mutex
	steps   []model.ProgressStep
	secs    []float64   // expected seconds of non-download steps
	started []time.Time // when each step went active
	moved   int64       // bytes received in this run (resumed parts excluded)
	samples []rateSample
	now     func() time.Time
}

// newTracker plans steps. A repeated id keeps its first place.
func newTracker(specs []stepSpec) *tracker {
	t := &tracker{now: time.Now}
	seen := map[string]bool{}
	var total float64
	for _, s := range specs {
		if seen[s.id] {
			continue
		}
		seen[s.id] = true
		w := s.secs
		if s.bytes > 0 {
			w = float64(s.bytes) / assumedRate
		}
		if w <= 0 {
			w = 1
		}
		total += w
		t.steps = append(t.steps, model.ProgressStep{ID: s.id, Label: s.label, State: model.StepPending, Weight: w, BytesTotal: s.bytes})
		t.secs = append(t.secs, s.secs)
		t.started = append(t.started, time.Time{})
	}
	for i := range t.steps {
		t.steps[i].Weight = t.steps[i].Weight * 100 / total
	}
	return t
}

func (t *tracker) index(id string) int {
	for i := range t.steps {
		if t.steps[i].ID == id {
			return i
		}
	}
	return -1
}

func (t *tracker) set(id, state string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	i := t.index(id)
	if i < 0 {
		return
	}
	s := &t.steps[i]
	s.State = state
	switch state {
	case model.StepActive:
		t.started[i] = t.now()
	case model.StepDone:
		s.BytesDone = s.BytesTotal
	}
}

// begin marks a step active.
func (t *tracker) begin(id string) { t.set(id, model.StepActive) }

// done marks a step done.
func (t *tracker) done(id string) { t.set(id, model.StepDone) }

// failActive marks the active steps failed, after an error.
func (t *tracker) failActive() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.steps {
		if t.steps[i].State == model.StepActive {
			t.steps[i].State = model.StepFailed
		}
	}
}

// resumed sets the bytes of a download that are already on disk. They do
// not count for the speed.
func (t *tracker) resumed(id string, done int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.index(id); i >= 0 {
		t.steps[i].BytesDone = done
	}
}

// received adds n downloaded bytes to a step.
func (t *tracker) received(id string, n int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.index(id); i >= 0 {
		t.steps[i].BytesDone += n
	}
	t.moved += n
	now := t.now()
	if k := len(t.samples); k == 0 || now.Sub(t.samples[k-1].at) >= 100*time.Millisecond {
		t.samples = append(t.samples, rateSample{at: now, moved: t.moved})
	} else {
		t.samples[k-1].moved = t.moved
	}
	t.trimLocked(now)
}

func (t *tracker) trimLocked(now time.Time) {
	cut := 0
	for cut < len(t.samples)-1 && now.Sub(t.samples[cut].at) > rateWindow {
		cut++
	}
	t.samples = t.samples[cut:]
}

// snapshot is the progress as the API shows it.
func (t *tracker) snapshot() *model.Progress {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	p := &model.Progress{Steps: append([]model.ProgressStep(nil), t.steps...)}
	var active []string
	downloading := false
	for i, s := range t.steps {
		p.BytesDone += s.BytesDone
		p.BytesTotal += s.BytesTotal
		switch s.State {
		case model.StepDone:
			p.Percent += s.Weight
		case model.StepActive, model.StepFailed:
			if s.State == model.StepActive {
				active = append(active, s.Label)
			}
			if s.BytesTotal > 0 {
				p.Percent += s.Weight * float64(min(s.BytesDone, s.BytesTotal)) / float64(s.BytesTotal)
				downloading = downloading || s.State == model.StepActive
			} else if s.State == model.StepActive && t.secs[i] > 0 {
				// A step without bytes moves with its expected time, up to 95%.
				f := now.Sub(t.started[i]).Seconds() / t.secs[i]
				p.Percent += s.Weight * min(f, 0.95)
			}
		}
	}
	p.Step = strings.Join(active, ", ")
	p.Percent = min(p.Percent, 100)
	if downloading {
		t.trimLocked(now)
		if len(t.samples) > 0 {
			first := t.samples[0]
			// The window ends now, so a stalled download shows its speed falling.
			if dt := now.Sub(first.at).Seconds(); dt >= 0.5 {
				p.BytesPerSec = int64(float64(t.moved-first.moved) / dt)
			}
		}
		if p.BytesPerSec > 0 && p.BytesTotal > p.BytesDone {
			p.EtaSec = (p.BytesTotal - p.BytesDone + p.BytesPerSec - 1) / p.BytesPerSec
		}
	}
	return p
}
