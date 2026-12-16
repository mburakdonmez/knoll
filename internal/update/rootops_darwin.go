package update

import (
	"context"
	"regexp"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

var launchdLabel = regexp.MustCompile(`^com\.mburakdonmez\.knoll\.[A-Za-z0-9._-]+$`)

func (o RootOps) addOS(h roothelper.Handlers) {
	h[roothelper.OpServiceRestart] = o.serviceRestart
}

// serviceRestart restarts a Knoll LaunchDaemon (not the helper itself).
func (o RootOps) serviceRestart(ctx context.Context, c *roothelper.Call) (any, error) {
	var a roothelper.ServiceArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if !launchdLabel.MatchString(a.Name) || a.Name == c.Config.Service {
		return nil, roothelper.Errorf(roothelper.CodeRefused, "%q is not a Knoll launchd job that the helper restarts", a.Name)
	}
	return nil, runTail(ctx, o.runner(), Command{Path: "/bin/launchctl", Args: []string{"kickstart", "-k", "system/" + a.Name}}, c.Line)
}
