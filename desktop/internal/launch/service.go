package launch

import (
	"context"
	"time"
)

// ServiceWait waits for the server of the launchd service, so that the app does not take its port or its folder.
type ServiceWait struct {
	Installed func() bool // the service is installed
	Attach    func() (*Hub, error)
	Slow      func() // runs one time, when the service did not answer for SlowAfter
	SlowAfter time.Duration
	Poll      time.Duration
}

// Run returns the server of the service, or nil when ctx ends or no service is installed.
func (w ServiceWait) Run(ctx context.Context) *Hub {
	begun, told := time.Now(), false
	for w.Installed() {
		if hub, err := w.Attach(); err == nil {
			return hub
		}
		if !told && time.Since(begun) >= w.SlowAfter {
			told = true
			w.Slow()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.Poll):
		}
	}
	return nil
}

// serviceGoneAfter is the number of failed status polls before an app looks if its service is still installed.
const serviceGoneAfter = 3

// ServiceLoss tells an app that uses the server of the launchd service when it must run the server itself.
type ServiceLoss struct {
	Attached  bool // the app uses the server of the service
	Installed func() bool
	failed    int
}

// Poll takes the result of one status poll. It returns true when the server is gone and the service is not installed.
func (l *ServiceLoss) Poll(err error) bool {
	if err == nil {
		l.failed = 0
		return false
	}
	l.failed++
	return l.Attached && l.failed >= serviceGoneAfter && !l.Installed()
}
