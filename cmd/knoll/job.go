package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// exitError ends the process with code after main prints err.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// Exit codes of a command that follows jobs: the worst job decides.
const (
	exitJobFailed   = 1
	exitJobCanceled = 2
)

func jobCommand() *cobra.Command {
	jobCmd := &cobra.Command{
		Use:     "job",
		Aliases: []string{"jobs"},
		Short:   "List, cancel and retry the long tasks of a node (runtime setup, image download, load and build)",
	}
	addClientFlags(jobCmd, true)
	jobCmd.AddCommand(jobLsCmd(), jobActionCmd(model.JobActionCancel), jobActionCmd(model.JobActionRetry))
	return jobCmd
}

func jobLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the jobs of a node: running, queued, then finished",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, err := clientAndNode(ctx)
			if err != nil {
				return err
			}
			jobs, err := c.Jobs(ctx, apiclient.NodeRef(n))
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(jobs))
			}
			if len(jobs) == 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "Node %s has no jobs.\n", n.Name)
				return nil
			}
			printJobs(cmd.OutOrStdout(), jobs)
			return nil
		},
	}
}

func jobActionCmd(action string) *cobra.Command {
	short, done := "Cancel a queued or running job; nothing it made stays", "Canceled"
	if action == model.JobActionRetry {
		short, done = "Queue a failed or canceled job again", "Queued again"
	}
	return &cobra.Command{
		Use:   action + " <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, err := clientAndNode(ctx)
			if err != nil {
				return err
			}
			call := c.CancelJob
			if action == model.JobActionRetry {
				call = c.RetryJob
			}
			j, err := call(ctx, apiclient.NodeRef(n), args[0])
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), j)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: job %s (%s) on node %s.\n", done, j.ID, j.Title, n.Name)
			return nil
		},
	}
}

func clientAndNode(ctx context.Context) (*apiclient.Client, *model.NodeSummary, error) {
	c, err := newClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	n, err := c.ResolveNode(ctx, cli.node)
	return c, n, err
}

func printJobs(out io.Writer, jobs []model.Job) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tTITLE\tPROGRESS\tAGE")
	for _, j := range jobs {
		progress := jobProgressText(j.Progress, false)
		if j.State == model.JobFailed {
			progress = j.Error
		}
		if j.State == model.JobDone {
			progress = ""
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", j.ID, j.State, j.Title, dash(progress), age(j.CreatedAt))
	}
	_ = tw.Flush()
}

// jobProgressText is percent, "Step N/M" (full: the whole build step), MB done/total and speed, and time left.
func jobProgressText(p *model.Progress, full bool) string {
	if p == nil {
		return ""
	}
	var parts []string
	if p.Percent > 0 {
		parts = append(parts, fmt.Sprintf("%.0f%%", p.Percent))
	}
	if strings.HasPrefix(p.Step, "Step ") {
		step := p.Step
		if !full {
			step, _, _ = strings.Cut(step, " · ")
		}
		parts = append(parts, step)
	}
	if p.BytesTotal > 0 {
		parts = append(parts, fmt.Sprintf("%d/%d MB", p.BytesDone>>20, p.BytesTotal>>20))
		if p.BytesPerSec > 0 {
			parts = append(parts, fmt.Sprintf("%.1f MB/s", float64(p.BytesPerSec)/(1<<20)))
		}
	}
	if p.EtaSec > 0 {
		parts = append(parts, fmt.Sprintf("%d:%02d left", p.EtaSec/60, p.EtaSec%60))
	}
	return strings.Join(parts, " · ")
}

// jobLine is "<id>  <title>: <state> - <progress or error>".
func jobLine(j model.Job) string {
	line := j.ID + "  " + j.Title + ": " + j.State
	detail := ""
	switch j.State {
	case model.JobRunning:
		detail = jobProgressText(j.Progress, true)
	case model.JobFailed:
		detail = j.Error
	}
	if detail != "" {
		line += " - " + detail
	}
	return line
}

// jobsPrinter shows one line per job: redrawn in place on a terminal, else a
// new line when the state, the build step or the percent (in steps of 10) changes.
type jobsPrinter struct {
	w     io.Writer
	tty   bool
	drawn int
	keys  map[string]string
}

func newJobsPrinter(cmd *cobra.Command) *jobsPrinter {
	p := &jobsPrinter{w: cmd.ErrOrStderr(), tty: isTerminal(cmd.ErrOrStderr()), keys: map[string]string{}}
	if cli.json {
		p.w = io.Discard
	}
	return p
}

func (p *jobsPrinter) show(jobs []model.Job) {
	if p.tty {
		if p.drawn > 0 {
			fmt.Fprintf(p.w, "\033[%dA", p.drawn)
		}
		for _, j := range jobs {
			fmt.Fprintf(p.w, "\r\033[K%s\n", jobLine(j))
		}
		p.drawn = len(jobs)
		return
	}
	for _, j := range jobs {
		key := j.State
		if pr := j.Progress; pr != nil && j.State == model.JobRunning {
			step, _, _ := strings.Cut(pr.Step, " · ")
			key += fmt.Sprintf("|%d|%s", int(pr.Percent)/10, step)
		}
		if p.keys[j.ID] != key {
			p.keys[j.ID] = key
			fmt.Fprintln(p.w, jobLine(j))
		}
	}
}

// followJobs shows the jobs until they all end. Ctrl-C or the timeout
// detaches: the jobs go on and the cancel commands are printed (detached true).
func followJobs(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, jobs []model.Job, timeout time.Duration) ([]model.Job, bool, error) {
	node := apiclient.NodeRef(n)
	p := newJobsPrinter(cmd)
	p.show(jobs)
	ids := make([]string, len(jobs))
	for i, j := range jobs {
		ids[i] = j.ID
	}
	last := jobs
	_, stop, interrupted, err := waitInterruptible(ctx, timeout, func(wctx context.Context) error {
		got, err := c.WaitJobs(wctx, node, ids, pollInterval, p.show)
		if len(got) == len(ids) {
			last = got
		}
		return err
	})
	stop()
	timedOut := errors.Is(err, context.DeadlineExceeded)
	if !interrupted && !timedOut {
		return last, false, err
	}
	stderr := cmd.ErrOrStderr()
	if timedOut {
		fmt.Fprintf(stderr, "The jobs did not end in %s.\n", timeout)
	}
	fmt.Fprintf(stderr, "The jobs go on in the background. Follow them with: knoll job ls%s\nCancel them with:\n", nodeFlag())
	for _, j := range last {
		if !apiclient.JobEnded(j.State) {
			fmt.Fprintf(stderr, "  knoll job cancel %s%s\n", j.ID, nodeFlag())
		}
	}
	if timedOut {
		return last, true, fmt.Errorf("the jobs did not end in %s", timeout)
	}
	return last, true, nil
}

// printQueued prints the jobs of a --no-wait prepare.
func printQueued(cmd *cobra.Command, jobs []model.Job) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), jobs)
	}
	out := cmd.OutOrStdout()
	for _, j := range jobs {
		fmt.Fprintf(out, "Queued job %s: %s\n", j.ID, j.Title)
	}
	fmt.Fprintf(out, "Follow them with: knoll job ls%s\n", nodeFlag())
	return nil
}

// finishJobs prints the end state of each job and returns the error of the worst one.
func finishJobs(cmd *cobra.Command, jobs []model.Job) error {
	if cli.json {
		if err := printJSON(cmd.OutOrStdout(), jobs); err != nil {
			return err
		}
	} else {
		for _, j := range jobs {
			fmt.Fprintln(cmd.OutOrStdout(), jobLine(j))
		}
	}
	return jobsError(jobs)
}

// jobsError is nil when every job is done, else an exitError: failed is worse than canceled.
func jobsError(jobs []model.Job) error {
	var failed, canceled []string
	for _, j := range jobs {
		switch j.State {
		case model.JobFailed:
			failed = append(failed, j.Title)
		case model.JobCanceled:
			canceled = append(canceled, j.Title)
		}
	}
	switch {
	case len(failed) > 0:
		return &exitError{code: exitJobFailed, err: fmt.Errorf("failed: %s", strings.Join(failed, ", "))}
	case len(canceled) > 0:
		return &exitError{code: exitJobCanceled, err: fmt.Errorf("canceled: %s", strings.Join(canceled, ", "))}
	}
	return nil
}
