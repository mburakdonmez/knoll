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

// Run returns the server of the service. It returns nil when ctx ends, or when this app runs the server itself: launchd
// does not have the service, and config.json has the same options.
func (w ServiceWait) Run(ctx context.Context) *Hub {
	begun := w.Now()
	unloaded := begun // the last time that launchd had the service
	for {
		st := w.User.Look(ctx, w.Home)
		if hub, err := w.Attach(); err == nil {
			return hub
		}
		now := w.Now()
		switch {
		case !st.Installed:
			w.Show("The Knoll service is not installed any more. Quit Knoll and open it again.")
		case st.Loaded:
			unloaded = now
			if now.Sub(begun) >= serviceSlow {
				w.Show("The Knoll service does not answer. Knoll waits for it." + startText(w.User, true))
			}
		case now.Sub(unloaded) >= serviceUnloaded:
			why := blocked(w.User, st.Service, w.Home)
			if why == "" {
				return nil
			}
			w.Show("The Knoll service does not answer. Knoll waits for it, and does not start its own server.\n\n" + why + startText(w.User, false) +
				"\n\nTo move the server into this app, start the service, quit Knoll, then run:\nknoll move-server --to app")
		}
		select {
		case <-ctx.Done():
			return nil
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

// OptionVars names the variables of environ that can change the options of the server. An app that runs the server in
// place of the service must not use them: it compared only config.json with the service.
func OptionVars(environ []string) []string {
	var names []string
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if k == "DOCKER_HOST" || k == "DOCKER_CONTEXT" ||
			strings.HasPrefix(k, "KNOLL_") && k != "KNOLL_HOME" && !strings.HasPrefix(k, "KNOLL_DESKTOP_") {
			names = append(names, k)
		}
	}
	return names
}
