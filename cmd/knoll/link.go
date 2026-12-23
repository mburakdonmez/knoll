package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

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
		Short:   "List the links of this node",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			var links []model.NodeLink
			var err error
			running := false
			if hub := localHub(ctx); hub != nil {
				links, err = hub.Links(ctx)
				running = true
			} else {
				home, herr := homePath()
				if herr != nil {
					return herr
				}
				links, err = server.ReadLinks(home)
			}
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(links))
			}
			if len(links) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No links. Add one with `knoll link add`.")
				return nil
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tRELAY\tTEAM\tNODE ID\tPROFILE\tSTATUS")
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
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", l.ID, l.RelayURL, dash(l.TeamName), l.NodeID, dash(l.Profile), status)
			}
			return tw.Flush()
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
				req = model.LinkRequest{Profile: p.Name, Team: team}
			}
			var l model.NodeLink
			if hub := localHub(ctx); hub != nil {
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
				defer fmt.Fprintln(cmd.ErrOrStderr(), "Start `knoll serve` to connect this link.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), l)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Linked this node to team %s on %s (link %s).\n", dash(l.TeamName), l.RelayURL, l.ID)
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
					defer fmt.Fprintln(cmd.ErrOrStderr(), "The link is not connected yet. Run `knoll link ls` to see its status.")
				}
			} else {
				home, err := homePath()
				if err != nil {
					return err
				}
				if l, err = server.SetLinkURL(ctx, home, insecure || insecureEnv(), args[0], u); err != nil {
					return err
				}
				defer fmt.Fprintln(cmd.ErrOrStderr(), "Start `knoll serve` to connect this link.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), l)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Link %s uses %s now. It keeps its dens.\n", l.ID, l.RelayURL)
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

To change only the URL of the relay, use "knoll link set-url". It keeps the dens.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			hub := localHub(ctx)
			if !yes {
				question, err := removeLinkQuestion(ctx, hub, args[0])
				if err != nil {
					return err
				}
				if err := confirm(cmd, false, question); err != nil {
					return err
				}
			}
			if hub != nil {
				if err := hub.DeleteLink(ctx, args[0]); err != nil {
					return err
				}
			} else {
				home, err := homePath()
				if err != nil {
					return err
				}
				if err := server.RemoveLink(ctx, home, insecure || insecureEnv(), args[0]); err != nil {
					return err
				}
				defer fmt.Fprintln(cmd.ErrOrStderr(), "The next `knoll serve` deletes the dens of this link.")
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"removed": args[0]})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed link %s.\n", args[0])
			return nil
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	rm.Flags().BoolVar(&insecure, "insecure-relay", false, insecureHelp)
	cmd.AddCommand(ls, add, setURL, rm)
	return cmd
}

// serverDecidesHTTP explains a refusal of http by the running server to a user who allowed it for this command.
// Only that refusal names the flag.
func serverDecidesHTTP(err error, insecure bool) error {
	if !(insecure || insecureEnv()) || !strings.Contains(err.Error(), "--insecure-relay") {
		return err
	}
	return fmt.Errorf("%w. The running `knoll serve` uses its own setting, not the flag of this command. Start it with --insecure-relay or KNOLL_INSECURE_RELAY=1", err)
}

// removeLinkQuestion warns about the dens that a remove of link id deletes. hub is nil when no server runs.
func removeLinkQuestion(ctx context.Context, hub *apiclient.Client, id string) (string, error) {
	var links []model.NodeLink
	home, err := homePath()
	if err != nil {
		return "", err
	}
	if hub != nil {
		links, err = hub.Links(ctx)
	} else {
		links, err = server.ReadLinks(home)
	}
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(links, func(l model.NodeLink) bool { return l.ID == id })
	if i < 0 {
		return "", fmt.Errorf("no link %q. Run `knoll link ls` to see the links", id)
	}
	l := links[i]
	dens := densUnknown
	if hub != nil {
		dens = countDens(linkDens(ctx, hub, []model.NodeLink{l}), id)
	} else if n, err := server.LinkDens(ctx, home, id); err == nil {
		dens = n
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
	return warning + "To change only the relay URL, use `knoll link set-url`. Remove the link?", nil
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
