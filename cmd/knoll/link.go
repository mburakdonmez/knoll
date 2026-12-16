package main

import (
	"errors"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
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
					return err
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
	add.Flags().BoolVar(&insecure, "insecure-relay", false, "allow an http:// relay URL that is not loopback")

	var yes bool
	rm := &cobra.Command{
		Use:     "rm <link id>",
		Aliases: []string{"remove"},
		Short:   "Remove a link: the node leaves that team and the dens of the link are deleted",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			if err := confirm(cmd, yes, "Remove link "+args[0]+" and delete the dens created through it?"); err != nil {
				return err
			}
			if hub := localHub(ctx); hub != nil {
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
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"removed": args[0]})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed link %s.\n", args[0])
			return nil
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	rm.Flags().BoolVar(&insecure, "insecure-relay", false, "allow an http:// relay URL that is not loopback")
	cmd.AddCommand(ls, add, rm)
	return cmd
}
