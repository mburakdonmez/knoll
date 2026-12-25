package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func nodeFoldersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "folders",
		Short: "Show or change the folders where a node may save recordings and screenshots",
		Long: `Show or change the folders where a node may save recordings and screenshots.
The default folder ($KNOLL_HOME/recordings) is always allowed. To add or
remove a folder, you must manage the node.`,
		Example: `  knoll node folders ls laptop
  knoll node folders add laptop /data/videos
  knoll node folders rm laptop /data/videos`,
	}
	cmd.AddCommand(nodeFoldersLsCmd(), nodeFoldersEditCmd("add"), nodeFoldersEditCmd("rm"))
	return cmd
}

// folderNode resolves a node for the record folder API.
func folderNode(ctx context.Context, ref string) (*apiclient.Client, *model.NodeSummary, error) {
	if err := nodeArg(ref); err != nil {
		return nil, nil, err
	}
	t, err := newTarget(ctx)
	if err != nil {
		return nil, nil, err
	}
	n, err := t.Client.ResolveNode(ctx, ref, apiclient.EffectOther)
	if err != nil {
		return nil, nil, err
	}
	return t.Client, n, nil
}

func printFolders(cmd *cobra.Command, f *model.RecordFolders) error {
	f.Allowed = emptyIfNil(f.Allowed)
	if cli.json {
		return printJSON(cmd.OutOrStdout(), f)
	}
	w := cmd.OutOrStdout()
	say(w, "%s (default)\n", f.Default)
	for _, d := range f.Allowed {
		sayln(w, d)
	}
	return nil
}

func nodeFoldersLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls <node>",
		Short: "Show the folders where a node may save recordings and screenshots",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, err := folderNode(ctx, args[0])
			if err != nil {
				return err
			}
			f, err := c.RecordFolders(ctx, apiclient.NodeRef(n))
			if err != nil {
				return err
			}
			return printFolders(cmd, f)
		},
	}
}

func nodeFoldersEditCmd(verb string) *cobra.Command {
	short := "Allow a node to save recordings and screenshots in a folder on its host"
	if verb == "rm" {
		short = "Remove a folder from the allowed folders of a node"
	}
	return &cobra.Command{
		Use:   verb + " <node> <absolute path>",
		Short: short,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := args[1]
			if !path.IsAbs(dir) {
				return fmt.Errorf("%s is not an absolute path on the node", dir)
			}
			dir = path.Clean(dir)
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, err := folderNode(ctx, args[0])
			if err != nil {
				return err
			}
			f, err := c.RecordFolders(ctx, apiclient.NodeRef(n))
			if err != nil {
				return err
			}
			i := slices.Index(f.Allowed, dir)
			switch {
			case verb == "add" && i >= 0:
				return printFolders(cmd, f)
			case verb == "add":
				f.Allowed = append(f.Allowed, dir)
			case dir == f.Default:
				return errors.New("the default folder is always allowed")
			case i < 0:
				return fmt.Errorf("%s is not an allowed folder of node %s", dir, n.Name)
			default:
				f.Allowed = slices.Delete(f.Allowed, i, i+1)
			}
			if f, err = c.SetRecordFolders(ctx, apiclient.NodeRef(n), *f); err != nil {
				return err
			}
			return printFolders(cmd, f)
		},
	}
}
