package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// cloneNote is the last sentence of a clone: what it does not get.
const cloneNote = "It has no forwards, entrances, routes or secrets."

func denCloneCmd() *cobra.Command {
	var (
		req         model.CloneRequest
		to          string
		memory      string
		prepare     bool
		source      string
		dryRun      bool
		yes         bool
		noWait      bool
		waitTimeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "clone <den>",
		Short: "Copy a den to a new den on this node, another runtime or another node of the team",
		Long: `Copy a den, with its files inside and outside /home/knoll, to a new den.
The source keeps running as it is. A running source stops for a short time while Knoll copies it,
unless --live copies it while it runs. A den with Delete when stopped is always copied while it
runs: a stop would delete it. The clone gets the port settings and the tags, but no forwards,
entrances, routes or secrets, and not Delete when stopped: add --rm for that.`,
		Example: `  knoll den clone dev
  knoll den clone dev --name dev-2 --runtime builtin --isolation runsc
  knoll den clone dev --to linux-box --root-fs drop --prepare
  knoll den clone dev --live --dry-run
  knoll den clone job --rm                             # the clone is deleted when it stops`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkEngine(req.Engine); err != nil {
				return err
			}
			switch req.Isolation {
			case "", model.RuntimeAuto, model.RuntimeRunc, model.RuntimeRunsc:
			default:
				return fmt.Errorf("--isolation %q: use auto, runc or runsc", req.Isolation)
			}
			switch req.RootFS {
			case "", model.RootFSKeep, model.RootFSDrop:
			default:
				return fmt.Errorf("--root-fs %q: use keep or drop", req.RootFS)
			}
			switch source {
			case "", model.ImageSourceRelease, model.ImageSourceBuild:
			default:
				return fmt.Errorf("--source %q: use release or build", source)
			}
			if source != "" && !prepare {
				return errors.New("--source works with --prepare")
			}
			var err error
			if req.Resources.MemoryMB, err = parseMemoryMB(memory); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			c := t.Client
			src, b, dst, err := c.CloneEnds(ctx, cli.node, args[0], to, req.Live, dryRun)
			if err != nil {
				return err
			}
			pc, err := t.PlanClone(ctx, src, b, dst, req)
			if err != nil {
				return err
			}
			if img := cloneBlocker(pc.Plan, model.CloneProblemImageMissing); img != nil && prepare && !dryRun {
				if err := prepareCloneImage(ctx, cmd, c, dst, *img, source); err != nil {
					return err
				}
				if pc, err = t.PlanClone(ctx, src, b, dst, req); err != nil {
					return err
				}
			}
			if dryRun {
				if cli.json {
					err = printJSON(cmd.OutOrStdout(), pc.Plan)
				} else {
					printClonePlan(cmd.OutOrStdout(), src, b, dst, pc.Plan)
				}
				if err == nil && len(pc.Plan.Blockers) > 0 {
					err = &exitError{code: 1, err: fmt.Errorf("the clone of %s is blocked: %s", b.Name, strings.Join(problemCodes(pc.Plan.Blockers), ", "))}
				}
				return err
			}
			if len(pc.Plan.Blockers) > 0 {
				var sb strings.Builder
				say(&sb, "cannot clone %s:", b.Name)
				for _, p := range pc.Plan.Blockers {
					say(&sb, "\n  %s", ownText(problemLine(p, dst)))
				}
				return ownLines{&apiclient.Error{Status: 409, Code: model.ErrConflict, Detail: pc.Plan.Blockers[0].Code, Message: sb.String()}}
			}
			if !cli.json {
				for _, w := range pc.Plan.Warnings {
					sayln(cmd.ErrOrStderr(), "Note: "+w.Message)
				}
			}
			if pc.Plan.DowntimeSec > 0 {
				if err := confirm(cmd, yes, fmt.Sprintf("%s stops for about %d s while Knoll copies it. Continue?", b.Name, pc.Plan.DowntimeSec)); err != nil {
					return err
				}
			}
			res, err := c.CloneDen(ctx, apiclient.NodeRef(src), b.ID, pc.Request)
			if err != nil {
				return err
			}
			if noWait {
				if cli.json {
					return printJSON(cmd.OutOrStdout(), res)
				}
				say(cmd.OutOrStdout(), "Cloning %s to %s (%s) on node %s: job %s.\nFollow it with: knoll job ls --node %s\n",
					b.Name, res.Clone.Name, res.Clone.ID, dst.Name, res.Job.ID, model.CommandArg(apiclient.NodeRef(src), "<ref>"))
				return nil
			}
			jobs, detached, err := followJobs(ctx, cmd, c, src, []model.Job{res.Job}, waitTimeout)
			if err != nil || detached {
				return err
			}
			if err := jobsError(jobs); err != nil {
				return err
			}
			clone, err := c.Den(ctx, apiclient.NodeRef(dst), res.Clone.ID)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), clone)
			}
			note := cloneNote
			if clone.DeleteOnStop {
				note += " It is deleted when it stops (Delete when stopped)."
			}
			say(cmd.OutOrStdout(), "Clone %s (%s) %s on node %s, runtime %s, isolation %s. %s\n",
				clone.Name, clone.ID, cloneStateVerb(clone.State), dst.Name, clone.Engine, clone.Isolation, note)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&req.Name, "name", "", "name of the clone (default: <name>-copy, then <name>-copy-2, ...)")
	f.StringVar(&to, "to", "", "node ref, id or name of the clone (default: the node of the den); --node selects the den")
	f.StringVar(&req.Engine, "runtime", "", "docker or builtin (default: the runtime of the den on its node, else the default runtime of the node)")
	f.StringVar(&req.Isolation, "isolation", "", "auto, runc or runsc (default: the isolation of the den when the runtime has it; on another node the default of that node, or runsc when the den uses it, never runc from the den)")
	f.Float64Var(&req.Resources.CPUs, "cpus", 0, "CPU limit of the clone (default: the limit of the den)")
	f.StringVar(&memory, "memory", "", "memory limit of the clone: 2048, 512m, 4g (default: the limit of the den)")
	f.StringVar(&req.RootFS, "root-fs", "", "keep: copy the files outside /home/knoll (default); drop: start from the base image")
	f.BoolVar(&req.Live, "live", false, "copy a running den without a stop; files in /home/knoll can change during the copy")
	f.BoolVar(&req.DeleteOnStop, "rm", false, "delete the clone when it stops, as create --rm; the clone never gets this setting from the den")
	f.BoolVar(&prepare, "prepare", false, "with --root-fs drop: when the den image is missing on the runtime, prepare it first")
	f.StringVar(&source, "source", "", "with --prepare: release (download) or build (build on the node)")
	f.BoolVar(&dryRun, "dry-run", false, "print the plan and change nothing; exit code 1 when something blocks the clone")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask before the den stops for the copy")
	f.BoolVar(&noWait, "no-wait", false, "return at once, while the clone job runs")
	f.DurationVar(&waitTimeout, "wait-timeout", 2*time.Hour, "how long to follow the clone job")
	return cmd
}

func cloneStateVerb(s model.DenState) string {
	if s == model.StateRunning {
		return "runs"
	}
	return "is " + string(s)
}

func cloneBlocker(p model.ClonePlan, code string) *model.CloneProblem {
	if i := slices.IndexFunc(p.Blockers, func(x model.CloneProblem) bool { return x.Code == code }); i >= 0 {
		return &p.Blockers[i]
	}
	return nil
}

func problemCodes(ps []model.CloneProblem) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Code
	}
	return out
}

// problemLine is "<code>: <message>", with the next step when Knoll knows one.
func problemLine(p model.CloneProblem, dst *model.NodeSummary) string {
	line := visible(p.Code + ": " + p.Message)
	next := ""
	switch p.Code {
	case model.CloneProblemImageMissing:
		next = "add --prepare, or run: " + nodePrepareLine(dst, p.Kind, p.Engine, "")
	case model.CloneProblemEngineNotReady:
		next = "knoll node prepare"
		if p.Engine != "" {
			next += " --runtime " + model.CommandArg(p.Engine, "<runtime>")
		}
		next += " --node " + model.CommandArg(apiclient.NodeRef(dst), "<ref>")
	case model.CloneProblemArchMismatch:
		next = "add --root-fs drop to copy only /home/knoll"
	case model.CloneProblemNameTaken:
		next = "choose another --name"
	case model.CloneProblemIsolation:
		next = "choose another --isolation"
	case model.CloneProblemResources:
		next = "set --cpus and --memory"
	case model.CloneProblemLiveUnsupported:
		next = "remove --live: the den stops for the copy"
	case model.CloneProblemSecretFiles:
		next = "start the den once, then clone"
	case model.CloneProblemTemporary:
		next = "keep the den when it stops (knoll den set <den> --rm=false), then clone"
	}
	if next != "" {
		line += "\n    Next: " + visible(next)
	}
	return line
}

func printClonePlan(w io.Writer, src *model.NodeSummary, b *model.Den, dst *model.NodeSummary, p model.ClonePlan) {
	say(w, "Clone %s (node %s) to %s on node %s, runtime %s, isolation %s.\n", b.Name, src.Name, p.Name, dst.Name, dash(p.Engine), dash(p.Isolation))
	if p.TransferBytes > 0 {
		say(w, "  Copies about %s before compression.\n", formatBytes(p.TransferBytes))
	}
	if p.DowntimeSec > 0 {
		say(w, "  %s stops for about %d s.\n", b.Name, p.DowntimeSec)
	} else if len(p.Blockers) == 0 {
		say(w, "  %s does not stop.\n", b.Name)
	}
	if len(p.Steps) > 0 {
		say(w, "  Steps: %s\n", strings.Join(p.Steps, ", "))
	}
	for _, x := range p.Blockers {
		say(w, "  Blocked: %s\n", ownText(problemLine(x, dst)))
	}
	for _, x := range p.Warnings {
		say(w, "  Note: %s\n", x.Message)
	}
}

// prepareCloneImage gets the missing den image of a drop clone on node n, with progress.
func prepareCloneImage(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, p model.CloneProblem, source string) error {
	if !cli.json {
		say(cmd.ErrOrStderr(), "Preparing the %s image on runtime %s of node %s first...\n", p.Kind, p.Engine, n.Name)
	}
	preq := model.PrepareRequest{Images: []model.DenKind{p.Kind}, Source: source}
	if p.Engine != n.DefaultEngine {
		preq.Engine = &model.PrepareEngine{ID: p.Engine}
	}
	jobs, err := queuePrepare(ctx, cmd, c, n, preq, true, nodePrepareLine(n, p.Kind, p.Engine, ""))
	if err != nil {
		return err
	}
	jobs, detached, err := followJobs(ctx, cmd, c, n, jobs, time.Hour)
	switch {
	case detached && err == nil:
		err = errors.New("the jobs go on")
	case err == nil:
		err = jobsError(jobs)
	}
	if err != nil {
		return fmt.Errorf("den not cloned: the %s image is not ready: %w", p.Kind, err)
	}
	return nil
}
