package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// inputTTY reports whether a command may ask a question; tests replace it.
var inputTTY = inputIsTerminal

// createNode is the node of `den create`: --node, else the only node that
// can create, else a choice on a terminal.
func createNode(ctx context.Context, cmd *cobra.Command, c *apiclient.Client) (*model.NodeSummary, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	return chooseNode(ctx, cmd, nodes, !cli.json && inputTTY(cmd))
}

// chooseNode is createNode on a node list; ask allows the question.
func chooseNode(ctx context.Context, cmd *cobra.Command, nodes []model.NodeSummary, ask bool) (*model.NodeSummary, error) {
	n, err := apiclient.SelectCreateNode(nodes, cli.node)
	if err == nil || cli.node != "" || !ask {
		return n, err
	}
	can := apiclient.CreateNodes(nodes)
	if len(can) < 2 {
		return nil, err
	}
	return pickNode(ctx, cmd, can)
}

// pickNode asks for one of nodes on stderr and reads its number.
func pickNode(ctx context.Context, cmd *cobra.Command, nodes []model.NodeSummary) (*model.NodeSummary, error) {
	lines := make([]string, 0, len(nodes))
	for _, n := range nodes {
		lines = append(lines, label(n.Name)+"  "+nodeWhere(n))
	}
	i, err := pickLine(ctx, cmd, lines)
	if err != nil {
		return nil, err
	}
	return &nodes[i], nil
}

// pickLine shows the node choices (terminal-safe lines) on stderr and returns the index of the chosen one.
func pickLine(ctx context.Context, cmd *cobra.Command, lines []string) (int, error) {
	w := cmd.ErrOrStderr()
	fmt.Fprintln(w, "Create the den on which node?")
	for i, l := range lines {
		fmt.Fprintf(w, "  %d) %s\n", i+1, l)
	}
	fmt.Fprintf(w, "Node [1-%d]: ", len(lines))
	line, err := readLineContext(ctx, cmd)
	if err != nil {
		return 0, err
	}
	i, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || i < 1 || i > len(lines) {
		return 0, fmt.Errorf("%q is not a node number from 1 to %d", strings.TrimSpace(line), len(lines))
	}
	return i - 1, nil
}

// maxRef is the longest node ref in a question. A ref has the name of its profile: at most 200 characters.
const maxRef = 300

// nodeWhere is the place of a node in a choice: "this machine" or "team Acme (profile), ref …".
func nodeWhere(n model.NodeSummary) string {
	ready := "not prepared"
	if n.Ready {
		ready = "ready"
	}
	if n.Local {
		return "this machine · " + ready
	}
	where := "team " + dash(label(n.TeamName))
	if n.Profile != "" {
		where += " (" + label(n.Profile) + ")"
	}
	return where + " · " + ready + " · " + word(apiclient.NodeRef(&n), maxRef)
}

// nodePrepareLine is the exact command that prepares the image of kind on
// engine of n, with source when it is set.
func nodePrepareLine(n *model.NodeSummary, kind model.DenKind, engine, source string) string {
	line := "knoll image prepare " + string(kind)
	if engine != "" && engine != n.DefaultEngine {
		line += " --runtime " + engine
	}
	line += " --node " + apiclient.NodeRef(n)
	if source != "" {
		line += " --source " + source
	}
	return line
}

// missingImageError gives the two ways to prepare a missing image, with the
// sizes and times the node knows.
func missingImageError(ctx context.Context, c *apiclient.Client, n *model.NodeSummary, kind model.DenKind, engine string) error {
	var img *model.ImageStatus
	if imgs, err := c.ListImages(ctx, apiclient.NodeRef(n), engine); err == nil {
		img = findImage(imgs, kind)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the %s image is not ready on runtime %s of node %s. Prepare it, then create again:\n", kind, engine, n.Name)
	release, build := "Download", "Build locally"
	releaseOK := true
	if img != nil {
		if img.DownloadBytes > 0 {
			release += " (" + formatBytes(img.DownloadBytes) + ")"
		}
		if img.BuildSecs > 0 {
			build += fmt.Sprintf(" (~%d min)", max(1, (img.BuildSecs+30)/60))
		}
		releaseOK = img.AvailableSources == nil || slices.Contains(img.AvailableSources, model.ImageSourceRelease)
	}
	if releaseOK {
		fmt.Fprintf(&b, "  %-24s %s\n", release+":", nodePrepareLine(n, kind, engine, model.ImageSourceRelease))
	} else if img.ReleaseDetail != "" {
		fmt.Fprintf(&b, "  Download is not available: %s\n", img.ReleaseDetail)
	}
	fmt.Fprintf(&b, "  %-24s %s\n", build+":", nodePrepareLine(n, kind, engine, model.ImageSourceBuild))
	fmt.Fprintf(&b, "Or add --prepare --source release|build to this command")
	if n.Allowed != nil && !slices.Contains(n.Allowed, model.ActionManage) {
		fmt.Fprintf(&b, "\nYou may not prepare images on this node: ask a team manager")
	}
	return &apiclient.Error{Status: 409, Code: model.ErrConflict, Message: b.String()}
}
