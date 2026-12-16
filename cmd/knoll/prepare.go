package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func nodePrepareCmd() *cobra.Command {
	var (
		engine, images, source string
		cpus, disk             int
		memory                 string
		makeDefault, yes       bool
		noWait                 bool
		waitTimeout            time.Duration
	)
	cmd := &cobra.Command{
		Use:   "prepare",
		Short: "Set up a runtime and its den images, with progress",
		Long: "Prepare queues the jobs that install and start the runtime when needed and get the den images (desktop, shell) on it, " +
			"then follows them. Knoll never downloads or builds images on its own. Ctrl-C stops the follow; the jobs go on.",
		Example: `  knoll node prepare                         # the default runtime and both images
  knoll node prepare --runtime builtin --default --cpus 4 --memory 8g
  knoll node prepare --images shell --source build`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkEngine(engine); err != nil {
				return err
			}
			if err := checkSource(source); err != nil {
				return err
			}
			kinds, err := parseImageList(images)
			if err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, n, err := clientAndNode(ctx)
			if err != nil {
				return err
			}
			target := engineOf(n, engine)
			if target == "" {
				return fmt.Errorf("node %s has no default runtime: give --runtime docker or --runtime builtin", n.Name)
			}
			res, err := engineResources(target, cpus, memory, disk)
			if err != nil {
				return err
			}
			req := model.PrepareRequest{Images: kinds, Source: source}
			if engine != "" || res != nil || makeDefault {
				req.Engine = &model.PrepareEngine{ID: target, Resources: res, MakeDefault: makeDefault || n.DefaultEngine == ""}
			}
			line := prepareLine(engine, images, cmd.Flags().Changed("images"), cpus, memory, disk, makeDefault)
			jobs, err := queuePrepare(ctx, cmd, c, n, req, yes, line)
			if err != nil {
				return err
			}
			if len(jobs) == 0 {
				return printNothingToDo(cmd, fmt.Sprintf("Node %s is prepared: nothing to do.", n.Name))
			}
			if noWait {
				return printQueued(cmd, jobs)
			}
			jobs, detached, err := followJobs(ctx, cmd, c, n, jobs, waitTimeout)
			if detached || err != nil {
				return err
			}
			if err := finishJobs(cmd, jobs); err != nil {
				return err
			}
			if !cli.json {
				fmt.Fprintf(cmd.OutOrStdout(), "Node %s is prepared: runtime %s, %s.\n", n.Name, target, kindNames(kinds))
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	f.StringVar(&images, "images", "desktop,shell", "den images to get, comma-separated; empty for none")
	f.StringVar(&source, "source", "", "release (download the signed images of this Knoll release) or build (build them on the node); default: the image_source setting")
	f.BoolVar(&makeDefault, "default", false, "make the runtime the default (a node without a default always gets one)")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask before a download")
	f.IntVar(&cpus, "cpus", 0, "builtin on macOS: CPUs of the VM (default: the current size, else 4)")
	f.StringVar(&memory, "memory", "", "builtin on macOS: VM memory in MiB or with a unit: 2048, 4g")
	f.IntVar(&disk, "disk", 0, "builtin on macOS: VM disk size in GB")
	f.BoolVar(&noWait, "no-wait", false, "queue the jobs, print their ids and return")
	f.DurationVar(&waitTimeout, "wait-timeout", time.Hour, "how long to follow the jobs")
	return cmd
}

// askDownload asks before a release download on a terminal; without one it does not ask. Tests replace it.
var askDownload = func(cmd *cobra.Command, question string) error {
	if !inputIsTerminal(cmd) {
		return nil
	}
	return confirm(cmd, false, question)
}

// queuePrepare checks the release, asks before a download (yes skips it) and
// queues the jobs. line is the command to repeat with --source build.
func queuePrepare(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, req model.PrepareRequest, yes bool, line string) ([]model.Job, error) {
	node := apiclient.NodeRef(n)
	engine := n.DefaultEngine
	if req.Engine != nil {
		engine = req.Engine.ID
	}
	source := req.Source
	if source == "" {
		source = model.ImageSourceRelease
		if info, err := c.NodeInfo(ctx, node); err == nil && info.ImageSource != "" {
			source = info.ImageSource
		}
	}
	buildLine := line + " --source build"
	if source == model.ImageSourceRelease && len(req.Images) > 0 {
		var imgs []model.ImageStatus
		if e := n.Engine(engine); e != nil && e.Ready {
			var err error
			if imgs, err = c.ListImages(ctx, node, engine); err != nil {
				return nil, err
			}
		}
		if why, missing := releaseMissing(imgs, req.Images); missing {
			return nil, fmt.Errorf("release images are not available: %s\nBuild them on the node instead: %s", why, buildLine)
		}
		if need := downloads(imgs, req.Images); !yes && len(need) > 0 {
			q := fmt.Sprintf("Download %s to runtime %s of node %s?", strings.Join(need, " and "), engine, n.Name)
			if err := askDownload(cmd, q); err != nil {
				return nil, err
			}
		}
	}
	res, err := c.Prepare(ctx, node, req)
	if err != nil {
		if source == model.ImageSourceRelease && (apiclient.IsBadRequest(err) || apiclient.IsConflict(err)) && strings.Contains(err.Error(), "release") {
			return nil, fmt.Errorf("%w\nBuild them on the node instead: %s", err, buildLine)
		}
		return nil, err
	}
	return res.Jobs, nil
}

// downloads names the images of kinds a release prepare downloads, with their sizes when known.
func downloads(imgs []model.ImageStatus, kinds []model.DenKind) []string {
	var out []string
	for _, k := range kinds {
		img := findImage(imgs, k)
		switch {
		case img == nil:
			out = append(out, "the "+string(k)+" image")
		case img.Status == model.ImageReady || apiclient.ImageBusy(img.Status):
		case img.DownloadBytes > 0:
			out = append(out, fmt.Sprintf("the %s image (%s)", k, formatBytes(img.DownloadBytes)))
		default:
			out = append(out, "the "+string(k)+" image")
		}
	}
	return out
}

// releaseMissing reports whether an image of kinds that is not ready cannot come from the release, and why.
func releaseMissing(imgs []model.ImageStatus, kinds []model.DenKind) (string, bool) {
	for _, k := range kinds {
		img := findImage(imgs, k)
		if img == nil || img.Status == model.ImageReady || apiclient.ImageBusy(img.Status) {
			continue
		}
		if !slices.Contains(img.AvailableSources, model.ImageSourceRelease) {
			why := img.ReleaseDetail
			if why == "" {
				why = "this release has no images"
			}
			return why, true
		}
	}
	return "", false
}

func printNothingToDo(cmd *cobra.Command, msg string) error {
	if cli.json {
		return printJSON(cmd.OutOrStdout(), []model.Job{})
	}
	fmt.Fprintln(cmd.OutOrStdout(), msg)
	return nil
}

func kindNames(kinds []model.DenKind) string {
	if len(kinds) == 0 {
		return "no images"
	}
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	return "images " + strings.Join(names, ", ")
}

// parseImageList reads --images: "desktop,shell", "" or "none".
func parseImageList(s string) ([]model.DenKind, error) {
	out := []model.DenKind{}
	for _, p := range splitList(s) {
		k := model.DenKind(p)
		switch {
		case p == "none":
		case k != model.KindDesktop && k != model.KindShell:
			return nil, fmt.Errorf("--images %q: use desktop, shell or both, comma-separated", s)
		case !slices.Contains(out, k):
			out = append(out, k)
		}
	}
	return out, nil
}

// prepareLine repeats a `knoll node prepare` command with the flags the user gave.
func prepareLine(engine, images string, imagesSet bool, cpus int, memory string, disk int, makeDefault bool) string {
	line := "knoll node prepare" + nodeFlag()
	if engine != "" {
		line += " --runtime " + engine
	}
	if imagesSet {
		if images == "" {
			images = `""`
		}
		line += " --images " + images
	}
	if cpus > 0 {
		line += " --cpus " + strconv.Itoa(cpus)
	}
	if memory != "" {
		line += " --memory " + memory
	}
	if disk > 0 {
		line += " --disk " + strconv.Itoa(disk)
	}
	if makeDefault {
		line += " --default"
	}
	return line
}
