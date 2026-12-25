package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// activityWait is the long poll of --follow in seconds.
const activityWait = 25

func denActivityCmd() *cobra.Command {
	var follow, detailed bool
	var since, actor, kind string
	var limit int
	cmd := &cobra.Command{
		Use:   "activity <den>",
		Short: "Show the activity log of a den",
		Long: "Show who did what in a den, oldest first: lifecycle, commands, files, ports, display, secrets.\n" +
			"--kind takes groups (" + strings.Join(model.ActivityGroups, ", ") + ") or action prefixes (exec, file.upload), comma separated.\n" +
			"--detailed adds the input entries of detailed mode (needs manage). --json prints one JSON entry per line.",
		Example: `  knoll den activity dev
  knoll den activity dev --since 1h --kind commands,files
  knoll den activity dev --follow
  knoll den activity mode dev detailed --retention 3`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			from, err := apiclient.ParseSince(since, time.Now())
			if err != nil {
				return err
			}
			groups, prefixes := splitKinds(kind)
			q := apiclient.ActivityQuery{Limit: limit, Since: from, Actor: actor, Detailed: detailed}
			// Kinds are or-ed: with action prefixes the groups are filtered here.
			keep := func(model.ActivityEvent) bool { return true }
			switch {
			case len(prefixes) == 0:
				q.Groups = groups
			case len(groups) == 0 && len(prefixes) == 1:
				q.Query = prefixes[0]
				fallthrough
			default:
				keep = func(e model.ActivityEvent) bool {
					return slices.Contains(groups, e.Group) || slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(e.Action, p) })
				}
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			node, w := apiclient.NodeRef(n), cmd.OutOrStdout()
			page, err := c.Activity(ctx, node, b.ID, q)
			if err != nil {
				return err
			}
			if !cli.json && !follow && len(page.Events) == 0 {
				sayln(cmd.ErrOrStderr(), "No entries.")
				return nil
			}
			if !cli.json {
				say(w, activityRowFormat, "TIME", "ACTOR", "ACTION", "RESULT", "TEXT")
			}
			if err := printActivity(w, page.Events, keep); err != nil {
				return err
			}
			if !follow {
				return nil
			}
			q.Since, q.Limit, q.Wait = time.Time{}, 1000, activityWait
			for latest := page.Latest; ; {
				q.After = latest
				page, err := c.Activity(ctx, node, b.ID, q)
				if ctx.Err() != nil {
					return nil
				}
				if err != nil {
					return err
				}
				if err := printActivity(w, page.Events, keep); err != nil {
					return err
				}
				latest = max(latest, page.Latest)
			}
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&follow, "follow", "f", false, "keep printing new entries until Ctrl-C")
	f.StringVar(&since, "since", "", "only entries after this time: a duration (30m, 2h, 7d) or RFC 3339")
	f.StringVar(&actor, "actor", "", "only entries of actors that contain this text (label, email or id)")
	f.StringVar(&kind, "kind", "", "only these groups or action prefixes, comma separated")
	f.BoolVar(&detailed, "detailed", false, "add detailed entries: terminal and display input, clipboard (needs manage)")
	f.IntVar(&limit, "limit", 100, "the newest N entries (max 1000)")
	cmd.AddCommand(activityModeCmd(), activityStatusCmd(), activityExportCmd(), activityVerifyCmd(), activityDeleteCmd())
	return cmd
}

func activityTarget(ctx context.Context, ref string, eff apiclient.Effect) (*apiclient.Client, *model.NodeSummary, *model.Den, error) {
	c, err := newClient(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	n, b, err := target(ctx, c, ref, eff)
	return c, n, b, err
}

// splitKinds splits --kind into groups and action prefixes.
func splitKinds(s string) (groups, prefixes []string) {
	for _, k := range splitList(s) {
		if slices.Contains(model.ActivityGroups, k) {
			groups = append(groups, k)
		} else {
			prefixes = append(prefixes, k)
		}
	}
	return groups, prefixes
}

const activityRowFormat = "%-19s  %-28s  %-20s  %-6s  %s\n"

// printActivity prints the entries that keep accepts oldest first (the node
// sends them newest first).
func printActivity(w io.Writer, events []model.ActivityEvent, keep func(model.ActivityEvent) bool) error {
	enc := json.NewEncoder(w)
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		if !keep(e) {
			continue
		}
		if cli.json {
			if err := enc.Encode(e); err != nil {
				return err
			}
			continue
		}
		text := e.Text
		if e.Error != "" {
			text += ": " + e.Error
		}
		if _, err := say(w, activityRowFormat, e.Time.Local().Format(time.DateTime), clip(e.Actor.Label, 28), e.Action, e.Result, text); err != nil {
			return err
		}
	}
	return nil
}

// clip shortens s to n runes with an ellipsis.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func activityModeCmd() *cobra.Command {
	var retention, maxSize int
	var clipboard, yes bool
	cmd := &cobra.Command{
		Use:   "mode <den> basic|detailed",
		Short: "Set the activity mode of a den",
		Long: "Set the activity mode of a den. Basic logs actions. Detailed also logs terminal input, display input and clipboard events.\n" +
			"--retention and --max-size set the limits of that mode. Changes need manage on the den.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			mode := args[1]
			if mode != model.ActivityBasic && mode != model.ActivityDetailed {
				return fmt.Errorf("mode %q: use basic or detailed", mode)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			node := apiclient.NodeRef(n)
			req := model.ActivitySettingsRequest{Mode: &mode}
			days, mb := &req.BasicRetentionDays, &req.BasicMaxMB
			if mode == model.ActivityDetailed {
				days, mb = &req.DetailedRetentionDays, &req.DetailedMaxMB
			}
			if cmd.Flags().Changed("retention") {
				*days = &retention
			}
			if cmd.Flags().Changed("max-size") {
				*mb = &maxSize
			}
			if cmd.Flags().Changed("clipboard-text") {
				req.ClipboardText = &clipboard
			}
			if mode == model.ActivityDetailed && !yes {
				st, err := c.ActivityStatus(ctx, node, b.ID)
				if err != nil {
					return err
				}
				if st.Settings.Mode != model.ActivityDetailed {
					s := st.Settings
					applyRequest(&s, req)
					say(cmd.ErrOrStderr(), "Detailed mode logs terminal input, display input and clipboard events. Typed passwords can be in the log.\n"+
						"It uses about %s MB for each hour of desktop use and %s MB for each hour of terminal use.\n"+
						"Detailed entries stay %d days, up to %d MB. At that size detailed logging pauses.\n",
						trimZero(st.Estimate.DesktopMBPerHour), trimZero(st.Estimate.TerminalMBPerHour), s.DetailedRetentionDays, s.DetailedMaxMB)
					if err := confirm(cmd, false, "Turn on detailed mode for "+b.Name+"?"); err != nil {
						return err
					}
				}
			}
			st, err := c.SetActivitySettings(ctx, node, b.ID, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), st)
			}
			return printActivityStatus(cmd.OutOrStdout(), b.Name, st)
		},
	}
	f := cmd.Flags()
	f.IntVar(&retention, "retention", 0, "keep the entries of this mode for this many days (1-3650)")
	f.IntVar(&maxSize, "max-size", 0, "maximum size of the entries of this mode in MB (1-102400)")
	f.BoolVar(&clipboard, "clipboard-text", false, "detailed mode: also store the text of clipboard events")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask before detailed mode")
	return cmd
}

// applyRequest sets the fields of req on s, for the warning before the change.
func applyRequest(s *model.ActivitySettings, req model.ActivitySettingsRequest) {
	if req.DetailedRetentionDays != nil {
		s.DetailedRetentionDays = *req.DetailedRetentionDays
	}
	if req.DetailedMaxMB != nil {
		s.DetailedMaxMB = *req.DetailedMaxMB
	}
}

func activityStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <den>",
		Short: "Show the mode, size and limits of the activity log of a den",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			st, err := c.ActivityStatus(ctx, apiclient.NodeRef(n), b.ID)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), st)
			}
			return printActivityStatus(cmd.OutOrStdout(), b.Name, st)
		},
	}
}

func printActivityStatus(w io.Writer, name string, st *model.ActivityStatus) error {
	s := st.Settings
	clipText := "off"
	if s.ClipboardText {
		clipText = "on"
	}
	say(w, "Activity log of %s\n", name)
	say(w, "Mode:       %s (clipboard text %s)\n", s.Mode, clipText)
	if s.Mode == model.ActivityDetailed {
		state := "capturing"
		if !st.Capturing {
			state = "not capturing"
		}
		if st.Paused != "" {
			state = "paused (" + st.Paused + ")"
			if st.PausedMessage != "" {
				state += ": " + st.PausedMessage
			}
		}
		say(w, "Capture:    %s\n", state)
	}
	oldest := "-"
	if st.Oldest != nil {
		oldest = st.Oldest.Local().Format(time.DateTime)
	}
	say(w, "Entries:    %d (newest #%d, oldest %s)\n", st.Events, st.Latest, oldest)
	say(w, "Basic:      %s of %d MB, %d days\n", humanBytes(st.BasicBytes), s.BasicMaxMB, s.BasicRetentionDays)
	say(w, "Detailed:   %s of %d MB, %d days\n", humanBytes(st.DetailedBytes), s.DetailedMaxMB, s.DetailedRetentionDays)
	say(w, "Disk free:  %s%%\n", trimZero(st.DiskFreePct))
	say(w, "Estimate:   %s MB/h desktop, %s MB/h terminal (detailed)\n", trimZero(st.Estimate.DesktopMBPerHour), trimZero(st.Estimate.TerminalMBPerHour))
	if st.DeletedAt != nil {
		say(w, "Deleted:    %s; the log stays 7 days\n", st.DeletedAt.Local().Format(time.DateTime))
	}
	return nil
}

func activityExportCmd() *cobra.Command {
	var format, out string
	var detailed bool
	cmd := &cobra.Command{
		Use:   "export <den>",
		Short: "Save the activity log of a den as JSON Lines or CSV",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "jsonl" && format != "csv" {
				return fmt.Errorf("--format %q: use jsonl or csv", format)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			opts := apiclient.ActivityExportOptions{Format: format, Detailed: detailed}
			if out == "-" {
				_, err := c.ActivityExport(ctx, apiclient.NodeRef(n), b.ID, opts, cmd.OutOrStdout())
				return err
			}
			if out == "" {
				out = b.Name + "-activity." + format
			}
			pr, pw := io.Pipe()
			go func() {
				_, err := c.ActivityExport(ctx, apiclient.NodeRef(n), b.ID, opts, pw)
				pw.CloseWithError(err)
			}()
			size, err := writeFileAtomic(out, pr, 0o644)
			if err != nil {
				return err
			}
			if detailed {
				// Detailed entries can hold typed text.
				if err := os.Chmod(out, 0o600); err != nil {
					return err
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"path": out, "bytes": size})
			}
			say(cmd.OutOrStdout(), "Saved %s (%s)\n", out, humanBytes(size))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&format, "format", "jsonl", "jsonl or csv")
	f.BoolVar(&detailed, "detailed", false, "add detailed entries (needs manage)")
	f.StringVarP(&out, "output", "o", "", "output file, - for standard output (default <den name>-activity.<format>)")
	return cmd
}

func activityVerifyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "verify <den>",
		Short: "Check the hash chains of the activity log of a den",
		Long:  "Check that no entry of the activity log changed. Retention and deletes remove only the oldest entries; the check covers them. The exit code is 1 when the check fails.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			v, err := c.VerifyActivity(ctx, apiclient.NodeRef(n), b.ID)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if cli.json {
				if err := printJSON(w, v); err != nil {
					return err
				}
			} else {
				for _, ch := range v.Chains {
					say(w, "Chain %s: %d to %d, %d removed\n", ch.Name, ch.First, ch.Last, ch.Removed)
				}
			}
			if !v.OK {
				msg := "the activity log of " + b.Name + " failed the check"
				if v.BrokenAt > 0 {
					msg += fmt.Sprintf(" at entry #%d", v.BrokenAt)
				}
				if v.Problem != "" {
					msg += ": " + v.Problem
				}
				return &exitError{code: 1, err: errors.New(msg)}
			}
			if !cli.json {
				say(w, "OK: %d entries checked, newest #%d\n", v.Checked, v.Latest)
			}
			return nil
		},
	}
}

func activityDeleteCmd() *cobra.Command {
	var confirmName string
	cmd := &cobra.Command{
		Use:   "delete <den> --confirm <den name>",
		Short: "Delete the activity log of a den",
		Long:  "Delete every entry of the activity log of a den, except the entries about the log itself. The delete is logged. It needs manage on the den.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if confirmName == "" {
				return errors.New("--confirm <den name> is required")
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, b, err := activityTarget(ctx, args[0], apiclient.EffectDestroy)
			if err != nil {
				return err
			}
			st, err := c.DeleteActivity(ctx, apiclient.NodeRef(n), b.ID, confirmName)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), st)
			}
			say(cmd.OutOrStdout(), "Deleted the activity log of %s. %d entries remain.\n", b.Name, st.Events)
			return nil
		},
	}
	cmd.Flags().StringVar(&confirmName, "confirm", "", "the den name, to confirm")
	return cmd
}
