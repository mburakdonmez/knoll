package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// upgradeAllPoll is how often `knoll upgrade --all` reads the run.
var upgradeAllPoll = time.Second

func upgradeCommand() *cobra.Command {
	var all, yes bool
	cmd := &cobra.Command{
		Use:   "upgrade --all",
		Short: "Upgrade every node and relay host that you may upgrade, then this machine",
		Long: `Upgrade the Knoll of every node and relay host of all your profiles that you
may upgrade, then the Knoll of this machine. It runs through the Knoll of this
machine (knoll serve or the app), with the same upgrade as each Upgrade button.

The order: the nodes first (three at a time), then the relay hosts and the
nodes that restart a relay (one at a time), then this machine, which restarts.
A node that also runs a relay upgrades once, as the relay. A target that is
offline, already on the newest version, or that you may not upgrade is skipped
with the reason. Each relay restart drops its nodes and users for a few seconds.
A target fails while it has a job that the restart cancels, for example a build of a
den image. It waits at most 6 hours, from the first refusal. After that, the next
try runs, and the restart cancels the job. No target waits for a job that runs, or
waits in the queue, for more than 6 hours.
Ctrl-C stops the targets that did not start yet.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !all {
				return errors.New("add --all to upgrade everything. One target: knoll node upgrade <node>, knoll relay upgrade, or knoll update")
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			c := t.Client
			if err := c.CheckUpgradeAll(ctx); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			plan, err := c.UpgradeAllPlan(ctx)
			if err != nil {
				return err
			}
			n := countState(plan.Targets, model.UpgradeAllPending)
			if !cli.json {
				printUpgradePlan(out, plan.Targets)
			}
			if n == 0 {
				if cli.json {
					return printJSON(out, plan)
				}
				fmt.Fprintln(out, "Nothing to upgrade.")
				return nil
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Upgrade %s? Each relay restart drops its nodes for a few seconds. This machine restarts last.", plural(n, "target"))); err != nil {
				return err
			}
			run, err := c.StartUpgradeAll(ctx)
			if err != nil {
				return err
			}
			run, err = followUpgradeAll(ctx, c, run, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(out, run)
			}
			return upgradeAllSummary(out, run)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "upgrade every node and relay host that you may upgrade, then this machine")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	addClientFlags(cmd, true)
	return cmd
}

func countState(ts []model.UpgradeAllTarget, state string) int {
	n := 0
	for _, t := range ts {
		if t.State == state {
			n++
		}
	}
	return n
}

// upgradeAllPhase is the heading of the part of the run of t.
func upgradeAllPhase(t model.UpgradeAllTarget) string {
	switch {
	case t.Kind == model.UpgradeAllLocal:
		return "This machine"
	case t.Kind == model.UpgradeAllRelay || t.RestartsRelay:
		return "Relay hosts, one at a time"
	}
	return "Nodes, three at a time"
}

// targetName is the name of t with the node that upgrades with a relay.
func targetName(t model.UpgradeAllTarget) string {
	if t.Node != "" {
		return fmt.Sprintf("%s (with node %s)", t.Name, t.Node)
	}
	return t.Name
}

// printUpgradePlan prints the plan in the order of the run.
func printUpgradePlan(w io.Writer, ts []model.UpgradeAllTarget) {
	last := ""
	for _, t := range ts {
		if p := upgradeAllPhase(t); p != last {
			fmt.Fprintf(w, "%s:\n", p)
			last = p
		}
		if t.State == model.UpgradeAllSkipped {
			fmt.Fprintf(w, "  %s: skipped. %s\n", targetName(t), t.Reason)
			continue
		}
		fmt.Fprintf(w, "  %s: %s -> %s\n", targetName(t), vVersion(t.From), vVersion(t.To))
	}
}

// targetLine is the line of t when its state or step changes; "" for a target that waits.
func targetLine(t model.UpgradeAllTarget) string {
	switch t.State {
	case model.UpgradeAllRunning:
		if t.Progress != nil && t.Progress.Step != "" {
			return fmt.Sprintf("%s: %s", t.Name, t.Progress.Step)
		}
		return fmt.Sprintf("%s: upgrading to %s", t.Name, vVersion(t.To))
	case model.UpgradeAllDone:
		return fmt.Sprintf("%s: upgraded to %s", t.Name, vVersion(t.To))
	case model.UpgradeAllFailed:
		return fmt.Sprintf("%s: failed. %s", t.Name, t.Reason)
	case model.UpgradeAllCanceled:
		return fmt.Sprintf("%s: canceled", t.Name)
	}
	return ""
}

// followUpgradeAll prints a line for each change of a target until the run ends. Ctrl-C cancels the targets
// that did not start.
func followUpgradeAll(ctx context.Context, c *apiclient.Client, run *model.UpgradeAll, log io.Writer) (*model.UpgradeAll, error) {
	run, err := c.FollowUpgradeAll(ctx, run, upgradeAllPoll, func(t model.UpgradeAllTarget) {
		if line := targetLine(t); line != "" {
			fmt.Fprintln(log, line)
		}
	})
	if err != nil && ctx.Err() != nil {
		fmt.Fprintln(log, "Canceling the targets that did not start")
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if r, cerr := c.CancelUpgradeAll(cctx); cerr == nil {
			run = r
		}
	}
	return run, err
}

// upgradeAllSummary prints the end of a run: what upgraded, what was skipped and why, what failed. Failures exit 1.
func upgradeAllSummary(w io.Writer, run *model.UpgradeAll) error {
	done, failed := countState(run.Targets, model.UpgradeAllDone), countState(run.Targets, model.UpgradeAllFailed)
	fmt.Fprintf(w, "Upgraded %d, skipped %d, failed %d, canceled %d.\n", done, countState(run.Targets, model.UpgradeAllSkipped), failed,
		countState(run.Targets, model.UpgradeAllCanceled))
	var names []string
	for _, t := range run.Targets {
		switch t.State {
		case model.UpgradeAllSkipped:
			fmt.Fprintf(w, "  Skipped %s: %s\n", targetName(t), t.Reason)
		case model.UpgradeAllFailed:
			fmt.Fprintf(w, "  Failed %s: %s\n", targetName(t), t.Reason)
			names = append(names, t.Name)
		}
	}
	if failed > 0 {
		return &exitError{code: 1, err: fmt.Errorf("the upgrade failed on %s. Run knoll upgrade --all again to try them again", strings.Join(names, ", "))}
	}
	return nil
}
