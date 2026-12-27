package launch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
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

// Run returns the server of the service, and the last service that it saw. hub is nil when ctx ends, or when this app
// runs the server itself: no service is installed at the start, or config.json has the options of a service that launchd
// does not have or that was removed.
func (w ServiceWait) Run(ctx context.Context) (hub *Hub, last *launchd.Service) {
	begun := w.Now()
	unloaded := begun // the last time that launchd had the service
	for first := true; ; first = false {
		st := w.User.Look(ctx, w.Home)
		if st.Installed {
			last = st.Service
		} else if first {
			return nil, nil
		}
		if hub, err := w.Attach(); err == nil {
			return hub, last
		}
		now := w.Now()
		if st.Loaded {
			unloaded = now
			if now.Sub(begun) >= serviceSlow {
				w.Show("The Knoll service does not answer. Knoll waits for it." + startText(w.User, true))
			}
		} else if !st.Installed || now.Sub(unloaded) >= serviceUnloaded {
			why := blocked(w.User, last, w.Home)
			switch {
			case why == "":
				return nil, last
			case st.Installed:
				w.Show("The Knoll service does not answer. Knoll waits for it, and does not start its own server.\n\n" + why + startText(w.User, false) +
					"\n\nTo move the server into this app, start the service, then run:\nknoll move-server --to app")
			default:
				w.Show(GoneText(why))
			}
		}
		select {
		case <-ctx.Done():
			return nil, last
		case <-time.After(w.Poll):
		}
	}
}

// blocked is why this app must not run a server in place of the service s, or "" when config.json has its options.
func blocked(u launchd.User, s *launchd.Service, home string) string {
	if s == nil {
		return "Knoll cannot read the file of the service: " + u.Plist()
	}
	var differ []string
	o, err := s.Options(home)
	if err == nil {
		differ, err = o.DiffFile(home)
	}
	switch {
	case err != nil:
		return "Knoll cannot compare its options with the ones of the service: " + err.Error()
	case len(differ) > 0:
		return "config.json does not have these options of the service: " + strings.Join(differ, ", ")
	}
	return ""
}

func startText(u launchd.User, loaded bool) string {
	return "\n\nTo start the service, run this command in a terminal:\n" + u.StartCommand(loaded) + "\nIts log is " + u.Log()
}

// GoneText is the startup page for the why of ServiceLoss.Poll.
func GoneText(why string) string {
	return "The Knoll service is not installed any more, and Knoll does not start its own server.\n\n" + why +
		"\n\nKnoll starts its server when config.json has the options of the service. " +
		"To start it with only the options that config.json has now, quit Knoll and open it again."
}

// serviceGoneAfter is the number of failed status polls before an app looks if its service was removed.
const serviceGoneAfter = 3

// ServiceLoss tells an app that uses the server of the launchd service when it must run the server itself. A nil one
// is for an app without a service.
type ServiceLoss struct {
	User     launchd.User
	Home     string
	Service  *launchd.Service // the last one that the app saw
	modified time.Time        // of its file
	failed   int
}

// Poll takes the result of one status poll. When the server is gone and the service is not installed, the app takes the
// server over, or why says why it must not.
func (l *ServiceLoss) Poll(ctx context.Context, err error) (takeOver bool, why string) {
	if l == nil {
		return false, ""
	}
	fi, statErr := os.Stat(l.User.Plist())
	if statErr == nil && !fi.ModTime().Equal(l.modified) { // the user can change the options while the app runs
		var readErr error
		if l.Service, readErr = l.User.Read(ctx, l.User.Plist()); readErr == nil {
			l.modified = fi.ModTime()
		}
	}
	if err == nil {
		l.failed = 0
		return false, ""
	}
	l.failed++
	if l.failed < serviceGoneAfter || !errors.Is(statErr, fs.ErrNotExist) {
		return false, ""
	}
	why = blocked(l.User, l.Service, l.Home)
	return why == "", why
}

// TakeOverEnv is environ for a copy of the app that runs the server in place of the service: config.json has the
// options, so no variable of the terminal that started the app may change them.
func TakeOverEnv(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == "DOCKER_HOST" || strings.HasPrefix(k, "KNOLL_") && k != "KNOLL_HOME" && !strings.HasPrefix(k, "KNOLL_DESKTOP_")
	})
}
