package runner

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

var buildStep = regexp.MustCompile(`^Step (\d+)/(\d+) : (.*)$`)

// buildProgress follows the "Step N/M : ..." lines of a classic build and
// the layer messages of a base image pull. It is not safe for concurrent use.
type buildProgress struct {
	now     func() time.Time
	hist    *buildTime // previous build of this version on the engine; nil: none
	started time.Time

	step, total int
	labels      []string    // per step; "" until the step starts
	starts      []time.Time // per step; zero until the step starts
	line        string      // instruction of the current step

	// Layers of the current step (base image pull).
	layer      string
	layers     map[string]*layerBytes
	order      []string
	moved      int64
	layerStart time.Time
}

type layerBytes struct{ done, total int64 }

func newBuildProgress(hist *buildTime, now func() time.Time) *buildProgress {
	if now == nil {
		now = time.Now
	}
	return &buildProgress{now: now, hist: hist, started: now(), layers: map[string]*layerBytes{}}
}

func (b *buildProgress) update(p backend.ImageProgress) {
	if p.ID == "" {
		m := buildStep.FindStringSubmatch(p.Status)
		if m == nil {
			return
		}
		n, _ := strconv.Atoi(m[1])
		total, _ := strconv.Atoi(m[2])
		if total <= 0 || n < 1 || n > total {
			return
		}
		if total != b.total {
			b.total, b.labels, b.starts = total, make([]string, total), make([]time.Time, total)
		}
		now := b.now()
		for i := b.step; i < n; i++ { // steps skipped in the output start now too
			if b.starts[i].IsZero() {
				b.starts[i] = now
			}
		}
		b.step, b.line = n, shorten(m[3], 48)
		b.labels[n-1] = shorten(m[3], 32)
		b.layer, b.layers, b.order, b.moved, b.layerStart = "", map[string]*layerBytes{}, nil, 0, time.Time{}
		return
	}
	l, ok := b.layers[p.ID]
	if !ok {
		l = &layerBytes{}
		b.layers[p.ID] = l
		b.order = append(b.order, p.ID)
	}
	switch p.Status {
	case "Downloading":
		if b.layerStart.IsZero() {
			b.layerStart = b.now()
		}
		if p.Total > 0 {
			l.total = p.Total
		}
		if p.Current > l.done {
			b.moved += p.Current - l.done
			l.done = p.Current
		}
	case "Download complete", "Extracting", "Pull complete", "Already exists":
		l.done = l.total
	}
	id := p.ID
	if len(id) > 12 {
		id = id[:12]
	}
	b.layer = id + " " + p.Status
	if p.Total > 0 {
		b.layer += fmt.Sprintf(" %d%%", min(p.Current*100/p.Total, 100))
	}
}

// weights are the step weights (sum 100): the step times of the previous
// build when it had the same steps, else equal.
func (b *buildProgress) weights() []float64 {
	w := make([]float64, b.total)
	var sum float64
	if b.hist != nil && len(b.hist.Steps) == b.total {
		for _, s := range b.hist.Steps {
			sum += max(s, 0)
		}
	}
	for i := range w {
		if sum > 0 {
			w[i] = max(b.hist.Steps[i], 0) * 100 / sum
		} else {
			w[i] = 100 / float64(b.total)
		}
	}
	return w
}

func (b *buildProgress) snapshot() *model.Progress {
	p := &model.Progress{}
	if b.total == 0 {
		p.Step = "Start build"
		if b.layer != "" {
			p.Step += " · " + b.layer
		}
		return p
	}
	now := b.now()
	w := b.weights()
	var done, total int64
	for _, id := range b.order {
		done += b.layers[id].done
		total += b.layers[id].total
	}
	p.Steps = make([]model.ProgressStep, b.total)
	for i := range p.Steps {
		s := model.ProgressStep{ID: strconv.Itoa(i + 1), Label: b.labels[i], State: model.StepPending, Weight: w[i]}
		if s.Label == "" {
			s.Label = fmt.Sprintf("Step %d", i+1)
		}
		switch {
		case i < b.step-1:
			s.State = model.StepDone
			p.Percent += w[i]
		case i == b.step-1:
			s.State = model.StepActive
			s.BytesDone, s.BytesTotal = done, total
			frac := 0.0
			switch {
			case total > 0:
				frac = float64(min(done, total)) / float64(total)
			case b.hist != nil && len(b.hist.Steps) == b.total && b.hist.Steps[i] > 0:
				frac = min(now.Sub(b.starts[i]).Seconds()/b.hist.Steps[i], 0.95)
			}
			p.Percent += w[i] * frac
		}
		p.Steps[i] = s
	}
	p.Percent = min(p.Percent, 100)
	p.Step = fmt.Sprintf("Step %d/%d · %s", b.step, b.total, b.line)
	if b.layer != "" {
		p.Step += " · " + b.layer
	}
	p.BytesDone, p.BytesTotal = done, total
	if dt := now.Sub(b.layerStart).Seconds(); b.moved > 0 && dt >= 1 {
		p.BytesPerSec = int64(float64(b.moved) / dt)
	}
	if b.hist != nil && b.hist.Secs > 0 {
		p.EtaSec = int64(math.Ceil(float64(b.hist.Secs) * (100 - p.Percent) / 100))
	}
	return p
}

// finish is the timing of a build that succeeded now.
func (b *buildProgress) finish() buildTime {
	now := b.now()
	bt := buildTime{Secs: int64(math.Round(now.Sub(b.started).Seconds()))}
	for i := range b.total {
		if b.starts[i].IsZero() {
			bt.Steps = append(bt.Steps, 0)
			continue
		}
		end := now
		if i+1 < b.total && !b.starts[i+1].IsZero() {
			end = b.starts[i+1]
		}
		bt.Steps = append(bt.Steps, math.Round(end.Sub(b.starts[i]).Seconds()*10)/10)
	}
	return bt
}

// shorten cuts s to n runes with an ellipsis.
func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
