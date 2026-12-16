package runner

import (
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// fakeClock is a clock that moves only when told.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time       { return c.t }
func (c *fakeClock) add(d time.Duration)  { c.t = c.t.Add(d) }
func newClock() *fakeClock                { return &fakeClock{t: time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)} }
func line(s string) backend.ImageProgress { return backend.ImageProgress{Status: s} }
func stepStates(p *model.Progress) (out []string) {
	for _, s := range p.Steps {
		out = append(out, s.ID+"="+s.State)
	}
	return out
}

func TestBuildProgressSteps(t *testing.T) {
	c := newClock()
	b := newBuildProgress(nil, c.now)
	if p := b.snapshot(); p.Step != "Start build" || len(p.Steps) != 0 {
		t.Fatalf("before the first step %+v", p)
	}
	b.update(line("Step 1/4 : FROM debian:13-slim"))
	b.update(line(" ---> 5f3e"))
	b.update(line("Step 3/4 : RUN apt-get install -y --no-install-recommends xvfb x11vnc xfce4 dbus-x11 sudo"))
	p := b.snapshot()
	if p.Step != "Step 3/4 · RUN apt-get install -y --no-install-recommends…" || p.Percent != 50 || p.EtaSec != 0 {
		t.Fatalf("progress %+v", p)
	}
	want := []string{"1=done", "2=done", "3=active", "4=pending"}
	if got := stepStates(p); len(got) != 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("steps %v, want %v", got, want)
	}
	if p.Steps[0].Label != "FROM debian:13-slim" || p.Steps[1].Label != "Step 2" || p.Steps[3].Label != "Step 4" || p.Steps[0].Weight != 25 {
		t.Fatalf("labels and weights %+v", p.Steps)
	}
}

func TestBuildProgressLayerBytes(t *testing.T) {
	c := newClock()
	b := newBuildProgress(nil, c.now)
	b.update(line("Step 1/2 : FROM debian:13-slim"))
	b.update(backend.ImageProgress{ID: "13-slim", Status: "Pulling from library/debian"})
	b.update(backend.ImageProgress{ID: "a1b2c3d4e5f6a7b8", Status: "Downloading", Current: 0, Total: 400})
	c.add(2 * time.Second)
	b.update(backend.ImageProgress{ID: "a1b2c3d4e5f6a7b8", Status: "Downloading", Current: 200, Total: 400})
	b.update(backend.ImageProgress{ID: "ffff", Status: "Downloading", Current: 50, Total: 100})
	p := b.snapshot()
	if p.Step != "Step 1/2 · FROM debian:13-slim · ffff Downloading 50%" {
		t.Fatalf("step %q", p.Step)
	}
	if p.BytesDone != 250 || p.BytesTotal != 500 || p.BytesPerSec != 125 || p.Percent != 25 {
		t.Fatalf("bytes %+v", p)
	}
	if s := p.Steps[0]; s.BytesDone != 250 || s.BytesTotal != 500 || s.State != model.StepActive {
		t.Fatalf("step 1 %+v", s)
	}
	b.update(line("Step 2/2 : RUN true"))
	if p := b.snapshot(); p.BytesTotal != 0 || p.BytesPerSec != 0 || p.Step != "Step 2/2 · RUN true" || p.Percent != 50 {
		t.Fatalf("the next step drops the layer bytes: %+v", p)
	}
}

func TestBuildProgressETAFromHistory(t *testing.T) {
	c := newClock()
	b := newBuildProgress(&buildTime{Secs: 100, Steps: []float64{10, 80, 10}}, c.now)
	b.update(line("Step 1/3 : FROM debian:13-slim"))
	c.add(10 * time.Second)
	b.update(line("Step 2/3 : RUN apt-get install -y xfce4"))
	c.add(40 * time.Second)
	p := b.snapshot()
	// Step 1 (10%) is done, step 2 (80%) is half way by its time last build.
	if p.Percent != 50 || p.EtaSec != 50 {
		t.Fatalf("progress %+v", p)
	}
	if w := p.Steps[1].Weight; w != 80 {
		t.Fatalf("weights follow the last build: %+v", p.Steps)
	}
	c.add(40 * time.Second)
	b.update(line("Step 3/3 : USER knoll"))
	c.add(5 * time.Second)
	bt := b.finish()
	if bt.Secs != 95 || len(bt.Steps) != 3 || bt.Steps[0] != 10 || bt.Steps[1] != 80 || bt.Steps[2] != 5 {
		t.Fatalf("timing %+v", bt)
	}
	// Another step count: equal weights, but the ETA still uses the total.
	b = newBuildProgress(&buildTime{Secs: 100, Steps: []float64{10, 90}}, c.now)
	b.update(line("Step 1/4 : FROM x"))
	if p := b.snapshot(); p.Steps[0].Weight != 25 || p.EtaSec != 100 {
		t.Fatalf("progress %+v", p)
	}
}
