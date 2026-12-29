package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// fsAsRoot is the --root flag of the fs commands and of `den cp`.
var fsAsRoot bool

const rootFlagHelp = "act as root, not as the den user (needs manage on the den)"

func init() {
	rootCmd.AddCommand(fsCommand())
}

func fsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "fs",
		Aliases: []string{"files"},
		Short:   "List, copy, move and remove files in dens",
		Long: "Work with the files of a den. Write a den path as <den>:<path>. A relative path is under /home/knoll. " +
			"The commands act as the den user. Add --root to act as root.",
	}
	addClientFlags(cmd, true)
	cmd.AddCommand(fsLsCmd(), fsStatCmd(), fsMkdirCmd(), fsMvCmd(), denCpCmd(), fsRmCmd(), fsChmodCmd(), fsDuCmd())
	for _, sub := range cmd.Commands() {
		if sub.Flags().Lookup("root") == nil {
			sub.Flags().BoolVar(&fsAsRoot, "root", false, rootFlagHelp)
			withRootHint(sub)
		}
		withRuntimeHint(sub)
	}
	return cmd
}

// withRootHint tells the user about --root after a file system permission error.
func withRootHint(cmd *cobra.Command) {
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		err := run(cmd, args)
		if apiclient.IsPermission(err) && !fsAsRoot {
			return withHint(err, "Run again with --root to act as root (needs manage on the den)")
		}
		return err
	}
}

// denFS is a resolved den of a file command.
type denFS struct {
	node, id, name string
}

func findDenFS(ctx context.Context, c *apiclient.Client, ref string, eff apiclient.Effect) (denFS, error) {
	n, b, err := target(ctx, c, ref, eff)
	if err != nil {
		return denFS{}, err
	}
	return denFS{node: apiclient.NodeRef(n), id: b.ID, name: b.Name}, nil
}

func (b denFS) label(p string) string { return b.name + ":" + p }

// denHome is where relative den paths point (image contract).
const denHome = "/home/knoll"

// cpEndpoint is one side of `den cp`.
type cpEndpoint struct {
	den  string // empty for a local path
	path string
}

var denRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)

// parseCpArg reads "den:/path" as a den path and everything else as a local path.
func parseCpArg(s string) (cpEndpoint, error) {
	ref, p, ok := strings.Cut(s, ":")
	if !ok || !denRefPattern.MatchString(ref) {
		return cpEndpoint{path: s}, nil
	}
	if runtime.GOOS == "windows" && len(ref) == 1 {
		return cpEndpoint{path: s}, nil // drive letter
	}
	if p == "" {
		p = denHome + "/"
	} else if !strings.HasPrefix(p, "/") {
		p = denHome + "/" + p
	}
	return cpEndpoint{den: ref, path: p}, nil
}

// parseFsArg reads "den:path", or a bare den name for /home/knoll.
func parseFsArg(s string) (cpEndpoint, error) {
	e, err := parseCpArg(s)
	if err != nil {
		return e, err
	}
	if e.den != "" {
		return e, nil
	}
	if denRefPattern.MatchString(s) {
		return cpEndpoint{den: s, path: denHome}, nil
	}
	return cpEndpoint{}, fmt.Errorf("%q is not a den path: write <den>:<path>", s)
}

// fsTarget parses a den path argument, resolves the den and cleans the path.
func fsTarget(ctx context.Context, c *apiclient.Client, arg string, eff apiclient.Effect) (denFS, string, error) {
	e, err := parseFsArg(arg)
	if err != nil {
		return denFS{}, "", err
	}
	b, err := findDenFS(ctx, c, e.den, eff)
	return b, path.Clean(e.path), err
}

// entryName is the name of an entry with / for a folder and the target of a link when long.
func entryName(e model.FileEntry, long bool) string {
	switch {
	case e.Type == model.FileTypeDir:
		return e.Name + "/"
	case e.Type == model.FileTypeLink && long:
		return e.Name + " -> " + e.LinkTarget
	}
	return e.Name
}

// modeString is the mode as ls shows it, for example "drwxr-xr-x".
func modeString(e model.FileEntry) string {
	m, _ := strconv.ParseUint(e.Mode, 8, 32)
	kind := "-"
	switch e.Type {
	case model.FileTypeDir:
		kind = "d"
	case model.FileTypeLink:
		kind = "l"
	case model.FileTypeOther:
		kind = "?"
	}
	return kind + os.FileMode(m & 0o777).String()[1:]
}

func ownerOf(e model.FileEntry) string {
	if e.User != "" {
		return e.User
	}
	return strconv.Itoa(e.UID)
}

// humanSize is a size like du -h: "512 B", "4.0 KB", "1.2 GB" (1024 based).
func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v := float64(n)
	for _, unit := range []string{"KB", "MB", "GB", "TB"} {
		v /= 1024
		if v < 1024 || unit == "TB" {
			return fmt.Sprintf("%.1f %s", v, unit)
		}
	}
	return ""
}

func fsLsCmd() *cobra.Command {
	var all, long bool
	cmd := &cobra.Command{
		Use:     "ls <den>[:<path>]",
		Aliases: []string{"list"},
		Short:   "List a folder of a den (default /home/knoll)",
		Example: `  knoll fs ls dev
  knoll fs ls -la dev:/etc`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			b, p, err := fsTarget(ctx, c, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			list, err := c.ListFiles(ctx, b.node, b.id, p, all, fsAsRoot)
			if apiclient.IsBadRequest(err) {
				// Not a folder: show the one entry, like ls does for a file.
				if st, serr := c.StatFile(ctx, b.node, b.id, p, fsAsRoot); serr == nil && st.Type != model.FileTypeDir {
					list, err = &model.FileList{Path: path.Dir(p), Entries: []model.FileEntry{st.FileEntry}}, nil
				}
			}
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				list.Entries = emptyIfNil(list.Entries)
				return printJSON(out, list)
			}
			if !long {
				for _, e := range list.Entries {
					sayln(out, entryName(e, false))
				}
				return nil
			}
			tw := newTable(out)
			tw.row("MODE\tOWNER\tSIZE\tMODIFIED\tNAME")
			for _, e := range list.Entries {
				tw.row("%s\t%s\t%d\t%s\t%s", modeString(e), ownerOf(e), e.Size, e.MTime.Local().Format("2006-01-02 15:04"), entryName(e, true))
			}
			return tw.flush()
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "also show names that start with a dot")
	cmd.Flags().BoolVarP(&long, "long", "l", false, "show mode, owner, size and modification time")
	return cmd
}

func fsStatCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stat <den>:<path>",
		Short: "Show the type, size, mode, owner and time of a path (a link shows as a link)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			b, p, err := fsTarget(ctx, c, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			st, err := c.StatFile(ctx, b.node, b.id, p, fsAsRoot)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if cli.json {
				return printJSON(out, st)
			}
			tw := paddedTable(out, 1)
			tw.row("Path:\t%s", b.label(st.Path))
			tw.row("Type:\t%s", st.Type)
			tw.row("Size:\t%d (%s)", st.Size, humanSize(st.Size))
			tw.row("Mode:\t%s (%s)", st.Mode, modeString(st.FileEntry))
			tw.row("Owner:\t%s (%d:%d)", ownerOf(st.FileEntry), st.UID, st.GID)
			tw.row("Modified:\t%s", st.MTime.Local().Format(time.RFC3339))
			if st.Type == model.FileTypeLink {
				tw.row("Target:\t%s (%s)", st.LinkTarget, dash(st.LinkType))
			}
			return tw.flush()
		},
	}
}

func fsMkdirCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mkdir <den>:<path>...",
		Short: "Make folders, with their missing parent folders",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			for _, arg := range args {
				b, p, err := fsTarget(ctx, c, arg, apiclient.EffectOther)
				if err != nil {
					return err
				}
				st, err := c.Mkdir(ctx, b.node, b.id, p, fsAsRoot)
				if err != nil {
					return err
				}
				if !cli.json {
					say(cmd.OutOrStdout(), "Made %s\n", b.label(st.Path))
				}
			}
			return nil
		},
	}
}

// denDest is the destination path in a den: a path that ends in / or
// is an existing folder gets name inside it. An empty name (standard input)
// cannot go into a folder.
func denDest(ctx context.Context, c *apiclient.Client, b denFS, p, name string) (string, error) {
	into := strings.HasSuffix(p, "/")
	p = path.Clean(p)
	if !into {
		st, err := c.StatFile(ctx, b.node, b.id, p, fsAsRoot)
		switch {
		case err == nil:
			into = st.Type == model.FileTypeDir || (st.Type == model.FileTypeLink && st.LinkType == model.FileTypeDir)
		case !apiclient.IsNotFound(err):
			return "", err
		}
	}
	if !into {
		return p, nil
	}
	if name == "" {
		return "", errors.New("give a file name in the den when copying from stdin")
	}
	return path.Join(p, name), nil
}

func fsMvCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:     "mv <den>:<from> <den>:<to>",
		Aliases: []string{"move", "rename"},
		Short:   "Move or rename a file or folder in one den",
		Long: "Move or rename a file or folder in one den. When <to> is an existing folder or ends in /, the source keeps its name inside it. " +
			"An existing <to> is an error unless you add -f.",
		Example: `  knoll fs mv dev:notes.txt dev:old-notes.txt
  knoll fs mv dev:/tmp/build dev:project/`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			src, err := parseFsArg(args[0])
			if err != nil {
				return err
			}
			dst, err := parseFsArg(args[1])
			if err != nil {
				return err
			}
			if src.den != dst.den {
				return errors.New("mv works in one den: use cp, then rm")
			}
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			b, err := findDenFS(ctx, c, src.den, apiclient.EffectDestroy)
			if err != nil {
				return err
			}
			from := path.Clean(src.path)
			to, err := denDest(ctx, c, b, dst.path, path.Base(from))
			if err != nil {
				return err
			}
			st, err := c.MovePath(ctx, b.node, b.id, model.MoveRequest{From: from, To: to, Overwrite: force}, fsAsRoot)
			if apiclient.IsExists(err) {
				return withHint(err, "Add -f to replace it")
			}
			if err != nil {
				return err
			}
			if !cli.json {
				say(cmd.OutOrStdout(), "Moved %s to %s\n", b.label(from), b.label(st.Path))
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "replace an existing destination (a folder with all its content)")
	return cmd
}

func fsRmCmd() *cobra.Command {
	var recursive, force bool
	cmd := &cobra.Command{
		Use:     "rm <den>:<path>...",
		Aliases: []string{"remove", "delete"},
		Short:   "Remove files and folders (this cannot be undone)",
		Long:    "Remove files and folders in dens. A folder with content needs -r. With -f, a missing path is not an error.",
		Example: `  knoll fs rm dev:notes.txt
  knoll fs rm -r dev:/tmp/build`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			for _, arg := range args {
				b, p, err := fsTarget(ctx, c, arg, apiclient.EffectDestroy)
				if err != nil {
					return err
				}
				err = c.DeletePaths(ctx, b.node, b.id, model.DeleteRequest{Paths: []string{p}, Recursive: recursive}, fsAsRoot)
				switch {
				case force && apiclient.IsNotFound(err):
					continue
				case apiclient.IsNotEmpty(err):
					return withHint(err, "Add -r to remove the folder with its content")
				case err != nil:
					return err
				}
				if !cli.json {
					say(cmd.OutOrStdout(), "Removed %s\n", b.label(p))
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&recursive, "recursive", "r", false, "remove folders with their content")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not fail on a missing path")
	return cmd
}

func fsChmodCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "chmod <mode> <den>:<path>",
		Short:   "Set the permission bits of a path (octal mode)",
		Example: `  knoll fs chmod 755 dev:run.sh`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if m, err := strconv.ParseUint(args[0], 8, 32); err != nil || m > 0o7777 {
				return fmt.Errorf("mode %q must be octal, for example 644 or 0755", args[0])
			}
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			b, p, err := fsTarget(ctx, c, args[1], apiclient.EffectOther)
			if err != nil {
				return err
			}
			st, err := c.Chmod(ctx, b.node, b.id, p, args[0], fsAsRoot)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), st)
			}
			say(cmd.OutOrStdout(), "Mode of %s is %s (%s)\n", b.label(st.Path), st.Mode, modeString(st.FileEntry))
			return nil
		},
	}
}

func fsDuCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "du <den>[:<path>]",
		Short: "Show the disk usage of a path (default /home/knoll)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			b, p, err := fsTarget(ctx, c, args[0], apiclient.EffectOther)
			if err != nil {
				return err
			}
			du, err := c.DiskUsage(ctx, b.node, b.id, p, fsAsRoot)
			if err != nil {
				return err
			}
			if cli.json {
				return printJSON(cmd.OutOrStdout(), du)
			}
			say(cmd.OutOrStdout(), "%s\t%s\n", humanSize(du.Bytes), b.label(du.Path))
			if du.Partial {
				sayln(cmd.ErrOrStderr(), "Some folders could not be read: the size is too small. Add --root to read all of them.")
			}
			return nil
		},
	}
}

func denCpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy files and folders into, out of and between dens",
		Long: "Copy a file or a folder between this machine and a den, or between two dens. Write a den path as <den>:<path>. " +
			"A relative path is under /home/knoll. When the destination is an existing folder or ends in /, the copy keeps the source name inside it. " +
			"A folder is copied with its content, modes and symbolic links. In one den, the den copies the files itself. " +
			"Use - for standard input or output (files only).",
		Example: `  knoll den cp ./report.pdf dev:/tmp/
  knoll den cp dev:/home/knoll/out.log .
  knoll den cp ./src dev:project/          # a folder into /home/knoll/project/src
  knoll den cp dev:project ./backup        # a folder back to this machine
  knoll den cp dev:/etc/hosts desk:/tmp/   # den to den
  tar cz src | knoll den cp - dev:src.tgz`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := commandContext(cmd)
			defer cancel()
			src, err := parseCpArg(args[0])
			if err != nil {
				return err
			}
			dst, err := parseCpArg(args[1])
			if err != nil {
				return err
			}
			c, err := newClient(ctx)
			if err != nil {
				return err
			}
			n, msg, err := runCp(ctx, c, src, dst, newInput(ctx, cmd), cmd.OutOrStdout())
			if err != nil {
				return err
			}
			switch {
			case msg == "" || cli.json:
			case n < 0:
				say(cmd.ErrOrStderr(), "Copied to %s\n", msg)
			default:
				say(cmd.ErrOrStderr(), "Copied %d bytes to %s\n", n, msg)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&fsAsRoot, "root", false, rootFlagHelp)
	withRootHint(cmd)
	return cmd
}

// runCp copies src to dst. It returns the byte count (-1 when the den
// copied the files itself) and a destination label ("" for stdout).
func runCp(ctx context.Context, c *apiclient.Client, src, dst cpEndpoint, stdin *signalInput, stdout io.Writer) (int64, string, error) {
	if src.den == "" && dst.den == "" {
		return 0, "", errors.New("one side must be a den path, written <den>:<path>")
	}
	var sb, db denFS
	var err error
	if src.den != "" {
		if sb, err = findDenFS(ctx, c, src.den, apiclient.EffectOther); err != nil {
			return 0, "", err
		}
	}
	if dst.den != "" {
		if db, err = findDenFS(ctx, c, dst.den, apiclient.EffectSend); err != nil {
			return 0, "", err
		}
	}
	if src.den == "" {
		return cpFromLocal(ctx, c, src.path, db, dst.path, stdin)
	}

	from := path.Clean(src.path)
	st, err := c.StatFile(ctx, sb.node, sb.id, from, fsAsRoot)
	if err != nil {
		return 0, "", err
	}
	dir := st.Type == model.FileTypeDir
	name := path.Base(from)

	if dst.den != "" {
		to, err := denDest(ctx, c, db, dst.path, name)
		if err != nil {
			return 0, "", err
		}
		if db == sb {
			if _, err := c.CopyPath(ctx, db.node, db.id, model.MoveRequest{From: from, To: to, Overwrite: !dir}, fsAsRoot); err != nil {
				return 0, "", err
			}
			return -1, db.label(to), nil
		}
		if dir {
			n, err := copyFolderBetween(ctx, c, sb, from, db, to)
			return n, db.label(to), err
		}
		rc, err := c.OpenFile(ctx, sb.node, sb.id, from, fsAsRoot)
		if err != nil {
			return 0, "", err
		}
		defer rc.Close()
		cr := &countingReader{r: rc}
		if err := c.WriteFile(ctx, db.node, db.id, to, cr, -1, fsAsRoot); err != nil {
			return 0, "", err
		}
		return cr.n, db.label(to), nil
	}

	if dir {
		if dst.path == "-" {
			return 0, "", fmt.Errorf("%s is a folder: copy it to a local folder, not to standard output", sb.label(from))
		}
		p := localDest(dst.path, name)
		n, err := downloadFolder(ctx, c, sb, from, p)
		return n, p, err
	}
	rc, err := c.OpenFile(ctx, sb.node, sb.id, from, fsAsRoot)
	if err != nil {
		return 0, "", err
	}
	defer rc.Close()
	if dst.path == "-" {
		n, err := io.Copy(stdout, rc)
		return n, "", err
	}
	p := localDest(dst.path, name)
	n, err := writeFileAtomic(p, rc, 0o644)
	return n, p, err
}

// localDest puts name inside p when p is an existing folder or ends in a separator.
func localDest(p, name string) string {
	if st, err := os.Stat(p); (err == nil && st.IsDir()) || strings.HasSuffix(p, string(os.PathSeparator)) || strings.HasSuffix(p, "/") {
		return filepath.Join(p, name)
	}
	return p
}

// cpFromLocal copies a local file, a local folder or stdin ("-") to a den.
func cpFromLocal(ctx context.Context, c *apiclient.Client, src string, b denFS, dst string, stdin *signalInput) (int64, string, error) {
	if src == "-" {
		to, err := denDest(ctx, c, b, dst, "")
		if err != nil {
			return 0, "", err
		}
		cr := &countingReader{r: stdin}
		if err := c.WriteFile(ctx, b.node, b.id, to, cr, -1, fsAsRoot); err != nil {
			return 0, "", stdin.sendError(err, "the new file")
		}
		return cr.n, b.label(to), nil
	}
	st, err := os.Stat(src)
	if err != nil {
		return 0, "", err
	}
	to, err := denDest(ctx, c, b, dst, filepath.Base(src))
	if err != nil {
		return 0, "", err
	}
	if st.IsDir() {
		n, err := uploadFolder(ctx, c, src, b, to)
		return n, b.label(to), err
	}
	f, err := os.Open(src)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	cr := &countingReader{r: f}
	if err := c.WriteFile(ctx, b.node, b.id, to, cr, st.Size(), fsAsRoot); err != nil {
		return 0, "", err
	}
	return cr.n, b.label(to), nil
}

// uploadFolder streams a tar.gz of the local folder src to the den path to.
func uploadFolder(ctx context.Context, c *apiclient.Client, src string, b denFS, to string) (int64, error) {
	root, err := filepath.EvalSymlinks(src)
	if err != nil {
		return 0, err
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeTarGz(pw, root, path.Base(to))
		pw.CloseWithError(err)
		done <- err
	}()
	cr := &countingReader{r: pr}
	err = c.PutArchive(ctx, b.node, b.id, path.Dir(to), cr, fsAsRoot)
	_ = pr.Close() // ends the writer when the upload stopped early
	if werr := <-done; werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		return cr.n, werr
	}
	return cr.n, err
}

// writeTarGz writes the folder root as a tar.gz whose top folder is top.
// Regular files, folders and symbolic links go in; other types are skipped.
func writeTarGz(w io.Writer, root, top string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
			link = filepath.ToSlash(link)
		case info.IsDir(), info.Mode().IsRegular():
		default:
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = top
		if rel != "." {
			hdr.Name += "/" + filepath.ToSlash(rel)
		}
		if info.IsDir() {
			hdr.Name += "/"
		}
		// Local owners mean nothing in the den.
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// downloadFolder gets the den folder from as a tar.gz and unpacks it into the local folder target.
func downloadFolder(ctx context.Context, c *apiclient.Client, b denFS, from, target string) (int64, error) {
	rc, _, err := c.OpenArchive(ctx, b.node, b.id, []string{from}, model.ArchiveTarGz, fsAsRoot)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	cr := &countingReader{r: rc}
	err = extractTarGz(cr, target)
	return cr.n, err
}

// copyFolderBetween pipes the archive of a folder of one den into another
// den. When the destination name differs, the top folder is renamed.
func copyFolderBetween(ctx context.Context, c *apiclient.Client, sb denFS, from string, db denFS, to string) (int64, error) {
	rc, _, err := c.OpenArchive(ctx, sb.node, sb.id, []string{from}, model.ArchiveTarGz, fsAsRoot)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	var body io.Reader = rc
	if top := path.Base(to); top != path.Base(from) {
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(renameTop(rc, pw, top)) }()
		defer pr.Close()
		body = pr
	}
	cr := &countingReader{r: body}
	err = c.PutArchive(ctx, db.node, db.id, path.Dir(to), cr, fsAsRoot)
	return cr.n, err
}

// renameTop copies a tar.gz and replaces the top folder of each member with top.
func renameTop(r io.Reader, w io.Writer, top string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if i := strings.IndexByte(name, '/'); i >= 0 {
			hdr.Name = top + name[i:]
		} else {
			hdr.Name = top
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// archiveMember returns the path of a member below the top folder of the
// archive ("" for the top folder). Absolute names and ".." are refused.
func archiveMember(name string) (string, error) {
	if strings.HasPrefix(name, "/") || path.IsAbs(name) || filepath.VolumeName(filepath.FromSlash(name)) != "" {
		return "", fmt.Errorf("unsafe archive member %q: absolute path", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("unsafe archive member %q: it goes up with ..", name)
		}
	}
	clean := path.Clean(name)
	if i := strings.IndexByte(clean, '/'); i >= 0 {
		return clean[i+1:], nil
	}
	return "", nil
}

// checkLinkTarget refuses a link at rel (below the target folder) whose
// target is absolute or goes above the target folder.
func checkLinkTarget(rel, linkname string) error {
	if linkname == "" || strings.HasPrefix(linkname, "/") || filepath.IsAbs(linkname) || filepath.VolumeName(filepath.FromSlash(linkname)) != "" {
		return fmt.Errorf("unsafe link %s -> %q: the target is outside the folder", rel, linkname)
	}
	depth := strings.Count(rel, "/")
	leading := true
	for _, part := range strings.Split(linkname, "/") {
		switch part {
		case "", ".":
		case "..":
			depth--
			if !leading || depth < 0 {
				return fmt.Errorf("unsafe link %s -> %q: the target is outside the folder", rel, linkname)
			}
		default:
			leading = false
			depth++
		}
	}
	return nil
}

// noLinkParents refuses a member whose parent folders under target include a link,
// so an archive cannot write through a link it made.
func noLinkParents(target, dest string) error {
	rel, err := filepath.Rel(target, filepath.Dir(dest))
	if err != nil || rel == "." {
		return err
	}
	cur := target
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe archive member %s: it goes through the link %s", dest, cur)
		}
	}
	return nil
}

// removeNonDir removes a file or link at p so a member can take its place.
func removeNonDir(p string) error {
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a folder", p)
	}
	return os.Remove(p)
}

// extractTarGz unpacks a folder archive into target: the top folder of the
// archive becomes target. Files, folders and symbolic links keep their modes.
func extractTarGz(r io.Reader, target string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("read archive: %w", err)
	}
	tr := tar.NewReader(zr)
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	type dirMeta struct {
		path  string
		mode  os.FileMode
		mtime time.Time
	}
	var dirs []dirMeta
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		rel, err := archiveMember(hdr.Name)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, filepath.FromSlash(rel))
		if r, err := filepath.Rel(target, dest); err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe archive member %q", hdr.Name)
		}
		if err := noLinkParents(target, dest); err != nil {
			return err
		}
		mode := os.FileMode(hdr.Mode) & os.ModePerm
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, dirMeta{dest, mode, hdr.ModTime})
		case tar.TypeReg:
			if rel == "" {
				return fmt.Errorf("archive member %q is not in a folder", hdr.Name)
			}
			if err := writeMember(dest, tr, mode, hdr.ModTime); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if rel == "" {
				return fmt.Errorf("archive member %q is not in a folder", hdr.Name)
			}
			if err := checkLinkTarget(rel, hdr.Linkname); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if err := removeNonDir(dest); err != nil {
				return err
			}
			if err := os.Symlink(filepath.FromSlash(hdr.Linkname), dest); err != nil {
				return err
			}
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := os.Chmod(d.path, d.mode); err != nil {
			return err
		}
		_ = os.Chtimes(d.path, d.mtime, d.mtime)
	}
	return nil
}

// writeMember writes one regular file of an archive.
func writeMember(dest string, r io.Reader, mode os.FileMode, mtime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	if err := removeNonDir(dest); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(dest, mode)
	}
	if err != nil {
		return err
	}
	_ = os.Chtimes(dest, mtime, mtime)
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// writeFileAtomic writes r next to p with mode and renames it into place, so a failed copy leaves no partial file.
func writeFileAtomic(p string, r io.Reader, mode os.FileMode) (int64, error) {
	dir := filepath.Dir(p)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(p)+".knoll-*")
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return 0, err
	}
	return n, nil
}
