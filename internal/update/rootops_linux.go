package update

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

var unitName = regexp.MustCompile(`^[A-Za-z0-9@_.:-]+\.service$`)

func (o RootOps) addOS(h roothelper.Handlers) {
	h[roothelper.OpDebInstall] = o.debInstall
	h[roothelper.OpServiceRestart] = o.serviceRestart
}

// lineWriter sends the log lines of the deb helper to the caller.
type lineWriter struct{ c *roothelper.Call }

func (w lineWriter) Write(b []byte) (int, error) {
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		w.c.Line(l)
	}
	return len(b), nil
}

func (o RootOps) debInstall(ctx context.Context, c *roothelper.Call) (any, error) {
	var a roothelper.DebArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	// The postinst of the package refreshes the helper binary, but leaves the restart to the helper:
	// a restart of its unit would stop dpkg, its child.
	h := DebHelper{Keys: o.keys(), CallerUID: c.Caller.UID, WorkDir: o.WorkDir, Run: o.Run, Log: lineWriter{c}, Env: []string{InHelperEnv + "=1"}}
	if err := h.Install(ctx, []string{a.Deb}); err != nil {
		return nil, rootErr(err)
	}
	c.Restart()
	return nil, nil
}

// serviceRestart restarts a system unit of the config, or one whose ExecStart runs a Knoll binary of it.
func (o RootOps) serviceRestart(ctx context.Context, c *roothelper.Call) (any, error) {
	var a roothelper.ServiceArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if !unitName.MatchString(a.Name) || a.Name == c.Config.Service {
		return nil, roothelper.Errorf(roothelper.CodeRefused, "%q is not a service that the helper restarts", a.Name)
	}
	if !slices.Contains(c.Config.Units, a.Name) {
		out, err := output(ctx, o.runner(), Command{Path: systemctlPath, Args: []string{"show", "-p", "ExecStart", "--", a.Name}, Env: helperEnv})
		path, _ := execStart(strings.TrimPrefix(strings.TrimSpace(out), "ExecStart="))
		if err != nil || !c.Config.HasBinary(path) {
			return nil, roothelper.Errorf(roothelper.CodeRefused, "%s does not run a Knoll binary of this helper", a.Name)
		}
	}
	err := runTail(ctx, o.runner(), Command{Path: systemctlPath, Args: []string{"restart", "--", a.Name}, Env: helperEnv}, c.Line)
	return nil, err
}
