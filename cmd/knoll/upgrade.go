package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// versionCell is "0.2.90", or "0.2.90 -> 0.2.91" when a newer version exists.
func versionCell(version string, update *model.UpdateStatus) string {
	if version == "" {
		return "-"
	}
	v := strings.TrimPrefix(version, "v")
	if latest := updateTo(version, update); latest != "" {
		return v + " -> " + latest
	}
	return v
}

// updateTo is the newer version that update reports (without "v"), or "".
func updateTo(version string, update *model.UpdateStatus) string {
	latest := ""
	if update != nil {
		latest = strings.TrimPrefix(update.Latest, "v")
	}
	if latest == strings.TrimPrefix(version, "v") {
		return ""
	}
	return latest
}

// vVersion is version with one "v" in front: nodes and relays report "v0.2.25" or "0.2.25".
func vVersion(version string) string { return "v" + strings.TrimPrefix(version, "v") }

func nodeUpgradeCmd() *cobra.Command {
	var yes, noWait bool
	cmd := &cobra.Command{
		Use:   "upgrade <node>",
		Short: "Update the Knoll of a node to the newest version of its channel (needs the upgrade action)",
		Long: `Update the Knoll of a node from here. The node downloads and checks the
new version as a job, installs it and starts again. A node that Knoll cannot
update itself (Homebrew, the .deb package, a container) prints the command to
run on that machine. A node that cannot read the releases gets the release
files of this machine; the GitHub token of this machine stays here. A node
that also runs the relay (knoll serve --relay-host) upgrades as the relay:
the same upgrade as ` + "`knoll relay upgrade`" + `, for the relay operator only.

The node refuses while it has a job that the restart cancels, for example a build
of a den image. Wait until the job ends, or cancel it with
` + "`knoll job cancel`" + `. The upgrade waits at most 6 hours, from the first refusal.
After that, the next try runs, and the restart cancels the job. No upgrade waits for a
job that runs, or waits in the queue, for more than 6 hours: the command names it
before the question. A node with Knoll 0.3.1 or older refuses only for a runtime job.
The Knoll of this machine (knoll serve or the app) looks at the other jobs of such a
node first. It cannot see a clone of a den that your team may not see: the restart
cancels that clone.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := nodeArg(args[0]); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			c := t.Client
			n, err := c.ResolveNode(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			ref := apiclient.NodeRef(n)
			out := cmd.OutOrStdout()
			if n.Update != nil && n.Update.RelayHost {
				// The node of a relay process upgrades as its relay: the same upgrade, for the relay operator.
				if n.Profile != "" {
					cli.profile = n.Profile
				}
				return runRelayUpgrade(cmd, yes, n.Name)
			}
			if n.Online && !model.HasFeature(n.Version, n.APIFeatures, model.FeatureUpgrade) {
				return fmt.Errorf("node %s runs Knoll %s, which cannot upgrade from here (needs v%s). Run `knoll update` on that machine",
					n.Name, vVersion(n.Version), model.NodeFeatureSince[model.FeatureUpgrade])
			}
			target := updateTo(n.Version, n.Update)
			question := fmt.Sprintf("Upgrade node %s from %s to the newest version?", n.Name, vVersion(n.Version))
			if target != "" {
				question = fmt.Sprintf("Upgrade node %s from %s to v%s?", n.Name, vVersion(n.Version), target)
			}
			st := nodeUpdate(ctx, c, n)
			noteWaitOver(cmd.ErrOrStderr(), st)
			if restartsKnoll(st) {
				if js, err := c.Jobs(ctx, ref); err == nil {
					noteLostJobs(cmd.ErrOrStderr(), js, waitIsOver(st))
				}
			}
			if err := confirm(cmd, yes, question); err != nil {
				return err
			}
			res, err := c.UpgradeNode(ctx, ref)
			if printRefusal(out, err, n.Name) {
				return nil
			}
			if err != nil {
				return err
			}
			if res.Status.Latest != "" {
				target = strings.TrimPrefix(res.Status.Latest, "v")
			}
			if cli.json && noWait {
				return printJSON(out, res)
			}
			if res.Job != nil {
				say(cmd.ErrOrStderr(), "Job %s: %s\n", res.Job.ID, res.Job.Title)
			}
			if noWait {
				say(out, "Upgrade of %s to v%s started. Follow it with `knoll job ls --node %s`.\n", n.Name, target, model.CommandArg(ref, "<ref>"))
				return nil
			}
			info, err := waitUpgrade(ctx, c, ref, res.Job, target, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(out, info)
			}
			say(out, "Node %s runs Knoll v%s.\n", info.Name, strings.TrimPrefix(info.Version, "v"))
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "return when the upgrade job is queued")
	return cmd
}

// upgradeError is the error of an upgrade that ended in state, "failed" or "canceled". The updater says itself that the
// update failed, and which version runs.
func upgradeError(state, why string) error {
	if strings.HasPrefix(why, "Update failed") {
		return errors.New(why)
	}
	return fmt.Errorf("upgrade %s: %s", state, dash(why))
}

// waitUpgrade follows the upgrade job until the node answers with version target, or until the job failed. The node is
// offline while it restarts. After that, it shows the job again with its result, also when its old version is back.
func waitUpgrade(ctx context.Context, c *apiclient.Client, ref string, job *model.Job, target string, log io.Writer) (*model.NodeInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	last := ""
	say := func(s string) {
		if s != last {
			sayln(log, s)
			last = s
		}
	}
	id := ""
	if job != nil {
		id = job.ID
	}
	done := id == ""
	for {
		running := false
		var canceled error
		if !done {
			js, err := c.Jobs(ctx, ref)
			// No answer or no job is not the end of the job: the node restarts, or the connection broke.
			if got, missing := apiclient.PickJobs(js, []string{id}); err == nil && missing == "" {
				switch j := got[0]; j.State {
				case model.JobFailed:
					return nil, upgradeError(j.State, j.Error)
				case model.JobCanceled: // by a user, or because the node restarts: only the node knows
					canceled = upgradeError(j.State, j.Error)
				case model.JobDone:
					done = true
					say("Installed. The node restarts")
				default:
					running = true
					if j.Progress != nil {
						say(fmt.Sprintf("%s %.0f%%", j.Progress.Step, j.Progress.Percent))
					}
				}
			}
		}
		if !running {
			info, err := c.NodeInfo(ctx, ref)
			switch {
			case err != nil:
				say("Waiting for the node to come back")
			case target == "" && canceled == nil || strings.TrimPrefix(info.Version, "v") == target:
				return info, nil
			case info.Update.FailedRun(id) != "":
				return nil, upgradeError(model.JobFailed, info.Update.FailedRun(id))
			case canceled != nil && !info.Update.Runs(id):
				return nil, canceled
			case info.Update == nil:
			case info.Update.State == model.UpdateError:
				return nil, upgradeError(model.JobFailed, info.Update.Error)
			case info.Update.State == model.UpdateReady && info.Update.Command != "":
				return nil, fmt.Errorf("the new version is installed: run on that machine: %s", info.Update.Command)
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the node did not come back with v%s: %w", target, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func relayCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "relay",
		Aliases: []string{"relays"},
		Short:   "List the relays of your profiles with their versions; upgrade a relay (operator)",
	}
	pf := cmd.PersistentFlags()
	pf.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.BoolVar(&cli.json, "json", false, "print JSON")
	cmd.AddCommand(relayLsCmd(), relayUpgradeCmd())
	return cmd
}

// relayRow is one relay of `knoll relay ls`.
type relayRow struct {
	URL      string           `json:"url"`
	Profiles []string         `json:"profiles"`
	Info     *model.RelayInfo `json:"info,omitempty"`
	Operator bool             `json:"operator"`
	Error    string           `json:"error,omitempty"`
}

// relayRows groups the profiles by relay URL and asks each relay for its info.
func relayRows(ctx context.Context, entries []profiles.Entry) []relayRow {
	var rows []relayRow
	idx := map[string]int{}
	for _, e := range entries {
		i, ok := idx[e.RelayURL]
		if !ok {
			i = len(rows)
			idx[e.RelayURL] = i
			rows = append(rows, relayRow{URL: e.RelayURL})
		}
		rows[i].Profiles = append(rows[i].Profiles, e.Name)
		c := apiclient.New(e.RelayURL, e.Session)
		ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if rows[i].Info == nil && rows[i].Error == "" {
			info, err := c.RelayInfo(ictx)
			if err != nil {
				rows[i].Error = err.Error()
			}
			rows[i].Info = info
		}
		if me, err := c.Me(ictx); err == nil && me.Operator {
			rows[i].Operator = true
		}
		cancel()
	}
	return rows
}

func relayLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the relays of your profiles: version, update, signup, operator",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			store, err := openStore()
			if err != nil {
				return err
			}
			entries, err := store.List()
			if err != nil {
				return err
			}
			rows := relayRows(ctx, entries)
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(rows))
			}
			if len(rows) == 0 {
				sayln(cmd.OutOrStdout(), "No relays. Sign in with `knoll login --relay <url>`.")
				return nil
			}
			tw := newTable(cmd.OutOrStdout())
			tw.row("RELAY\tVERSION\tSTATUS\tSIGNUP\tOPERATOR\tPROFILES")
			for _, r := range rows {
				version, status, signup := "-", "unreachable", "-"
				if r.Info != nil {
					status, signup = "online", r.Info.Signup
					version = versionCell(r.Info.Version, &model.UpdateStatus{Latest: r.Info.Latest})
				}
				tw.row("%s\t%s\t%s\t%s\t%v\t%s", r.URL, version, status, signup, r.Operator, strings.Join(r.Profiles, ", "))
			}
			return tw.flush()
		},
	}
}

func relayUpgradeCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "upgrade [profile]",
		Short: "Update the relay of a profile to the newest version (relay operator only)",
		Long: `Update the Knoll of a relay host. Only the relay operator may do this. The
relay host runs the same upgrade as a node: with a running ` + "`knoll serve`" + ` on this
machine, the upgrade goes through it, and the relay host gets the release files
of this machine when it cannot read the releases itself. Every node and user
loses the relay while it restarts.

The relay host refuses while it has a job that the restart cancels, for example a build
of a den image. Wait until the job ends, or cancel it with
` + "`knoll job cancel`" + `. The upgrade waits at most 6 hours, from the first refusal.
After that, the next try runs, and the restart cancels the job. No upgrade waits for a
job that runs, or waits in the queue, for more than 6 hours. A relay host
with Knoll 0.3.1 or older refuses only for a runtime job.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				cli.profile = args[0]
			}
			return runRelayUpgrade(cmd, yes, "")
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

// runRelayUpgrade upgrades the relay host of the profile (cli.profile). node: the name of the node of the relay
// process when the user asked to upgrade that node; its upgrade is the relay upgrade.
func runRelayUpgrade(cmd *cobra.Command, yes bool, node string) error {
	ctx, cancel := commandContext(cmd)
	defer cancel()
	c, rt, err := relayClient(ctx)
	if err != nil {
		return err
	}
	info, err := c.RelayInfo(ctx)
	if err != nil {
		return err
	}
	features := model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince)
	if !slices.Contains(features, model.RelayFeatureUpgrade) {
		return fmt.Errorf("relay %s runs Knoll %s, which cannot upgrade from here (needs v%s). Update it on the relay host",
			c.BaseURL(), vVersion(info.Version), model.RelayFeatureSince[model.RelayFeatureUpgrade])
	}
	// The local hub offers its release files, as for a node.
	var hub *apiclient.Client
	if o, err := options(); err == nil && rt.Profile != nil {
		o.Team = "" // a relay is in no team
		if t, err := apiclient.Resolve(ctx, o); err == nil && t.LocalHub(ctx) {
			hub = t.Client
		}
	}
	to := "the newest version"
	if info.Latest != "" && strings.TrimPrefix(info.Latest, "v") != strings.TrimPrefix(info.Version, "v") {
		to = vVersion(info.Latest)
	}
	question := fmt.Sprintf("Upgrade relay %s from %s to %s? Every node and user loses the relay while it restarts.", c.BaseURL(), vVersion(info.Version), to)
	if node != "" {
		question = fmt.Sprintf("Node %s also runs the relay %s: it upgrades as the relay. Upgrade it from %s to %s? The relay restarts too, and every node and user loses it for a few seconds.",
			node, c.BaseURL(), vVersion(info.Version), to)
	}
	if st, err := c.RelayUpdate(ctx); err == nil {
		noteWaitOver(cmd.ErrOrStderr(), st)
	}
	if err := confirm(cmd, yes, question); err != nil {
		return err
	}
	var res *model.UpgradeResponse
	if hub != nil {
		res, err = hub.UpgradeProfileRelay(ctx, rt.Profile.Name)
	} else {
		res, err = c.UpgradeRelay(ctx)
	}
	if e, ok := errors.AsType[*apiclient.Error](err); ok && e.Status == http.StatusForbidden && node != "" {
		return fmt.Errorf("node %s also runs the relay: upgrading it restarts the relay, so it needs the relay operator role", node)
	}
	if printRefusal(cmd.OutOrStdout(), err, "the relay host") {
		return nil
	}
	if err != nil {
		return err
	}
	target := strings.TrimPrefix(res.Status.Latest, "v")
	say(cmd.ErrOrStderr(), "Upgrade to v%s started\n", target)
	id := ""
	if res.Job != nil {
		id = res.Job.ID
	}
	got, err := waitRelay(ctx, c, id, target, cmd.ErrOrStderr())
	if err != nil {
		return err
	}
	say(cmd.OutOrStdout(), "Relay %s runs Knoll %s.\n", c.BaseURL(), vVersion(got))
	return nil
}

// nodeUpdate is the update status that the node itself gives: an older relay drops the new fields from its node list. The
// list still has the wait that the local hub keeps for an older node.
func nodeUpdate(ctx context.Context, c *apiclient.Client, n *model.NodeSummary) *model.UpdateStatus {
	info, err := c.NodeInfo(ctx, apiclient.NodeRef(n))
	if err != nil || info.Update == nil || info.Update.WaitsUntil == nil && !info.Update.NoRestart {
		return n.Update
	}
	return info.Update
}

// noteWaitOver tells the user before the question that the upgrade does not wait for jobs any more.
func noteWaitOver(w io.Writer, st *model.UpdateStatus) {
	if restartsKnoll(st) && waitIsOver(st) {
		sayln(w, jobs.WaitOver+".")
	}
}

func waitIsOver(st *model.UpdateStatus) bool {
	return st != nil && st.WaitsUntil != nil && !time.Now().Before(*st.WaitsUntil)
}

// restartsKnoll reports whether an upgrade of a node with the status st restarts it: not a container, for example.
func restartsKnoll(st *model.UpdateStatus) bool {
	return st == nil || !st.NoRestart && st.Method != model.UpdateMethodImage && st.Method != model.UpdateMethodNone
}

// noteLostJobs names the jobs of js that the restart cancels, when the update does not wait for them: its wait is over
// (over), or each of them runs or waits for longer than the limit of one job. With another job, the update refuses.
func noteLostJobs(w io.Writer, js []model.Job, over bool) {
	lost := jobs.Lost(js)
	if _, waits := jobs.RestartBlocker(js, time.Now()); len(lost) == 0 || waits && !over {
		return
	}
	names := make([]string, len(lost))
	for i, j := range lost {
		names[i] = fmt.Sprintf("%q", j.Title)
	}
	list := names[len(names)-1]
	if len(names) > 1 {
		list = strings.Join(names[:len(names)-1], ", ") + " and " + list
	}
	if !over {
		sayln(w, "Knoll does not wait for a job that runs, or waits in the queue, for more than 6 hours.")
	}
	say(w, "The restart cancels %s.\n", list)
}

// printRefusal prints a 409 manual_update of an upgrade of name (a node or the relay host): the reason,
// where to set a missing GitHub token, and the command to run on that machine. It reports whether err
// was such a refusal.
func printRefusal(out io.Writer, err error, name string) bool {
	command, ok := apiclient.IsManualUpdate(err)
	if !ok {
		return false
	}
	var e *apiclient.Error
	errors.As(err, &e)
	say(out, "%s.\n", e.Message)
	if e.NeedsToken {
		say(out, "Set a GitHub token on %s (Settings, Updates, or KNOLL_RELEASE_TOKEN), then try again.\n", name)
	}
	if command != "" {
		say(out, "Run on %s: %s\n", name, command)
	}
	return true
}

// waitRelay polls the relay until it reports version target, or until the update of job id failed.
func waitRelay(ctx context.Context, c *apiclient.Client, id, target string, log io.Writer) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	last := ""
	for {
		st, err := c.RelayUpdate(ctx)
		line := "Waiting for the relay to come back"
		if err == nil {
			if why := st.FailedRun(id); why != "" {
				return "", upgradeError(model.JobFailed, why)
			}
			if st.State == model.UpdateError {
				return "", upgradeError(model.JobFailed, st.Error)
			}
			line = st.State
			if st.Progress != nil {
				line = fmt.Sprintf("%s %.0f%%", st.Progress.Step, st.Progress.Percent)
			}
			if strings.TrimPrefix(st.Current, "v") == target {
				return st.Current, nil
			}
		}
		if line != last {
			sayln(log, line)
			last = line
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("the relay did not come back with v%s: %w", target, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}
