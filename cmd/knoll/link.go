package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/server"
)

func linkCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "link",
		Aliases: []string{"links"},
		Short:   "Link this node to teams on relays, so their members can use it",
		Long: `A link attaches this node to one team on one relay. A node can have many links.
Dens created through a link are visible only through that link (and locally).

When "knoll serve" runs, these commands change it at once. Otherwise they update
$KNOLL_HOME/config.json, and the next "knoll serve" connects the links.`,
	}
	pf := cmd.PersistentFlags()
	pf.StringVar(&cli.home, "home", "", "Knoll home directory (env KNOLL_HOME, default ~/.knoll)")
	pf.BoolVar(&cli.json, "json", false, "print JSON")

	ls := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the links of this node, and the lost links",
		Long: `Shows the links of this node. After them, it shows the lost links: dens of this
node belong to them, but config.json does not have them, for example after a
restore of an older file. Knoll keeps these dens.

--json prints only the links.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			var links []model.NodeLink
			hub := localHub(ctx)
			home, err := homePath()
			if err != nil {
				return err
			}
			running := hub != nil
			if running {
				links, err = hub.Links(ctx)
			} else {
				links, err = server.ReadLinks(home)
			}
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(links))
			}
			defer func() {
				lost, err := lostLinks(ctx, hub, home)
				if err != nil {
					say(cmd.ErrOrStderr(), "Knoll cannot look for lost links: %v\n", err)
				}
				printLostLinks(cmd.OutOrStdout(), lost)
			}()
			if len(links) == 0 {
				sayln(cmd.OutOrStdout(), "No links. Add one with `knoll link add`.")
				return nil
			}
			tw := newTable(cmd.OutOrStdout())
			tw.row("ID\tRELAY\tTEAM\tNODE ID\tPROFILE\tSTATUS")
			for _, l := range links {
				status := "not running"
				if running {
					status = "disconnected"
					if l.Connected {
						status = "connected"
					}
					if l.Error != "" {
						status += ": " + l.Error
					}
				}
				tw.row("%s\t%s\t%s\t%s\t%s\t%s", l.ID, l.RelayURL, label(dash(l.TeamName)), l.NodeID, dash(l.Profile), status)
			}
			return tw.flush()
		},
	}

	var relay, code string
	var insecure bool
	const insecureHelp = "allow an http:// relay URL that is not loopback (env KNOLL_INSECURE_RELAY); when \"knoll serve\" runs, its own setting decides"
	add := &cobra.Command{
		Use:   "add",
		Short: "Link this node to a team: with a profile (--profile/--team) or a pairing code (--relay --code)",
		Example: `  knoll link add                          # the current profile and its team
  knoll link add --profile work --team ops
  knoll link add --relay https://relay.example.com --code ABCD-EFGH`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			var req model.LinkRequest
			var profile model.Profile
			switch {
			case code != "":
				if relay == "" {
					return errors.New("--code needs --relay")
				}
				u, err := apiclient.NormalizeRelayURL(relay, insecure || insecureEnv())
				if err != nil {
					return err
				}
				req = model.LinkRequest{RelayURL: u, Code: code}
			case relay != "":
				return errors.New("--relay needs --code; to link with a profile, use --profile and --team")
			default:
				store, err := openStore()
				if err != nil {
					return err
				}
				p, err := selectedProfile(store)
				if err != nil {
					if errors.Is(err, profiles.ErrNoProfile) {
						return errors.New("sign in first (`knoll login --relay <url>`), or use a pairing code: --relay <url> --code <code>")
					}
					return err
				}
				team := cli.team
				if team == "" {
					team = p.Team
				}
				profile, req = p.Profile, model.LinkRequest{Profile: p.Name, Team: team}
			}
			var l model.NodeLink
			if hub := localHub(ctx); hub != nil {
				if req.Team != "" {
					var err error
					if req.Team, err = hub.LinkTeam(ctx, profile, req.Team); err != nil {
						return serverDecidesHTTP(err, insecure)
					}
				}
				nl, err := hub.CreateLink(ctx, req)
				if err != nil {
					return serverDecidesHTTP(err, insecure)
				}
				l = *nl
			} else {
				home, err := homePath()
				if err != nil {
					return err
				}
				if l, err = server.AddLink(ctx, home, insecure || insecureEnv(), req); err != nil {
					return err
				}
				defer sayln(cmd.ErrOrStderr(), "Start `knoll serve` to connect this link.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), l)
			}
			say(cmd.OutOrStdout(), "Linked this node to team %s on %s (link %s).\n", label(dash(l.TeamName)), l.RelayURL, l.ID)
			return nil
		},
	}
	add.Flags().StringVar(&relay, "relay", "", "relay base URL (with --code)")
	add.Flags().StringVar(&code, "code", "", "pairing code from `knoll pair` or the web UI")
	add.Flags().BoolVar(&insecure, "insecure-relay", false, insecureHelp)

	setURL := &cobra.Command{
		Use:   "set-url <link id> <url>",
		Short: "Change the relay URL of a link and keep its dens",
		Long: `Use this when the relay of a link moves to a new URL. The link keeps its id,
its node token and its dens.

Knoll first makes sure that the new URL is the same relay and team. It does not
send the node token before that. If the check fails, nothing changes. The new
URL must be the public URL of the relay (--public-url of the relay), or a
loopback URL. The relay needs Knoll v` + model.RelayFeatureSince[model.RelayFeatureIdentity] + ` or newer.

This changes one link. Each link of the relay needs its own set-url.

This does not change the relay URL of a profile. For that, sign in again with
the same name: knoll login --relay <url> --name <profile>. A moved link does not
belong to a profile with another URL any more. Do not remove the old profile
before you moved all its links: that removes the links that still belong to it,
and deletes their dens.`,
		Example: `  knoll link ls
  knoll link set-url 3f9c2a1b7d4e https://relay.example.com`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			u, err := apiclient.NormalizeRelayURL(args[1], insecure || insecureEnv())
			if err != nil {
				return err
			}
			var l model.NodeLink
			if hub := localHub(ctx); hub != nil {
				nl, err := hub.SetLinkURL(ctx, args[0], u)
				if err != nil {
					return serverDecidesHTTP(err, insecure)
				}
				l = *nl
				if !l.Connected {
					defer sayln(cmd.ErrOrStderr(), "The link is not connected yet. Run `knoll link ls` to see its status.")
				}
			} else {
				home, err := homePath()
				if err != nil {
					return err
				}
				if l, err = server.SetLinkURL(ctx, home, insecure || insecureEnv(), args[0], u); err != nil {
					return err
				}
				defer sayln(cmd.ErrOrStderr(), "Start `knoll serve` to connect this link.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), l)
			}
			say(cmd.OutOrStdout(), "Link %s uses %s now. It keeps its dens.\n", l.ID, l.RelayURL)
			return nil
		},
	}
	setURL.Flags().BoolVar(&insecure, "insecure-relay", false, insecureHelp)

	var yes bool
	rm := &cobra.Command{
		Use:     "rm <link id>",
		Aliases: []string{"remove"},
		Short:   "Remove a link and DELETE its dens: the node leaves that team",
		Long: `The node leaves the team of the link, and Knoll deletes all dens of the link,
with all files in them. You cannot undo this. The command shows the number of
dens and asks first.

For a lost link (see "knoll link ls"), the command only deletes its dens. To
keep them, use "knoll link move-dens".

To change only the URL of the relay, use "knoll link set-url". It keeps the dens.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			hub := localHub(ctx)
			var counted []string // nil with --yes: all dens go
			if !yes {
				var question string
				var err error
				question, counted, err = removeLinkQuestion(ctx, hub, args[0])
				if err != nil {
					return err
				}
				if err := confirm(cmd, false, question); err != nil {
					return err
				}
			}
			if hub != nil {
				if err := hub.DeleteLink(ctx, args[0], counted); err != nil {
					return removalGoesOn(ctx, err)
				}
				defer noteWaitingDens(ctx, cmd, hub, func(id string) bool { return id == args[0] })
			} else {
				home, err := homePath()
				if err != nil {
					return err
				}
				if err := server.RemoveLink(ctx, home, insecure || insecureEnv(), args[0], counted); err != nil {
					return err
				}
				defer sayln(cmd.ErrOrStderr(), "The next `knoll serve` deletes the dens of this link, when the engine that has their containers is in use.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"removed": args[0]})
			}
			say(cmd.OutOrStdout(), "Removed link %s.\n", args[0])
			return nil
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	rm.Flags().BoolVar(&insecure, "insecure-relay", false, insecureHelp)
	cmd.AddCommand(ls, add, setURL, rm, moveDensCommand())
	return cmd
}

// removalGoesOn explains err when the user stopped the command before the server answered: the removal does not
// stop with it.
func removalGoesOn(ctx context.Context, err error) error {
	var answer *apiclient.Error
	if ctx.Err() == nil || errors.As(err, &answer) {
		return err
	}
	return errors.New("the command stopped, but `knoll serve` continues the removal, and the dens can go. Run `knoll link ls` to see the links that are left")
}

// lostLinks are the lost links of the running hub, or of home when no server runs (hub is nil).
// A hub that is too old to know them has none.
func lostLinks(ctx context.Context, hub *apiclient.Client, home string) ([]model.LostLink, error) {
	if hub == nil {
		return server.LostLinks(ctx, home)
	}
	lost, err := hub.LostLinks(ctx)
	if apiclient.IsNeedsUpgrade(err) {
		return nil, nil
	}
	return lost, err
}

// noteWaitingDens says on stderr when dens of links that this command removed are still there. The removal is
// done, so an error of this check is no error of the command.
func noteWaitingDens(ctx context.Context, cmd *cobra.Command, hub *apiclient.Client, removedNow func(id string) bool) {
	lost, err := lostLinks(ctx, hub, "")
	if err != nil {
		say(cmd.ErrOrStderr(), "Knoll cannot make sure that the dens of the removed links are gone: %v\nRun `knoll link ls` to see them.\n", err)
		return
	}
	for _, l := range lost {
		if !removedNow(l.ID) {
			continue
		}
		them := pronoun(l.Dens)
		next := fmt.Sprintf("Knoll keeps %s as a lost link. To delete %s, run `knoll link rm %s`.", them, them, model.CommandArg(l.ID, "<lost id>"))
		if l.RemovedDens > 0 {
			goes, others := them, ""
			if l.RemovedDens < l.Dens {
				goes, others = fmt.Sprintf("%d of them", l.RemovedDens), " Knoll keeps the others as a lost link."
			}
			next = "The next start of `knoll serve` deletes " + goes + ", when the engine that has the containers is in use. " +
				"If that engine is gone, run `knoll den rm --forget <den>`." + others
		}
		sayln(cmd.ErrOrStderr(), densOfLink(l.Dens, "link "+l.ID)+next)
	}
}

func pronoun(dens int) string {
	if dens == 1 {
		return "it"
	}
	return "them"
}

func printLostLinks(w io.Writer, lost []model.LostLink) {
	if len(lost) == 0 {
		return
	}
	say(w, "\nLost links: dens of this machine belong to them, but config.json does not have them.\n")
	tw := newTable(w)
	tw.row("ID\tDENS\tSTATUS")
	for _, l := range lost {
		status := "lost: Knoll keeps the dens"
		if l.RemovedDens == l.Dens {
			status = "removed: the next start of `knoll serve` with the engine of the dens deletes them"
		} else if l.RemovedDens > 0 {
			status = fmt.Sprintf("removed: the next start of `knoll serve` with the engine of the dens deletes %d of them and keeps the others", l.RemovedDens)
		}
		tw.row("%s\t%d\t%s", l.ID, l.Dens, status)
	}
	tw.flush()
	say(w, `
To keep the dens, restore the config.json that has the link, or move them:
  knoll link move-dens <lost id> --to <link id>
  knoll link move-dens <lost id> --local
To delete the dens: knoll link rm <lost id>
If the engine with their containers is gone: knoll den rm --forget <den>
`)
}

func moveDensCommand() *cobra.Command {
	var to string
	var local, yes bool
	cmd := &cobra.Command{
		Use:   "move-dens <lost link id> (--to <link id> | --local)",
		Short: "Move the dens of a lost link to a link of this node, or make them local",
		Long: `A lost link is a link id that dens of this node have, but that config.json does
not have. "knoll link ls" shows the lost links. This command moves all dens of
one lost link. It needs a running "knoll serve".

With --to, the members of the team of that link can use the dens, with all files
and recordings in them. So the command asks first, and all dens of the lost link
must be stopped, and the runtime must know their containers. With --local, only
this machine sees the dens. They can run.

Knoll detaches the team secrets, and removes the den entrances that team members
made. Secret values in files and in environment variables stay in the dens.`,
		Example: `  knoll link ls
  knoll link move-dens 3f9c2a1b7d4e --to 8a1d5c0e9b27
  knoll link move-dens 3f9c2a1b7d4e --local`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			hub := localHub(ctx)
			if hub == nil {
				return errors.New("a move of dens needs a running server. Start `knoll serve`, then try again")
			}
			if !yes {
				question, err := moveDensQuestion(ctx, hub, args[0], to)
				if err != nil {
					return err
				}
				if err := confirm(cmd, false, question); err != nil {
					return err
				}
			}
			n, err := hub.MoveLinkDens(ctx, args[0], model.MoveDensRequest{To: to, Local: local})
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), model.MoveDensResult{Dens: n})
			}
			where := "They are local dens now."
			if to != "" {
				where = "They belong to link " + to + " now."
			}
			say(cmd.OutOrStdout(), "Moved the dens of lost link %s: %d. %s\n", args[0], n, where)
			return nil
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "the link that gets the dens (an id of `knoll link ls`)")
	cmd.Flags().BoolVar(&local, "local", false, "make the dens local: no team sees them")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	cmd.MarkFlagsOneRequired("to", "local")
	cmd.MarkFlagsMutuallyExclusive("to", "local")
	return cmd
}

// moveDensQuestion tells who can use the dens after the move. The server checks the move again.
func moveDensQuestion(ctx context.Context, hub *apiclient.Client, id, to string) (string, error) {
	lost, err := hub.LostLinks(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(lost, func(l model.LostLink) bool { return l.ID == id })
	if i < 0 {
		return "", fmt.Errorf("no lost link %q. Run `knoll link ls` to see the lost links", id)
	}
	text := densOfLink(lost[i].Dens, "lost link "+id)
	if to == "" {
		text += "The move makes them local dens. "
	} else {
		links, err := hub.Links(ctx)
		if err != nil {
			return "", err
		}
		i := slices.IndexFunc(links, func(l model.NodeLink) bool { return l.ID == to })
		if i < 0 {
			return "", fmt.Errorf("no link %q. Run `knoll link ls` to see the links", to)
		}
		text += fmt.Sprintf("After the move, the members of team %s on %s can use them, with all files and recordings in them. All dens must be stopped. ",
			label(dash(links[i].TeamName)), visible(links[i].RelayURL))
	}
	return text + "Knoll detaches the team secrets and removes the entrances that team members made, but secret values in files and in environment variables stay in the dens. Move the dens?", nil
}

// serverDecidesHTTP explains a refusal of http by the running server to a user who allowed it for this command.
// Only that refusal names the flag.
func serverDecidesHTTP(err error, insecure bool) error {
	if !(insecure || insecureEnv()) || !strings.Contains(err.Error(), "--insecure-relay") {
		return err
	}
	return fmt.Errorf("%w. The running `knoll serve` uses its own setting, not the flag of this command. Start it with --insecure-relay or KNOLL_INSECURE_RELAY=1", err)
}

// removeLinkQuestion warns about the dens that a remove of link id deletes. counted are their ids, nil when they
// are not known. hub is nil when no server runs.
func removeLinkQuestion(ctx context.Context, hub *apiclient.Client, id string) (question string, counted []string, err error) {
	var links []model.NodeLink
	home, err := homePath()
	if err != nil {
		return "", nil, err
	}
	if hub != nil {
		links, err = hub.Links(ctx)
	} else {
		links, err = server.ReadLinks(home)
	}
	if err != nil {
		return "", nil, err
	}
	i := slices.IndexFunc(links, func(l model.NodeLink) bool { return l.ID == id })
	if i < 0 {
		lost, err := lostLinks(ctx, hub, home)
		if err != nil {
			return "", nil, err
		}
		if i := slices.IndexFunc(lost, func(l model.LostLink) bool { return l.ID == id }); i >= 0 {
			them := pronoun(lost[i].Dens)
			return densOfLink(lost[i].Dens, "lost link "+id) + deletesDens(them, them) +
				"To keep " + them + ", use `knoll link move-dens`. Delete " + them + "?", lost[i].DenIDs, nil
		}
		return "", nil, fmt.Errorf("no link %q. Run `knoll link ls` to see the links", id)
	}
	l := links[i]
	dens := densUnknown
	if hub != nil {
		ids := linkDens(ctx, hub, []model.NodeLink{l})
		dens, counted = countDens(ids, id), ids[id]
	} else if ids, err := server.LinkDens(ctx, home, id); err == nil {
		dens, counted = len(ids), ids
	}
	warning := densOfLink(dens, visible(fmt.Sprintf("link %s (team %s on %s)", id, label(dash(l.TeamName)), l.RelayURL)))
	switch dens {
	case densUnknown:
		warning += deletesDens("all dens of the link", "them")
	case 0:
	case 1:
		warning += deletesDens("it", "it")
	default:
		warning += deletesDens("them", "them")
	}
	return warning + "To change only the relay URL, use `knoll link set-url`. Remove the link?", counted, nil
}

// linkDens lists the ids of the dens of these links on this node, by link id. No entry: not known, for example
// because the runner is off. The hub sends a request to a relay only for a node ref <profile>:<team>:<node>
// (hub.ParseRef). So the dens of a node id with ":" are not known, and only the local node answers for each other id.
func linkDens(ctx context.Context, hub *apiclient.Client, links []model.NodeLink) map[string][]string {
	nodes := map[string][]model.Den{} // nil: not known
	ids := map[string][]string{}
	for _, l := range links {
		dens, ok := nodes[l.NodeID]
		if !ok && !strings.Contains(l.NodeID, ":") {
			if list, err := hub.Dens(ctx, l.NodeID); err == nil {
				dens = emptyIfNil(list)
			}
			nodes[l.NodeID] = dens
		}
		if dens == nil {
			continue
		}
		ids[l.ID] = []string{}
		for _, d := range dens {
			if d.Labels[backend.LabelLink] == l.ID {
				ids[l.ID] = append(ids[l.ID], d.ID)
			}
		}
	}
	return ids
}

// densUnknown is the count of the dens of a link when Knoll cannot count them.
const densUnknown = -1

// countDens is the number of dens of a link in the result of linkDens.
func countDens(dens map[string][]string, link string) int {
	ids, ok := dens[link]
	if !ok {
		return densUnknown
	}
	return len(ids)
}

// densOfLink tells how many dens the link with this description has.
func densOfLink(dens int, link string) string {
	switch dens {
	case densUnknown:
		return "The number of dens of " + link + " is not known. "
	case 0:
		return "There are no dens of " + link + " on this machine. "
	case 1:
		return "There is 1 den of " + link + " on this machine. "
	}
	return fmt.Sprintf("There are %d dens of %s on this machine. ", dens, link)
}

// deletesDens warns that the command deletes dens. them is the pronoun for these dens.
func deletesDens(dens, them string) string {
	return "This command DELETES " + dens + ", with all files in " + them + ". You cannot undo this. "
}
