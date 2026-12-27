package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func nodeCommand() *cobra.Command {
	nodeCmd := &cobra.Command{
		Use:     "node",
		Aliases: []string{"nodes"},
		Short:   "List, prepare, tag, rename and remove the nodes that run dens",
	}
	addClientFlags(nodeCmd, true)
	nodeCmd.AddCommand(nodeLsCmd(), nodePrepareCmd(), nodeUpgradeCmd(), nodeTagCmd(), nodeRenameCmd(), nodeRmCmd(), nodeFoldersCmd(), nodeStatsCmd())
	return nodeCmd
}

func nodeLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the nodes of the local hub or relay",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			nodes, err := c.Nodes(ctx)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				return printJSON(out, emptyIfNil(nodes))
			}
			tw := newTable(out)
			tw.row("REF\tNAME\tTEAM\tVIA\tSTATUS\tVERSION\tPLATFORM\tRUNTIME\tREADY\tTAGS\tDENS")
			for _, n := range nodes {
				status, ready := "offline", "-"
				if n.Online {
					status, ready = "online", "not prepared"
					if n.Ready {
						ready = "yes"
					}
				}
				team := n.TeamName
				if n.Profile != "" {
					team = n.Profile + "/" + dash(team)
				}
				tw.row("%s\t%s\t%s\t%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\t%d/%d",
					apiclient.NodeRef(&n), n.Name, dash(team), n.Via, status, versionCell(n.Version, n.Update), n.OS, n.Arch, dash(n.DefaultEngine), ready,
					dash(strings.Join(n.Tags, ",")), n.Dens.Running, n.Dens.Total)
			}
			return tw.flush()
		},
	}
}

// nodeArg refuses an empty node argument. A lookup takes it as no --node, which can mean the only node.
func nodeArg(ref string) error {
	if strings.TrimSpace(ref) == "" {
		return errors.New("the node argument is empty: give a node ref, id or name (`knoll node ls`)")
	}
	return nil
}

// relayNode resolves a node for a command with effect eff, and the relay client of its team.
func relayNode(cmd *cobra.Command, ref string, eff apiclient.Effect) (*apiclient.Client, *model.NodeSummary, error) {
	if err := nodeArg(ref); err != nil {
		return nil, nil, err
	}
	t, err := newTarget(cmd.Context())
	if err != nil {
		return nil, nil, err
	}
	n, err := t.Client.ResolveNode(cmd.Context(), ref, eff)
	if err != nil {
		return nil, nil, err
	}
	rc, err := t.RelayFor(n)
	return rc, n, err
}

func printNode(cmd *cobra.Command, n *model.NodeSummary) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), n)
	}
	say(cmd.OutOrStdout(), "%s (%s): tags %s\n", n.Name, n.ID, dash(strings.Join(n.Tags, ", ")))
	return nil
}

func nodeTagCmd() *cobra.Command {
	var tf tagFlags
	cmd := &cobra.Command{
		Use:   "tag <node> [tag...]",
		Short: "Show or set the tags of a node in its team; permission rules match node-tag:<tag>",
		Example: `  knoll node tag build-box                 # show the tags
  knoll node tag build-box prod linux      # set exactly these tags
  knoll node tag build-box --add gpu --remove test`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			cmd.SetContext(ctx)
			eff := apiclient.EffectOther
			if _, changes := tf.apply(nil, args[1:]); changes {
				eff = apiclient.EffectSend
			}
			rc, n, err := relayNode(cmd, args[0], eff)
			if err != nil {
				return err
			}
			tags, changed := tf.apply(n.Tags, args[1:])
			if changed {
				if n, err = rc.UpdateNode(ctx, n.ID, model.TagsRequest{Tags: &tags}); err != nil {
					return err
				}
			}
			return printNode(cmd, n)
		},
	}
	tf.register(cmd)
	return cmd
}

func nodeRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <node> <new name>",
		Short: "Rename a node in its team",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			cmd.SetContext(ctx)
			rc, n, err := relayNode(cmd, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			name := args[1]
			if n, err = rc.UpdateNode(ctx, n.ID, model.TagsRequest{Name: &name}); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), n)
			}
			say(cmd.OutOrStdout(), "Node %s is now named %s.\n", n.ID, n.Name)
			return nil
		},
	}
}

func nodeRmCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "rm <node>",
		Short: "Remove a node from its team (its dens stay on the machine)",
		Long: `Remove a node from its team, also when the node is offline. The dens of the node stay on its machine.

To delete them, the owner of the machine runs "knoll link rm <link id>" there. It deletes all dens of the
link. "knoll link ls" on that machine shows the link id.

The own node of a relay host has no link. To delete its dens, use "knoll den rm" on that machine.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			cmd.SetContext(ctx)
			rc, n, err := relayNode(cmd, args[0], apiclient.EffectDestroy)
			if err != nil {
				return err
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Remove node %s from team %s?", n.Name, dash(n.TeamName))); err != nil {
				return err
			}
			if err := rc.RemoveNode(ctx, n.ID); err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]string{"removed": n.ID})
			}
			say(cmd.OutOrStdout(), "Removed node %s (%s) from its team.\n", n.Name, n.ID)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}
