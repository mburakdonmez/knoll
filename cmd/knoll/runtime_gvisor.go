package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

var gvisorActions = map[string]string{
	"add":    model.EngineActionAddGVisor,
	"update": model.EngineActionUpdateGVisor,
	"remove": model.EngineActionRemoveGVisor,
}

func runtimeGVisorCmd() *cobra.Command {
	var (
		yes, noWait bool
		waitTimeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "gvisor <add|update|remove>",
		Short: "Add, update or remove gVisor (runsc) in the Docker runtime of a node. Docker restarts",
		Long: "Knoll adds the runsc runtime of its pinned gVisor release to the daemon config of the Docker engine, restarts Docker, " +
			"and tests a gVisor container. When the test fails, Knoll puts the old config back and restarts Docker again. " +
			"It works with OrbStack, Docker Desktop (macOS, and Windows with the WSL 2 backend), Docker Engine on Linux under systemd, " +
			"Colima, Lima and Rancher Desktop. The Docker restart restarts the running containers of the engine.",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"add", "update", "remove"},
		RunE: func(cmd *cobra.Command, a []string) error {
			action, ok := gvisorActions[a[0]]
			if !ok {
				return fmt.Errorf("unknown gvisor action %q: use add, update or remove", a[0])
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := c.ResolveNode(ctx, cli.node, apiclient.EffectOther)
			if err != nil {
				return err
			}
			node := apiclient.NodeRef(n)
			engines, err := c.ListEngines(ctx, node)
			if err != nil {
				return err
			}
			var e *model.Engine
			for i := range engines {
				if engines[i].ID == model.EngineDocker {
					e = &engines[i]
				}
			}
			switch {
			case e == nil || e.Status != model.EngineRunning:
				return errors.New("the Docker runtime of node " + n.Name + " does not run")
			case e.GVisor == nil:
				return errors.New("Knoll does not know how to add gVisor to this Docker engine (or node " + n.Name + " is older than Knoll 0.2.24). Add the runsc runtime to its daemon config yourself")
			case e.GVisor.Problem != "":
				return errors.New(e.GVisor.Problem)
			case !slices.Contains(e.Actions, action):
				return fmt.Errorf("cannot %s gVisor now: %s", a[0], gvisorText(e.GVisor))
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Docker (%s) restarts: %s. Continue?", e.GVisor.Name, restartText(e.GVisor.Running))); err != nil {
				return err
			}
			got, err := c.EngineAction(ctx, node, model.EngineDocker, model.EngineActionRequest{Action: action})
			if err != nil {
				return err
			}
			if got.JobID == "" {
				return errors.New("the node queued no job")
			}
			all, err := c.Jobs(ctx, node)
			if err != nil {
				return err
			}
			jobs, missing := apiclient.PickJobs(all, []string{got.JobID})
			if missing != "" {
				return fmt.Errorf("job %s not found on node %s", missing, n.Name)
			}
			if noWait {
				return printQueued(cmd, jobs)
			}
			jobs, detached, err := followJobs(ctx, cmd, c, n, jobs, waitTimeout)
			if err != nil || detached {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), jobs[0])
			}
			if jobs[0].State != model.JobDone {
				return fmt.Errorf("%s %s: %s", jobs[0].Title, jobs[0].State, jobs[0].Error)
			}
			say(cmd.OutOrStdout(), "%s on node %s: done.\n", jobs[0].Title, n.Name)
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation of the Docker restart")
	f.BoolVar(&noWait, "no-wait", false, "return at once with the queued job")
	f.DurationVar(&waitTimeout, "wait-timeout", 15*time.Minute, "how long to wait for the job")
	return cmd
}

func restartText(running int) string {
	switch running {
	case 0:
		return "no containers run on it now"
	case 1:
		return "1 running container restarts"
	}
	return fmt.Sprintf("%d running containers restart", running)
}

// gvisorText is the gVisor state of a Docker engine in one line.
func gvisorText(g *model.EngineGVisor) string {
	switch {
	case g.Problem != "":
		return g.Problem
	case g.Present && g.Version == "":
		return "already in " + g.Name + ", set up outside Knoll (Knoll does not change it)"
	case g.Version != "" && g.Version != g.Latest:
		return fmt.Sprintf("%s, set up by Knoll (%s). Update to %s: knoll runtime gvisor update", g.Name, g.Version, g.Latest)
	case g.Version != "":
		return fmt.Sprintf("%s, set up by Knoll (%s)", g.Name, g.Version)
	}
	return "not in " + g.Name + ". Add it: knoll runtime gvisor add (Docker restarts)"
}

func runtimeIsolationCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "isolation <docker|builtin> <runc|runsc|auto>",
		Short: "Set the isolation of new dens on a runtime when the create names none (auto: the node setting)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, a []string) error {
			id, iso := a[0], a[1]
			if id != model.EngineDocker && id != model.EngineBuiltin {
				return fmt.Errorf("unknown runtime %q: use docker or builtin", id)
			}
			if iso != model.RuntimeRunc && iso != model.RuntimeRunsc && iso != model.RuntimeAuto {
				return fmt.Errorf("unknown isolation %q: use runc, runsc or auto", iso)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := c.ResolveNode(ctx, cli.node, apiclient.EffectOther)
			if err != nil {
				return err
			}
			e, err := c.EngineAction(ctx, apiclient.NodeRef(n), id, model.EngineActionRequest{Action: model.EngineActionSetIsolation, Isolation: iso})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), e)
			}
			say(cmd.OutOrStdout(), "Runtime %s on node %s: new dens use %s.\n", e.ID, n.Name, dash(e.DefaultIsolation))
			return nil
		},
	}
}

// printEngineExtras prints the default isolation and the gVisor state of an engine.
func printEngineExtras(out io.Writer, e model.Engine) {
	if e.DefaultIsolation != "" {
		say(out, "  default isolation: %s\n", e.DefaultIsolation)
	}
	if e.GVisor != nil {
		say(out, "  gvisor: %s\n", gvisorText(e.GVisor))
	}
}
