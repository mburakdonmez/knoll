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
	l, err := c.NodeList(ctx)
	if err != nil {
		return nil, err
	}
	return chooseNode(ctx, cmd, c, l, !cli.json && inputTTY(cmd))
}

// chooseNode is createNode in the list l. ask allows the question.
func chooseNode(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, l model.NodeList, ask bool) (*model.NodeSummary, error) {
	n, can, err := c.CreateNodeIn(ctx, l, cli.node)
	if err == nil || len(can) < 2 || !ask {
		return n, err
	}
	return pickNode(ctx, cmd, can)
}

// pickNode asks for one of nodes on stderr and reads its number.
func pickNode(ctx context.Context, cmd *cobra.Command, nodes []model.NodeSummary) (*model.NodeSummary, error) {
	lines := make([]string, 0, len(nodes))
	for _, n := range nodes {
		lines = append(lines, model.Quoted(n.Name, maxLabel)+"  "+nodeWhere(n)) // a name must not look like the place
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
	sayln(w, "Create the den on which node?")
	for i, l := range lines {
		say(w, "  %d) %s\n", i+1, l)
	}
	say(w, "Node [1-%d]: ", len(lines))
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
	return where + " · " + ready + " · " + model.Word(apiclient.NodeRef(&n), maxRef)
}

// nodePrepareLine is the exact command that prepares the image of kind on
// engine of n, with source when it is set.
func nodePrepareLine(n *model.NodeSummary, kind model.DenKind, engine, source string) string {
	line := "knoll image prepare " + model.CommandArg(string(kind), "<kind>")
	if engine != "" && engine != n.DefaultEngine {
		line += " --runtime " + model.CommandArg(engine, "<runtime>")
	}
	line += " --node " + model.CommandArg(apiclient.NodeRef(n), "<ref>")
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
	say(&b, "the %s image is not ready on runtime %s of node %s. Prepare it, then create again:\n", kind, engine, n.Name)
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
		say(&b, "  %-24s %s\n", release+":", nodePrepareLine(n, kind, engine, model.ImageSourceRelease))
	} else if img.ReleaseDetail != "" {
		say(&b, "  Download is not available: %s\n", img.ReleaseDetail)
	}
	say(&b, "  %-24s %s\n", build+":", nodePrepareLine(n, kind, engine, model.ImageSourceBuild))
	say(&b, "Or add --prepare --source release|build to this command")
	if n.Allowed != nil && !slices.Contains(n.Allowed, model.ActionManage) {
		say(&b, "\nYou may not prepare images on this node: ask a team manager")
	}
	return ownLines{&apiclient.Error{Status: 409, Code: model.ErrConflict, Message: b.String()}}
}
