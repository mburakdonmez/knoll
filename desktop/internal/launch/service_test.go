package launch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestServiceWait(t *testing.T) {
	want := NewHub("http://127.0.0.1:1", "t")
	for _, c := range []struct {
		name      string
		installed int // the looks that find the service
		answers   int // the first try that gets an answer; 0: none
		tries     int
		hub       *Hub
	}{
		{"no service", 0, 1, 0, nil},
		{"it answers at once", 9, 1, 1, want},
		{"it starts after the app", 9, 3, 3, want},
		{"the user removes it", 4, 0, 4, nil},
	} {
		looks, tries, slow := 0, 0, 0
		hub := ServiceWait{
			Installed: func() bool { looks++; return looks <= c.installed },
			Attach: func() (*Hub, error) {
				if tries++; tries == c.answers {
					return want, nil
				}
				return nil, errors.New("connection refused")
			},
			Slow: func() { slow++ }, Poll: time.Millisecond,
		}.Run(context.Background())
		if hub != c.hub || tries != c.tries {
			t.Errorf("%s: %v after %d tries", c.name, hub, tries)
		}
		if told := slow > 0; slow > 1 || told != (c.tries > 1) {
			t.Errorf("%s: told %d times that it is slow", c.name, slow)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	hub := ServiceWait{Installed: func() bool { return true }, Slow: func() {}, Poll: time.Hour,
		Attach: func() (*Hub, error) { cancel(); return nil, errors.New("no") }}.Run(ctx)
	if hub != nil {
		t.Error("a hub after the end of the app")
	}
}

func TestServiceLoss(t *testing.T) {
	installed := true
	down := errors.New("connection refused")
	l := ServiceLoss{Attached: true, Installed: func() bool { return installed }}
	poll := func(err error, want bool, when string) {
		t.Helper()
		if got := l.Poll(err); got != want {
			t.Errorf("%s: gone = %v", when, got)
		}
	}
	for range 5 {
		poll(down, false, "the service restarts")
	}
	poll(nil, false, "it answers")
	installed = false
	poll(nil, false, "removed, and it still answers")
	poll(down, false, "one failure")
	poll(down, false, "two failures")
	poll(down, true, "three failures")
	l = ServiceLoss{Installed: func() bool { return false }}
	for range 5 {
		poll(down, false, "a knoll serve of a terminal")
	}
}
