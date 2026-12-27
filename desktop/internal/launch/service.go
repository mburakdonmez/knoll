package launch

import (
	"context"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/launchd"
)

const (
	// serviceSlow is how long a service that launchd has can start before the app tells what to do.
	serviceSlow = time.Minute
	// serviceUnloaded is how long the app waits for launchd to load the service.
	serviceUnloaded = 15 * time.Second
)

// ServiceWait waits for the server of the installed launchd service, so that the app does not take its port or its data.
type ServiceWait struct {
	User   launchd.User
	Home   string // the state folder of the app
	Attach func() (*Hub, error)
	Show   func(text string) // what the user can do; it can get the same text again
	Now    func() time.Time
	Poll   time.Duration
}

// Run returns the server of the service. It returns nil when ctx ends, or when this app runs the server itself: no
// service is installed, or launchd does not have it and config.json has the same options.
func (w ServiceWait) Run(ctx context.Context) *Hub {
	begun := w.Now()
	unloaded := begun // the last time that launchd had the service
	for {
		st := w.User.Look(ctx, w.Home)
		if !st.Installed {
			return nil
		}
		if hub, err := w.Attach(); err == nil {
			return hub
		}
		now := w.Now()
		switch {
		case st.Loaded:
			unloaded = now
			if now.Sub(begun) >= serviceSlow {
				w.Show(serviceText(w.User, st, nil, nil))
			}
		case now.Sub(unloaded) >= serviceUnloaded:
			var differ []string
			var err error
			if st.Service != nil {
				differ, err = missing(st.Service, w.Home)
				if err == nil && len(differ) == 0 {
					return nil
				}
			}
			w.Show(serviceText(w.User, st, differ, err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(w.Poll):
		}
	}
}

// missing names the options of the service that a server in this app does not have.
func missing(s *launchd.Service, home string) ([]string, error) {
	o, err := s.Options(home)
	if err != nil {
		return nil, err
	}
	return o.DiffFile(home)
}

// serviceText tells why the app waits and how to start the service.
func serviceText(u launchd.User, st launchd.State, differ []string, err error) string {
	var b strings.Builder
	b.WriteString("The Knoll service does not answer. Knoll waits for it.\n\n")
	switch {
	case st.Loaded:
	case st.Service == nil:
		b.WriteString("Knoll cannot read the file of the service: " + u.Plist() + "\n\n")
	case err != nil:
		b.WriteString("Knoll cannot compare its options with the ones of the service: " + err.Error() + "\n\n")
	default:
		b.WriteString("Knoll does not start its own server, because config.json does not have these options of the service: " +
			strings.Join(differ, ", ") + "\n\n")
	}
	b.WriteString("To start the service, run this command in a terminal:\n" + u.StartCommand(st.Loaded) + "\nIts log is " + u.Log())
	if !st.Loaded {
		b.WriteString("\n\nTo move the server into this app, start the service, then run:\nknoll move-server --to app")
	}
	return b.String()
}

// serviceGoneAfter is the number of failed status polls before an app looks if the file of its service is still there.
const serviceGoneAfter = 3

// ServiceLoss tells an app that uses the server of the launchd service when it must run the server itself.
type ServiceLoss struct {
	Attached  bool        // the app uses the server of the service
	Installed func() bool // the file of the service is there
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
