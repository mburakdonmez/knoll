package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/recording"
)

// recordFlags are the flags of `knoll den record`.
type recordFlags struct {
	local, remote string
	name          string
	fps           int
	format        string
	scale         float64
	maxDuration   time.Duration
	maxSize       string
}

// options checks the encoder flags.
func (f *recordFlags) options() (model.RecordOptions, error) {
	o := model.RecordOptions{Format: f.format, FPS: f.fps, Scale: f.scale, MaxDurationSec: int64(f.maxDuration / time.Second)}
	switch {
	case o.Format != model.RecordFormatMP4 && o.Format != model.RecordFormatWebM:
		return o, fmt.Errorf("--format %q: use mp4 or webm", f.format)
	case o.FPS < 1 || o.FPS > model.RecordFPSMax:
		return o, fmt.Errorf("--fps %d: use 1-%d", f.fps, model.RecordFPSMax)
	case o.Scale < model.RecordScaleMin || o.Scale > 1:
		return o, fmt.Errorf("--scale %g: use %g-1", f.scale, model.RecordScaleMin)
	case f.maxDuration < 0 || f.maxDuration > 0 && f.maxDuration < time.Second:
		return o, fmt.Errorf("--max-duration %s: use 1s or more", f.maxDuration)
	}
	var err error
	if o.MaxBytes, err = parseSize(f.maxSize); err != nil {
		return o, err
	}
	return o, nil
}

var sizePattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*([kmgt]?)(?:i?b)?$`)

// parseSize reads "500MB", "1.5g" or "800k" (1024-based). A bare number is bytes.
func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	m := sizePattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("--max-size %q: use bytes or a unit, for example 500MB or 2GB", s)
	}
	v, _ := strconv.ParseFloat(m[1], 64)
	v *= map[string]float64{"": 1, "k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40}[m[2]]
	if v < 1 {
		return 0, fmt.Errorf("--max-size %q is less than 1 byte", s)
	}
	return int64(v), nil
}

// localFile turns --local into an absolute file path on this machine. A
// folder (one that exists, or a path that ends in a separator) gets the name.
func localFile(arg, name, den, format string) (string, error) {
	p := arg
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("find home directory: %w", err)
		}
		p = filepath.Join(home, rest)
	}
	folder := strings.HasSuffix(arg, "/") || strings.HasSuffix(arg, string(filepath.Separator))
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(abs); err == nil && fi.IsDir() {
		folder = true
	}
	if !folder {
		return abs, nil
	}
	base, err := recording.FileName(name, den, time.Now())
	if err != nil {
		return "", fmt.Errorf("--name: %w", err)
	}
	return filepath.Join(abs, base+"."+format), nil
}

// formatSize is a short size: "820 B", "14 KB", "850 MB", "1.2 GB".
func formatSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%d KB", (n+(1<<9))>>10)
	}
	return formatBytes(n)
}

func formatSeconds(sec float64) string {
	return (time.Duration(sec * float64(time.Second))).Round(time.Second).String()
}

// folderError adds the allowed folders of the node to a 403 of a node folder.
func folderError(ctx context.Context, c *apiclient.Client, n *model.NodeSummary, dir string, err error) error {
	if !apiclient.IsForbidden(err) || dir == "" {
		return err
	}
	f, ferr := c.RecordFolders(ctx, apiclient.NodeRef(n))
	if ferr != nil {
		return withHint(err, "Use a folder inside the record folders of node %s", n.Name)
	}
	return withHint(err, "Node %s writes only into %s (and their subfolders). A manager of the node can allow more folders",
		n.Name, strings.Join(append([]string{f.Default}, f.Allowed...), ", "))
}

func denRecordCmd() *cobra.Command {
	var f recordFlags
	cmd := &cobra.Command{
		Use:   "record <den>",
		Short: "Record the screen of a desktop den (default: on the node)",
		Long: `Record the screen of a desktop den. No audio: the desktop has no audio source.

Without --local or --remote the node writes the file into its default folder.
The recording goes on after this command ends: stop it with "knoll den record stop".
--local writes the file on this machine. With a running local Knoll it goes on
in the background; else this command writes it until Ctrl-C or a limit.`,
		Example: `  knoll den record dev
  knoll den record dev --remote /data/videos --name demo-{date} --max-duration 10m
  knoll den record dev --local ~/Movies/ --format webm --fps 10 --scale 0.5
  knoll den record ls dev`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fl := cmd.Flags()
			if fl.Changed("local") && fl.Changed("remote") {
				return errors.New("use --local or --remote, not both")
			}
			if fl.Changed("local") && f.local == "" {
				return errors.New("--local needs a file or folder on this machine")
			}
			if fl.Changed("remote") && f.remote == "" {
				return errors.New("--remote needs a folder on the node (omit it for the default folder)")
			}
			opts, err := f.options()
			if err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, err := newTarget(ctx)
			if err != nil {
				return err
			}
			n, b, err := target(ctx, t.Client, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			if f.local == "" {
				return recordOnNode(ctx, cmd, t.Client, n, b, f, opts)
			}
			file, err := localFile(f.local, f.name, b.Name, opts.Format)
			if err != nil {
				return err
			}
			if t.LocalHub(ctx) {
				return recordWithLocalHub(ctx, cmd, t.Client, n, b, file, opts)
			}
			return recordStream(ctx, cmd, t.Client, n, b, file, opts)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.local, "local", "", "write the file on this machine: a file, or a folder for the default name")
	fl.StringVar(&f.remote, "remote", "", "folder on the node (default: the node's recordings folder of the den)")
	fl.StringVar(&f.name, "name", "", "file name without extension; may use {den}, {date}, {time} (default {den}-{date}-{time})")
	fl.IntVar(&f.fps, "fps", model.RecordFPSDefault, "frames per second, 1-30")
	fl.StringVar(&f.format, "format", model.RecordFormatMP4, "mp4 (H.264) or webm (VP9)")
	fl.Float64Var(&f.scale, "scale", 1, "picture scale, 0.25-1")
	fl.DurationVar(&f.maxDuration, "max-duration", 0, "stop after this time, for example 10m (default: no limit)")
	fl.StringVar(&f.maxSize, "max-size", "", "stop at this file size, for example 500MB (default: no limit)")
	cmd.AddCommand(recordLsCmd(), recordStopCmd(), recordRmCmd(), recordDownloadCmd())
	for _, sub := range cmd.Commands() {
		withRuntimeHint(sub)
	}
	return cmd
}

func recordOnNode(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, f recordFlags, opts model.RecordOptions) error {
	rec, err := c.StartRecording(ctx, apiclient.NodeRef(n), b.ID, model.RecordingRequest{RecordOptions: opts, Dir: f.remote, Name: f.name})
	if err != nil {
		return folderError(ctx, c, n, f.remote, err)
	}
	if cli.json {
		return printJSON(cmd.OutOrStdout(), rec)
	}
	say(cmd.OutOrStdout(), "Recording %s on node %s: %s\nStop it: knoll den record stop%s %s %s\n",
		rec.ID, n.Name, rec.Path, nodeFlag(), model.CommandArg(b.Name, b.ID), model.CommandArg(rec.ID, "<recording id>"))
	return nil
}

func recordWithLocalHub(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, file string, opts model.RecordOptions) error {
	rec, err := c.StartLocalRecording(ctx, model.LocalRecordingRequest{RecordOptions: opts, Node: apiclient.NodeRef(n), Den: b.ID, Path: file})
	if err != nil {
		return err
	}
	if cli.json {
		return printJSON(cmd.OutOrStdout(), rec)
	}
	say(cmd.OutOrStdout(), "Recording %s on this machine: %s\nThe local Knoll writes it until you stop it: knoll den record stop%s %s %s\n",
		rec.ID, rec.Path, nodeFlag(), model.CommandArg(b.Name, b.ID), model.CommandArg(rec.ID, "<recording id>"))
	return nil
}

// stopGrace bounds how long a stopped stream may take to end with EOF.
const stopGrace = 30 * time.Second

// recordStream writes the record stream of a den into file until Ctrl-C,
// a limit, or the end of the den. A stop asks the node to finish the
// encoder, so the file gets the last frames and ends after a whole box.
func recordStream(ctx context.Context, cmd *cobra.Command, c *apiclient.Client, n *model.NodeSummary, b *model.Den, file string, opts model.RecordOptions) error {
	node := apiclient.NodeRef(n)
	sid, err := streamID()
	if err != nil {
		return err
	}
	// The request outlives Ctrl-C: it ends with EOF after StopStream, or with cut.
	reqCtx, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	var (
		stopOnce sync.Once
		reason   atomic.Value
	)
	stop := func(why string) {
		stopOnce.Do(func() {
			reason.Store(why)
			go func() {
				sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGrace)
				defer cancel()
				if err := c.StopStream(sctx, node, b.ID, sid); err != nil {
					cut()
					return
				}
				time.AfterFunc(stopGrace, cut)
			}()
		})
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		var limit <-chan time.Time
		if opts.MaxDurationSec > 0 {
			t := time.NewTimer(time.Duration(opts.MaxDurationSec) * time.Second)
			defer t.Stop()
			limit = t.C
		}
		select {
		case <-ctx.Done():
			stop(model.StopUser)
		case <-limit:
			stop(model.StopMaxDuration)
		case <-done:
		}
	}()

	r, err := c.RecordStream(reqCtx, node, b.ID, opts, sid)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer r.Close()
	f, err := createRecordingFile(file)
	if err != nil {
		return err
	}
	w := recording.NewWriter(f, opts.Format == model.RecordFormatMP4)
	if !cli.json {
		say(cmd.ErrOrStderr(), "Recording %s to %s. Press Ctrl-C to stop.\n", b.Name, f.Name())
	}
	start := time.Now()
	err = copyRecording(w, r, opts.MaxBytes, func() { stop(model.StopMaxSize) })
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	why, stopped := reason.Load().(string)
	switch {
	case err == nil && !stopped:
		why = model.StopDenStopped
	case err != nil && stopped && reqCtx.Err() != nil:
		err = nil // the stop did not end the stream in time: the file keeps its whole boxes
	}
	if err != nil {
		return fmt.Errorf("recording to %s stopped after %s: %w", f.Name(), formatSize(w.Bytes()), err)
	}
	secs := time.Since(start).Seconds()
	if cli.json {
		return printJSON(cmd.OutOrStdout(), map[string]any{"path": f.Name(), "bytes": w.Bytes(), "duration_sec": secs, "stop_reason": why})
	}
	say(cmd.OutOrStdout(), "Saved %s (%s, %s)\n", f.Name(), formatSize(w.Bytes()), formatSeconds(secs))
	return nil
}

// streamID is a new record stream id: "rec_" and 12 hex digits.
func streamID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return model.RecordingIDPrefix + hex.EncodeToString(b), nil
}

// createRecordingFile makes p and its folder. An existing file is never
// replaced: -1, -2 ... are added.
func createRecordingFile(p string) (*os.File, error) {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ext := filepath.Ext(p)
	f, _, err := recording.CreateUnique(dir, strings.TrimSuffix(filepath.Base(p), ext), strings.TrimPrefix(ext, "."))
	return f, err
}

// copyRecording copies r to w until EOF. It calls full once when w holds
// maxBytes (0: no limit) and goes on reading: the stream ends after the stop.
func copyRecording(w *recording.Writer, r io.Reader, maxBytes int64, full func()) error {
	buf := make([]byte, 64<<10)
	for {
		k, err := r.Read(buf)
		if k > 0 {
			if _, werr := w.Write(buf[:k]); werr != nil {
				return werr
			}
			if maxBytes > 0 && w.Bytes() >= maxBytes {
				full()
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// recordDen resolves the den of a record subcommand.
func recordDen(ctx context.Context, ref string, eff apiclient.Effect) (*apiclient.Target, *model.NodeSummary, *model.Den, error) {
	t, err := newTarget(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	n, b, err := target(ctx, t.Client, ref, eff)
	return t, n, b, err
}

// findLocal returns the local recording id of b, or nil. Local ids are looked up first.
func findLocal(ctx context.Context, t *apiclient.Target, n *model.NodeSummary, b *model.Den, id string) *model.Recording {
	list, err := t.DenLocalRecordings(ctx, n, b)
	if err != nil {
		return nil
	}
	if i := slices.IndexFunc(list, func(r model.Recording) bool { return r.ID == id }); i >= 0 {
		return &list[i]
	}
	return nil
}

func recordLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls <den>",
		Aliases: []string{"list"},
		Short:   "List the recordings of a den: on the node and on this machine",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, n, b, err := recordDen(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			all, err := t.DenLocalRecordings(ctx, n, b)
			if err != nil {
				return err
			}
			onNode, err := t.Client.Recordings(ctx, apiclient.NodeRef(n), b.ID)
			if err != nil {
				return err
			}
			all = append(all, onNode...)
			slices.SortStableFunc(all, func(a, b model.Recording) int { return b.StartedAt.Compare(a.StartedAt) })
			if cli.json {
				return printJSON(cmd.OutOrStdout(), emptyIfNil(all))
			}
			tw := newTable(cmd.OutOrStdout())
			tw.row("ID\tWHERE\tSTATE\tSIZE\tDURATION\tPATH")
			for _, r := range all {
				where := "node"
				if r.Where == model.RecordLocal {
					where = "this machine"
				}
				state := r.State
				if r.Error != "" {
					state += ": " + r.Error
				}
				tw.row("%s\t%s\t%s\t%s\t%s\t%s", r.ID, where, state, formatSize(r.Bytes), formatSeconds(r.DurationSec), r.Path)
			}
			return tw.flush()
		},
	}
}

func recordStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop <den> <recording>",
		Short: "Stop a recording and wait until its file is complete",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, n, b, err := recordDen(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			var rec *model.Recording
			if local := findLocal(ctx, t, n, b, args[1]); local != nil {
				rec, err = t.Client.StopLocalRecording(ctx, local.ID)
			} else {
				rec, err = t.Client.StopRecording(ctx, apiclient.NodeRef(n), b.ID, args[1])
			}
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), rec)
			}
			say(cmd.OutOrStdout(), "Stopped %s: %s (%s, %s)\n", rec.ID, rec.Path, formatSize(rec.Bytes), formatSeconds(rec.DurationSec))
			return nil
		},
	}
}

func recordRmCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "rm <den> <recording>",
		Aliases: []string{"remove", "delete"},
		Short:   "Delete a recording and its files",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, n, b, err := recordDen(ctx, args[0], apiclient.EffectDestroy)
			if err != nil {
				return err
			}
			if err := confirm(cmd, yes, fmt.Sprintf("Delete recording %s and its files?", args[1])); err != nil {
				return err
			}
			if local := findLocal(ctx, t, n, b, args[1]); local != nil {
				err = t.Client.DeleteLocalRecording(ctx, local.ID)
			} else {
				err = t.Client.DeleteRecording(ctx, apiclient.NodeRef(n), b.ID, args[1])
			}
			if apiclient.IsConflict(err) {
				return withHint(err, "Stop it first: knoll den record stop%s %s %s", nodeFlag(), model.CommandArg(b.Name, b.ID), model.CommandArg(args[1], "<recording id>"))
			}
			if err != nil {
				return err
			}
			if !cli.json {
				say(cmd.OutOrStdout(), "Deleted %s\n", args[1])
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func recordDownloadCmd() *cobra.Command {
	var (
		out  string
		part int
	)
	cmd := &cobra.Command{
		Use:   "download <den> <recording>",
		Short: "Copy the file of a recording to this machine",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if part < 1 {
				return fmt.Errorf("--part %d: parts start at 1", part)
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			t, n, b, err := recordDen(ctx, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			var (
				rec *model.Recording
				src io.ReadCloser
			)
			if rec = findLocal(ctx, t, n, b, args[1]); rec == nil {
				if rec, err = t.Client.Recording(ctx, apiclient.NodeRef(n), b.ID, args[1]); err != nil {
					return err
				}
			}
			if part > len(rec.Parts) {
				return fmt.Errorf("recording %s has %d part(s)", rec.ID, len(rec.Parts))
			}
			name := rec.Parts[part-1].Path
			if rec.Where == model.RecordLocal {
				if out == "" {
					return fmt.Errorf("recording %s is on this machine: %s", rec.ID, name)
				}
				src, err = os.Open(name)
			} else {
				src, err = t.Client.RecordingFile(ctx, apiclient.NodeRef(n), b.ID, rec.ID, part)
			}
			if err != nil {
				return err
			}
			defer src.Close()
			if out == "-" {
				_, err := io.Copy(cmd.OutOrStdout(), src)
				return err
			}
			if out == "" {
				out = filepath.Base(filepath.FromSlash(name))
			}
			written, err := writeFileAtomic(out, src, 0o644)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), model.SavedFile{Path: out, Bytes: written})
			}
			say(cmd.OutOrStdout(), "Saved %s (%s)\n", out, formatSize(written))
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "output file, - for standard output (default: the file name of the part)")
	cmd.Flags().IntVar(&part, "part", 1, "part of the recording, from 1 (a node restart starts a new part)")
	return cmd
}
