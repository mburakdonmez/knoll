package main

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func imageCommand() *cobra.Command {
	imageCmd := &cobra.Command{
		Use:     "image",
		Aliases: []string{"images"},
		Short:   "Prepare and remove the den images (desktop, shell) of a runtime",
		Long: "Dens need the Knoll image of their kind on their runtime. Knoll never downloads or builds it on its own: " +
			"prepare it here, with `knoll node prepare`, or with `knoll den create --prepare`.",
	}
	addClientFlags(imageCmd, true)
	imageCmd.AddCommand(imageLsCmd(), imagePrepareCmd(), imageRmCmd())
	return imageCmd
}

// imageKinds reads the [desktop|shell|all] argument.
func imageKinds(args []string) ([]model.DenKind, error) {
	if len(args) == 0 || args[0] == "all" {
		return []model.DenKind{model.KindDesktop, model.KindShell}, nil
	}
	switch k := model.DenKind(args[0]); k {
	case model.KindDesktop, model.KindShell:
		return []model.DenKind{k}, nil
	}
	return nil, fmt.Errorf("unknown image %q: use desktop, shell or all", args[0])
}

func checkEngine(id string) error {
	if id != "" && id != model.EngineDocker && id != model.EngineBuiltin {
		return fmt.Errorf("unknown runtime %q: use docker or builtin", id)
	}
	return nil
}

// engineOf is the engine a command acts on: the flag, else the default of the node.
func engineOf(n *model.NodeSummary, flag string) string {
	if flag != "" {
		return flag
	}
	return n.DefaultEngine
}

// nodeFlag repeats --node for the commands Knoll prints.
func nodeFlag() string {
	if cli.node == "" {
		return ""
	}
	return " --node " + cli.node
}

func findImage(imgs []model.ImageStatus, kind model.DenKind) *model.ImageStatus {
	for i := range imgs {
		if imgs[i].Kind == kind {
			return &imgs[i]
		}
	}
	return nil
}

// formatBytes is a short size: "850 MB", "1.2 GB".
func formatBytes(n int64) string {
	if n >= 1<<30 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<30)), ".0") + " GB"
	}
	return fmt.Sprintf("%d MB", (n+(1<<19))>>20)
}

func imageLsCmd() *cobra.Command {
	var engine string
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the den images of a runtime (default: the default runtime)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkEngine(engine); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := c.ResolveNode(ctx, cli.node)
			if err != nil {
				return err
			}
			imgs, err := c.ListImages(ctx, apiclient.NodeRef(n), engine)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(imgs))
			}
			printImages(cmd.OutOrStdout(), imgs)
			return nil
		},
	}
	cmd.Flags().StringVar(&engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	return cmd
}

func printImages(out io.Writer, imgs []model.ImageStatus) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tRUNTIME\tSTATUS\tSIZE\tSOURCES\tUSED BY")
	release := ""
	for _, img := range imgs {
		status := img.Status
		if status == model.ImageOutdated {
			status = "outdated (update available)"
		}
		if img.Progress != nil {
			status += " (" + progressText(img.Progress) + ")"
		}
		size := "-"
		switch {
		case img.SizeBytes > 0:
			size = formatBytes(img.SizeBytes)
		case img.DownloadBytes > 0:
			size = formatBytes(img.DownloadBytes) + " download"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", img.Kind, img.Engine, status, size,
			dash(strings.Join(img.AvailableSources, ",")), dash(strings.Join(img.UsedBy, ",")))
		if img.ReleaseDetail != "" {
			release = img.ReleaseDetail
		}
	}
	_ = tw.Flush()
	if release != "" {
		fmt.Fprintf(out, "\nrelease: %s\n", release)
	}
	for _, img := range imgs {
		if img.Error != "" {
			fmt.Fprintf(out, "%s: %s\n", img.Kind, img.Error)
		}
	}
}

func imagePrepareCmd() *cobra.Command {
	var (
		engine, source string
		yes, noWait    bool
		waitTimeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "prepare [desktop|shell|all]",
		Short: "Download (or build) the den images of a runtime, with progress",
		Long: "Prepare queues the jobs that get the images (download then load, or build) and follows them. " +
			"An outdated image gets the version of this Knoll. Ctrl-C stops the follow; the jobs go on.",
		Example: `  knoll image prepare                       # desktop and shell on the default runtime
  knoll image prepare desktop --runtime builtin
  knoll image prepare shell --source build`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{string(model.KindDesktop), string(model.KindShell), "all"},
		RunE: func(cmd *cobra.Command, args []string) error {
			kinds, err := imageKinds(args)
			if err != nil {
				return err
			}
			if err := checkEngine(engine); err != nil {
				return err
			}
			if err := checkSource(source); err != nil {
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
			req := model.PrepareRequest{Images: kinds, Source: source}
			if engine != "" {
				req.Engine = &model.PrepareEngine{ID: engine}
			}
			line := "knoll image prepare"
			if len(args) > 0 {
				line += " " + args[0]
			}
			if engine != "" {
				line += " --runtime " + engine
			}
			jobs, err := queuePrepare(ctx, cmd, c, n, req, yes, line+nodeFlag())
			if err != nil {
				return err
			}
			done := fmt.Sprintf("Images %s on runtime %s of node %s: ready.", strings.TrimPrefix(kindNames(kinds), "images "), target, n.Name)
			if len(jobs) == 0 {
				return printNothingToDo(cmd, done)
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
				fmt.Fprintln(cmd.OutOrStdout(), done)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	f.StringVar(&source, "source", "", "release (download the signed image of this Knoll release) or build (build it on the node); default: the image_source setting")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask before a download")
	f.BoolVar(&noWait, "no-wait", false, "queue the jobs, print their ids and return")
	f.DurationVar(&waitTimeout, "wait-timeout", time.Hour, "how long to follow the jobs")
	return cmd
}

func checkSource(source string) error {
	if source != "" && source != model.ImageSourceRelease && source != model.ImageSourceBuild {
		return fmt.Errorf("unknown source %q: use release or build", source)
	}
	return nil
}

func imageRmCmd() *cobra.Command {
	var (
		engine string
		yes    bool
	)
	cmd := &cobra.Command{
		Use:       "rm [desktop|shell|all]",
		Aliases:   []string{"remove"},
		Short:     "Remove den images from a runtime to free disk (images in use stay)",
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: []string{string(model.KindDesktop), string(model.KindShell), "all"},
		RunE: func(cmd *cobra.Command, args []string) error {
			kinds, err := imageKinds(args)
			if err != nil {
				return err
			}
			if err := checkEngine(engine); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := c.ResolveNode(ctx, cli.node)
			if err != nil {
				return err
			}
			imgs, err := c.ListImages(ctx, apiclient.NodeRef(n), engine)
			if err != nil {
				return err
			}
			var remove []model.DenKind
			for _, kind := range kinds {
				img := findImage(imgs, kind)
				why := ""
				switch {
				case img == nil || img.Status == model.ImageMissing:
					why = "not on this runtime"
				case img.JobID != "":
					why = fmt.Sprintf("job %s prepares it: cancel it first with knoll job cancel %s%s", img.JobID, img.JobID, nodeFlag())
				case len(img.UsedBy) > 0:
					why = "used by " + strings.Join(img.UsedBy, ", ")
				case !slices.Contains(img.Actions, model.ImageActionRemove):
					why = "it is " + img.Status
				}
				if why == "" {
					remove = append(remove, kind)
				} else if len(kinds) == 1 {
					return fmt.Errorf("cannot remove the %s image: %s", kind, why)
				} else if !cli.json {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", kind, why)
				}
			}
			if len(remove) == 0 {
				if cli.json {
					return printJSON(cmd.OutOrStdout(), []model.ImageStatus{})
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing to remove.")
				return nil
			}
			names := make([]string, len(remove))
			for i, k := range remove {
				names[i] = string(k)
			}
			rt := dash(engineOf(n, engine))
			if err := confirm(cmd, yes, fmt.Sprintf("Remove the %s image from runtime %s of node %s?", strings.Join(names, " and "), rt, n.Name)); err != nil {
				return err
			}
			var out []model.ImageStatus
			for _, kind := range remove {
				img, err := c.ImageAction(ctx, apiclient.NodeRef(n), kind, model.ImageActionRequest{Action: model.ImageActionRemove, Engine: engine})
				if err != nil {
					return err
				}
				out = append(out, *img)
				if !cli.json {
					fmt.Fprintf(cmd.OutOrStdout(), "Removed the %s image from runtime %s.\n", kind, img.Engine)
				}
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), out)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}
