package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// progressReader counts the bytes read and reports them to report.
type progressReader struct {
	r      io.Reader
	n      int64
	total  int64
	report func(done, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	if p.report != nil && (n > 0 || errors.Is(err, io.EOF)) {
		total := p.total
		if errors.Is(err, io.EOF) && total <= 0 {
			total = p.n
		}
		p.report(p.n, total)
	}
	return n, err
}

func denExportCmd() *cobra.Command {
	var (
		out  string
		live bool
		yes  bool
	)
	cmd := &cobra.Command{
		Use:   "export <den>",
		Short: "Write a den to an archive file: its files inside and outside /home/knoll and its settings",
		Long: `Write a den to one archive file (` + model.DenArchiveExt + `): the files outside /home/knoll, the
files of /home/knoll with their owners, modes and links, and the settings (kind, resources, display,
environment, labels and port settings). Secrets, forwards, entrances and routes are not in it.
A running den stops for a short time while Knoll copies it, and starts again, unless --live copies
it while it runs. A den with Delete when stopped is always copied while it runs.
Make a den from the file with: knoll den import FILE`,
		Example: `  knoll den export dev
  knoll den export dev -o /backups/dev.den.tar.zst
  knoll den export dev --live -o - | ssh other-host knoll den import -`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, b, err := c.FindDen(ctx, cli.node, args[0])
			if err != nil {
				return err
			}
			path := out
			if path == "" {
				path = b.Name + model.DenArchiveExt
			}
			if path != "-" {
				if _, err := os.Stat(path); err == nil {
					return fmt.Errorf("%s exists: remove it or choose another file with -o", path)
				}
			}
			stops := b.State == model.StateRunning && !live && !b.DeleteOnStop
			if stops {
				if err := confirm(cmd, yes, fmt.Sprintf("%s stops while Knoll copies it, then starts again. Continue?", b.Name)); err != nil {
					return err
				}
			}
			errOut := cmd.ErrOrStderr()
			if !cli.json {
				fmt.Fprintf(errOut, "Copying den %s on node %s...\n", b.Name, n.Name)
			}
			rc, _, err := c.ExportDen(ctx, apiclient.NodeRef(n), b.ID, live)
			if err != nil {
				return err
			}
			defer rc.Close()
			pr := &progressReader{r: rc}
			if !cli.json {
				pr.report = downloadProgress(errOut)
			}
			if path == "-" {
				if _, err := io.Copy(cmd.OutOrStdout(), pr); err != nil {
					return fmt.Errorf("export %s: %w", b.Name, err)
				}
				return nil
			}
			// The archive holds /home/knoll and the environment of the den: only its owner reads it.
			if _, err := writeFileAtomic(path, pr, 0o600); err != nil {
				return fmt.Errorf("export %s: %w", b.Name, err)
			}
			abs, _ := filepath.Abs(path)
			if cli.json {
				return printJSON(cmd.OutOrStdout(), map[string]any{"den": b.ID, "name": b.Name, "file": abs, "bytes": pr.n})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote den %s to %s (%.1f MB). Make a den from it: knoll den import %s\n",
				b.Name, abs, float64(pr.n)/1e6, path)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&out, "output", "o", "", "archive file; - writes to stdout (default: <name>"+model.DenArchiveExt+" in this folder)")
	f.BoolVar(&live, "live", false, "copy a running den without a stop; files in /home/knoll can change during the copy")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask before the den stops for the copy")
	return cmd
}

func denImportCmd() *cobra.Command {
	var req model.ImportDenRequest
	cmd := &cobra.Command{
		Use:   "import <file>",
		Short: "Make a den from an archive file of knoll den export",
		Long: `Make a den from an archive file of knoll den export, and start it. Knoll checks the SHA-256
of each part of the archive and refuses an archive of an unknown format version. The den keeps the
name of the archive; when a den has that name, it is <name>-copy. The isolation of the den is the
default of the runtime, or runsc when the archive has runsc: runc never comes from an archive.
Use - to read the archive from stdin.`,
		Example: `  knoll den import dev.den.tar.zst
  knoll den import dev.den.tar.zst --node linux-box --name dev-2 --runtime builtin`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkEngine(req.Engine); err != nil {
				return err
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			var in io.Reader = cmd.InOrStdin()
			var size int64
			if args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil {
					return err
				}
				in, size = f, st.Size()
			}
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, err := createNode(ctx, cmd, c)
			if err != nil {
				return err
			}
			pr := &progressReader{r: in, total: size}
			if !cli.json {
				fmt.Fprintf(cmd.ErrOrStderr(), "Importing %s into node %s...\n", args[0], n.Name)
				pr.report = downloadProgress(cmd.ErrOrStderr())
			}
			b, err := c.ImportDen(ctx, apiclient.NodeRef(n), pr, size, req)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), b)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Den %s (%s) on node %s is %s: runtime %s, isolation %s. It has no forwards, entrances, routes or secrets.\n",
				b.Name, b.ID, n.Name, b.State, b.Engine, b.Isolation)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&req.Name, "name", "", "name of the den (default: the name in the archive, or <name>-copy when it is taken)")
	f.StringVar(&req.Engine, "runtime", "", "docker or builtin (default: the default runtime of the node)")
	return cmd
}
