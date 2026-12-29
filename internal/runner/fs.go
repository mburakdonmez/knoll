package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Files go through exec with POSIX sh: gVisor hides sandbox files from the engine, and custom images may lack GNU tools.

const (
	fsExitNotFound   = 10
	fsExitIsDir      = 11
	fsExitPermission = 12
	fsExitExists     = 13
	fsExitNotDir     = 14
	fsExitNotEmpty   = 15
	fsExitNoTool     = 16
)

// Listing chains. fsAuto lets the script pick.
const (
	fsAuto      = ""
	fsChainGNU  = "gnu"
	fsChainStat = "stat"
	fsChainLs   = "ls"
)

const (
	fsQuickTimeout = 2 * time.Minute
	maxListOutput  = 64 << 20
	maxFSStderr    = 64 << 10
)

// fsLib: shared shell functions. fs_gone tells a missing path from one behind
// a folder the user may not enter. As root ($2 = 1) fs_mkdirs gives new folders the owner of their parent.
// docker exec under runc starts with umask 0, so new files would be world-writable.
const fsLib = `umask 022
fs_exists() { [ -e "$1" ] || [ -L "$1" ]; }
fs_dir() { d=${1%/*}; [ -n "$d" ] || d=/; }
fs_gone() {
  a=${1%/*}; [ -n "$a" ] || a=/
  while ! fs_exists "$a"; do a=${a%/*}; [ -n "$a" ] || a=/; done
  echo "$1" >&2
  if [ -d "$a" ] && [ ! -x "$a" ]; then exit 12; fi
  exit 10
}
fs_mkdirs() {
  [ -d "$1" ] && return 0
  a=$1; while ! fs_exists "$a"; do a=${a%/*}; [ -n "$a" ] || a=/; done
  [ -d "$a" ] || { echo "$a" >&2; exit 14; }
  o=; [ "$2" = 1 ] && o=$(stat -c %u:%g "$a" 2>/dev/null)
  mkdir -p "$1" || exit 1
  if [ -n "$o" ]; then q=$1; while [ "$q" != "$a" ] && [ "$q" != / ]; do chown "$o" "$q"; q=${q%/*}; [ -n "$q" ] || q=/; done; fi
}
`

// fsListScript lists folder $1 (op list), or describes path $1 without
// following a link (op stat) or following it (op follow). $3 forces a chain.
// Output: /etc/passwd, NUL, the chain name and a newline, then the chain data:
//   - gnu: per entry "<type><link type> <size> <octal mode> <uid> <gid> <mtime>" NUL name NUL link target NUL
//   - stat, ls, op list: per entry name NUL; then NUL, then the stat or ls -ldn lines
//   - stat, ls, other ops: name NUL type (d f l o) NUL link target NUL link type NUL; then NUL and the lines
const fsListScript = fsLib + `p=$1; op=$2; chain=$3
fs_exists "$p" || fs_gone "$p"
if [ "$op" = list ]; then
  [ -d "$p" ] || { echo "$p" >&2; exit 14; }
  { cd "$p" && [ -r . ]; } 2>/dev/null || { echo "$p" >&2; exit 12; }
fi
if [ -z "$chain" ]; then
  if find / -maxdepth 0 -printf '' >/dev/null 2>&1; then chain=gnu
  elif stat -c %f / >/dev/null 2>&1; then chain=stat
  else chain=ls; fi
fi
cat /etc/passwd 2>/dev/null; printf '\0%s\n' "$chain"
L=; [ "$op" = follow ] && L=-L
if [ "$chain" = gnu ]; then
  f='%y%Y %s %m %U %G %T@\0%f\0%l\0'
  if [ "$op" = list ]; then exec find . -mindepth 1 -maxdepth 1 -printf "$f"; fi
  exec find $L "$p" -maxdepth 0 -printf "$f"
fi
export LC_ALL=C
if [ "$op" = list ]; then
  printf '%s\0' ./.[!.]* ./..?* ./*
else
  f=$p
  if [ -L "$f" ] && [ "$op" != follow ]; then
    t=$(readlink "$f" 2>/dev/null && echo .); t=${t%??}
    k=; if [ -d "$f" ]; then k=d; elif [ -f "$f" ]; then k=f; elif [ -e "$f" ]; then k=o; fi
    printf '%s\0l\0%s\0%s\0' "$f" "$t" "$k"
  elif [ -d "$f" ]; then printf '%s\0d\0\0\0' "$f"
  elif [ -f "$f" ]; then printf '%s\0f\0\0\0' "$f"
  else printf '%s\0o\0\0\0' "$f"
  fi
fi
printf '\0'
run() {
  if [ "$op" != list ]; then "$@" "$p"; return; fi
  if printf 'x\0' | xargs -0 true >/dev/null 2>&1; then
    printf '%s\0' ./.[!.]* ./..?* ./* | xargs -0 "$@"
  else "$@" ./.[!.]* ./..?* ./*; fi
}
if [ "$chain" = stat ]; then run stat $L -c '%f %s %u %g %Y %n' 2>/dev/null
else run ls -ldn $L 2>/dev/null; fi
exit 0`

// fsLinksScript describes the links named after folder $1: per link name NUL
// target NUL type (d f o, empty when broken) NUL.
const fsLinksScript = `cd "$1" || exit 1; shift
for f; do
  t=$(readlink "$f" 2>/dev/null && echo .); t=${t%??}
  k=; if [ -d "$f" ]; then k=d; elif [ -f "$f" ]; then k=f; elif [ -e "$f" ]; then k=o; fi
  printf '%s\0%s\0%s\0' "$f" "$t" "$k"
done`

// fsReadScript streams file $1 from byte $2 for $3 bytes ("" to the end).
// cat and dd bs=1M: head and busybox tools write small blocks, which gVisor makes slow.
const fsReadScript = `p=$1; off=$2; n=$3
[ -r "$p" ] || { echo "$p" >&2; exit 12; }
if [ "$off" = 0 ] && [ -z "$n" ]; then exec cat "$p"; fi
if dd if=/dev/null of=/dev/null bs=1 count=0 iflag=skip_bytes,count_bytes 2>/dev/null; then
  if [ -z "$n" ]; then exec dd if="$p" bs=1M iflag=skip_bytes skip="$off" 2>/dev/null; fi
  exec dd if="$p" bs=1M iflag=skip_bytes,count_bytes skip="$off" count="$n" 2>/dev/null
fi
if [ -z "$n" ]; then exec tail -c "+$((off+1))" "$p"; fi
tail -c "+$((off+1))" "$p" | head -c "$n"`

// fsWriteScript makes the parents of $1 and writes stdin to the temp file
// $2 next to it. A link is written through in place ("inplace" on stdout), and the exit code is that of the write.
//
// Each save that worked sets the time of the file with touch, here or in fsCommitScript. This gives gVisor and its host
// one time for the file. Without it, gVisor shows the time of the host when the file leaves its cache, and the next save
// says that the file changed. A touch that fails does not stop the save. After a write that failed, there is no touch.
const fsWriteScript = fsLib + `f=$1; t=$2; root=$3
if [ -d "$f" ]; then echo "$f" >&2; exit 11; fi
fs_dir "$f"; fs_mkdirs "$d" "$root"
if [ -L "$f" ]; then
  echo inplace; cat > "$f" || exit
  touch -c "$f" 2>/dev/null
  exit 0
fi
exec cat > "$t"`

// fsCommitScript puts temp file $2 in place of $1, with the mode (and, as
// root, the owner) of the old file. A new file made as root takes the owner of its folder.
// The touch changes only $2 itself (-h), and makes no empty file when $2 is gone (-c). See fsWriteScript.
const fsCommitScript = fsLib + `f=$1; t=$2; root=$3
touch -h -c "$t" 2>/dev/null
if [ -e "$f" ]; then
  m=$(stat -c %a "$f" 2>/dev/null) && chmod "$m" "$t"
  if [ "$root" = 1 ]; then o=$(stat -c %u:%g "$f" 2>/dev/null) && chown "$o" "$t"; fi
elif [ "$root" = 1 ]; then
  fs_dir "$f"; o=$(stat -c %u:%g "$d" 2>/dev/null) && chown "$o" "$t"
fi
mv -f "$t" "$f" || { rm -f "$t"; exit 1; }`

const fsAbortScript = `rm -f "$1"`

const fsMkdirScript = fsLib + `p=$1
if fs_exists "$p"; then echo "$p" >&2; exit 13; fi
fs_mkdirs "$p" "$2"`

// fsMoveScript moves ($1 = move) or copies ($1 = copy) $2 to $3. An existing
// $3 is replaced only when $4 is 1; it is kept aside until the new one is in place.
const fsMoveScript = fsLib + `op=$1; f=$2; t=$3; ow=$4; root=$5
fs_exists "$f" || fs_gone "$f"
fs_dir "$t"; fs_mkdirs "$d" "$root"
b=
if fs_exists "$t"; then
  [ "$ow" = 1 ] || { echo "$t" >&2; exit 13; }
  b="$t.knoll-old-$$"; mv "$t" "$b" || exit 1
fi
if [ "$op" = move ]; then mv "$f" "$t"; else cp -RPp "$f" "$t"; fi
rc=$?
if [ $rc != 0 ]; then
  [ "$op" = copy ] && rm -rf "$t"
  [ -n "$b" ] && mv "$b" "$t"
  exit 1
fi
[ -z "$b" ] || rm -rf "$b"`

// fsDeleteScript deletes every path after $1 (1: recursive). It checks that
// all of them exist before it deletes any.
const fsDeleteScript = fsLib + `r=$1; shift
for p; do fs_exists "$p" || fs_gone "$p"; done
for p; do
  if [ -d "$p" ] && [ ! -L "$p" ]; then
    if [ "$r" = 1 ]; then rm -rf "$p" || { echo "$p" >&2; exit 1; }
    elif ! rmdir "$p" 2>/dev/null; then
      if [ -n "$(ls -A "$p" 2>/dev/null)" ]; then echo "$p" >&2; exit 15; fi
      rmdir "$p" || { echo "$p" >&2; exit 1; }
    fi
  else rm -f "$p" || { echo "$p" >&2; exit 1; }
  fi
done`

const fsChmodScript = fsLib + `fs_exists "$1" || fs_gone "$1"
chmod "$2" "$1"`

// fsDuScript prints the du exit code and the KiB total of $1.
const fsDuScript = fsLib + `fs_exists "$1" || fs_gone "$1"
out=$(du -sk "$1" 2>/dev/null); rc=$?
printf '%s %s\n' "$rc" "${out%%[!0-9]*}"`

// fsTarScript writes a tar of the names after $1, relative to folder $1. GNU tar
// gets 1 MiB records: its default 10 KiB reads and writes are slow under gVisor.
const fsTarScript = fsLib + `d=$1; shift
command -v tar >/dev/null 2>&1 || { echo tar >&2; exit 16; }
for n; do fs_exists "$d/$n" || fs_gone "$d/${n#./}"; done
cd "$d" || exit 1
if tar --version 2>/dev/null | grep -q GNU; then exec tar -b 2048 -cf - "$@"; fi
exec tar -cf - "$@"`

// fsUntarScript unpacks the tar on stdin into folder $1, made when missing.
const fsUntarScript = fsLib + `command -v tar >/dev/null 2>&1 || { echo tar >&2; exit 16; }
fs_mkdirs "$1" "$2"
cd "$1" || exit 1
exec tar -xf -`

// fsOwnerScript prints "uid gid" of the closest existing folder of $1.
const fsOwnerScript = fsLib + `a=$1; while ! fs_exists "$a"; do a=${a%/*}; [ -n "$a" ] || a=/; done
o=$(stat -c '%u %g' "$a" 2>/dev/null) || o=$(ls -ldn "$a" | { read -r m n u g r; echo "$u $g"; })
echo "$o"`

// fsCall runs file scripts in one container as one user.
type fsCall struct {
	be    backend.Backend
	cid   string
	user  string // exec user; "" is the image user
	who   string // the user, for messages
	root  bool
	chain string // fsAuto, or a chain forced by tests
}

// cleanPath checks and cleans a path from a request.
func cleanPath(p string) (string, error) {
	if p == "" || !path.IsAbs(p) || strings.ContainsRune(p, 0) {
		return "", badRequest("path must be an absolute path (got %q)", p)
	}
	return path.Clean(p), nil
}

// fsFor returns the file call of a running den. As root needs manage on
// the den; the relay checks that (authz.RouteFor).
func (r *Runner) fsFor(ctx context.Context, id string, asRoot bool) (store.Record, *fsCall, error) {
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return rec, nil, err
	}
	r.touch(rec.ID)
	c := &fsCall{be: be, cid: rec.ContainerID, who: "the image user"}
	switch {
	case asRoot:
		c.user, c.who, c.root = "0", "root", true
	case rec.Managed:
		c.user, c.who = knollUser, knollUser
	}
	return rec, c, nil
}

// exec runs script with args. stdout gets the output (nil: discarded).
func (c *fsCall) exec(ctx context.Context, script string, args []string, stdin io.Reader, stdout io.Writer, timeout time.Duration) (int, string, error) {
	stderr := &capped{max: maxFSStderr}
	res, err := c.be.Exec(ctx, c.cid, backend.ExecOptions{
		Cmd:     append([]string{"/bin/sh", "-c", script, "sh"}, args...),
		User:    c.user,
		Stdin:   stdin,
		Stdout:  stdout,
		Stderr:  stderr,
		Timeout: timeout,
	})
	if err != nil {
		return 0, "", err
	}
	if res.TimedOut {
		return 0, "", errorf(model.ErrUnavailable, "the file operation took longer than %s", timeout)
	}
	return res.ExitCode, stderr.buf.String(), nil
}

// fail turns a failed script into an API error. p is the path of the
// operation; the scripts name the path they failed on in the last stderr line.
func (c *fsCall) fail(op, p string, code int, stderr string) error {
	stderr = strings.TrimSpace(strings.ToValidUTF8(stderr, "\uFFFD"))
	lines := strings.Split(stderr, "\n")
	if code >= fsExitNotFound && code <= fsExitNoTool && lines[len(lines)-1] != "" {
		p = lines[len(lines)-1]
		stderr = strings.TrimSpace(strings.Join(lines[:len(lines)-1], "\n"))
	}
	switch code {
	case fsExitNotFound:
		return notFound("no file or folder %s", p)
	case fsExitIsDir:
		return badRequest("%s is a folder", p)
	case fsExitNotDir:
		return badRequest("%s is not a folder", p)
	case fsExitPermission:
		return c.denied(p)
	case fsExitExists:
		return &Error{Code: model.ErrConflict, Message: p + " exists", Detail: model.DetailExists}
	case fsExitNotEmpty:
		return &Error{Code: model.ErrConflict, Message: "folder " + p + " is not empty", Detail: model.DetailNotEmpty}
	case fsExitNoTool:
		return conflict("the den image has no %s program", p)
	}
	switch low := strings.ToLower(stderr); {
	case strings.Contains(low, "permission denied"), strings.Contains(low, "operation not permitted"):
		return c.denied(p)
	case strings.Contains(low, "no such file"):
		return notFound("%s %s: %s", op, p, stderr)
	case strings.Contains(low, "not empty"):
		return &Error{Code: model.ErrConflict, Message: fmt.Sprintf("%s %s: %s", op, p, stderr), Detail: model.DetailNotEmpty}
	case strings.Contains(low, "read-only file system"), strings.Contains(low, "no space left"),
		strings.Contains(low, "not a directory"), strings.Contains(low, "invalid argument"):
		return conflict("%s %s: %s", op, p, stderr)
	}
	if stderr == "" {
		stderr = fmt.Sprintf("exit code %d", code)
	}
	return errorf(model.ErrInternal, "%s %s: %s", op, p, stderr)
}

func (c *fsCall) denied(p string) error {
	return &Error{Code: model.ErrForbidden, Message: fmt.Sprintf("%s: permission denied for %s", p, c.who), Detail: model.DetailPermission}
}

// list lists folder dir, hidden entries included.
func (c *fsCall) list(ctx context.Context, dir string) ([]model.FileEntry, error) {
	var out bytes.Buffer
	lw := &limitWriter{w: &out, n: maxListOutput}
	code, stderr, err := c.exec(ctx, fsListScript, []string{dir, "list", c.chain}, nil, lw, time.Minute)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, c.fail("list", dir, code, stderr)
	}
	if lw.over {
		return nil, conflict("folder %s has too many entries to list", dir)
	}
	entries, chain, err := parseListing(out.Bytes(), true, time.Now())
	if err != nil || chain == fsChainGNU {
		return entries, err
	}
	args := []string{dir}
	for _, e := range entries {
		if e.Type == model.FileTypeLink {
			args = append(args, "./"+e.Name)
		}
	}
	if len(args) == 1 {
		return entries, nil
	}
	out.Reset()
	if code, stderr, err := c.exec(ctx, fsLinksScript, args, nil, &out, time.Minute); err != nil || code != 0 {
		if err == nil {
			err = c.fail("list", dir, code, stderr)
		}
		return nil, err
	}
	parseLinks(out.Bytes(), entries)
	sortEntries(entries)
	return entries, nil
}

// stat describes p: the link itself, or with follow what it points to.
func (c *fsCall) stat(ctx context.Context, p string, follow bool) (model.FileEntry, error) {
	op := "stat"
	if follow {
		op = "follow"
	}
	var out bytes.Buffer
	code, stderr, err := c.exec(ctx, fsListScript, []string{p, op, c.chain}, nil, &out, time.Minute)
	if err != nil {
		return model.FileEntry{}, err
	}
	if code != 0 {
		return model.FileEntry{}, c.fail("stat", p, code, stderr)
	}
	entries, _, err := parseListing(out.Bytes(), false, time.Now())
	if err != nil {
		return model.FileEntry{}, err
	}
	if len(entries) != 1 {
		return model.FileEntry{}, notFound("no file or folder %s", p)
	}
	e := entries[0]
	e.Name = path.Base(p)
	return e, nil
}

// open streams n bytes of file p from byte off (n < 0: to the end). With toEnd the
// script reads to the end, which is faster, and the reader still stops after n bytes.
func (c *fsCall) open(ctx context.Context, p string, off, n int64, toEnd bool) io.ReadCloser {
	args := []string{p, strconv.FormatInt(off, 10), ""}
	if n >= 0 && !toEnd {
		args[2] = strconv.FormatInt(n, 10)
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	go func() {
		code, stderr, err := c.exec(ctx, fsReadScript, args, nil, pw, 0)
		if err == nil && code != 0 {
			err = c.fail("read", p, code, stderr)
		}
		pw.CloseWithError(err)
	}()
	var rc io.ReadCloser = pr
	if n >= 0 {
		rc = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(pr, n), pr}
	}
	return &cancelReadCloser{ReadCloser: rc, cancel: cancel}
}

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	c.cancel()
	return c.ReadCloser.Close()
}

// write writes body to file p through a temp file, so a canceled upload
// leaves the old file. A link is written through in place.
func (c *fsCall) write(ctx context.Context, p string, body io.Reader) error {
	dir, base := path.Split(p)
	tmp := dir + "." + base + ".knoll-" + randomHex(4)
	root := boolArg(c.root)
	src := &errReader{r: body}
	var out bytes.Buffer
	code, stderr, err := c.exec(ctx, fsWriteScript, []string{p, tmp, root}, src, &out, 0)
	inplace := strings.TrimSpace(out.String()) == "inplace"
	if err == nil && src.err != nil {
		err = src.err
	}
	if err == nil && code != 0 {
		err = c.fail("write", p, code, stderr)
	}
	if err != nil {
		if !inplace {
			// The request may be gone: clean up with a context of our own.
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_, _, _ = c.exec(actx, fsAbortScript, []string{tmp}, nil, nil, 30*time.Second)
		}
		return err
	}
	if inplace {
		return nil
	}
	code, stderr, err = c.exec(ctx, fsCommitScript, []string{p, tmp, root}, nil, nil, fsQuickTimeout)
	if err == nil && code != 0 {
		err = c.fail("write", p, code, stderr)
	}
	return err
}

// errReader keeps the first read error other than io.EOF. A failed upload
// reaches the script as a plain end of input, so write checks it.
type errReader struct {
	r   io.Reader
	err error
}

func (e *errReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil && err != io.EOF && e.err == nil {
		e.err = err
	}
	return n, err
}

func (c *fsCall) run(ctx context.Context, op, p, script string, args []string, timeout time.Duration) error {
	code, stderr, err := c.exec(ctx, script, args, nil, nil, timeout)
	if err == nil && code != 0 {
		err = c.fail(op, p, code, stderr)
	}
	return err
}

func (c *fsCall) mkdir(ctx context.Context, p string) error {
	return c.run(ctx, "mkdir", p, fsMkdirScript, []string{p, boolArg(c.root)}, fsQuickTimeout)
}

func (c *fsCall) move(ctx context.Context, op string, req model.MoveRequest) error {
	return c.run(ctx, op, req.From, fsMoveScript, []string{op, req.From, req.To, boolArg(req.Overwrite), boolArg(c.root)}, 0)
}

func (c *fsCall) delete(ctx context.Context, paths []string, recursive bool) error {
	return c.run(ctx, "delete", paths[0], fsDeleteScript, append([]string{boolArg(recursive)}, paths...), 0)
}

func (c *fsCall) chmod(ctx context.Context, p, mode string) error {
	return c.run(ctx, "chmod", p, fsChmodScript, []string{p, mode}, fsQuickTimeout)
}

func (c *fsCall) du(ctx context.Context, p string) (model.DiskUsage, error) {
	var out bytes.Buffer
	code, stderr, err := c.exec(ctx, fsDuScript, []string{p}, nil, &out, 0)
	if err != nil {
		return model.DiskUsage{}, err
	}
	if code != 0 {
		return model.DiskUsage{}, c.fail("du", p, code, stderr)
	}
	rc, kib, _ := strings.Cut(strings.TrimSpace(out.String()), " ")
	n, err := strconv.ParseInt(kib, 10, 64)
	if err != nil {
		if rc != "0" {
			return model.DiskUsage{}, c.denied(p)
		}
		return model.DiskUsage{}, errorf(model.ErrInternal, "du %s: unexpected output %q", p, out.String())
	}
	return model.DiskUsage{Path: p, Bytes: n * 1024, Partial: rc != "0"}, nil
}

// tar writes a tar of names (base names in folder dir) to w. Read errors of
// single files do not stop it: they come back as a message.
func (c *fsCall) tar(ctx context.Context, dir string, names []string, w io.Writer) (warning string, err error) {
	args := []string{dir}
	for _, n := range names {
		args = append(args, "./"+n)
	}
	code, stderr, err := c.exec(ctx, fsTarScript, args, nil, w, 0)
	if err != nil {
		return "", err
	}
	switch code {
	case 0:
		return "", nil
	case 1, 2:
		if s := strings.TrimSpace(stderr); s != "" && !strings.Contains(s, "\n") && strings.HasSuffix(s, dir) {
			return "", c.fail("archive", dir, code, stderr)
		}
		return strings.TrimSpace(stderr), nil
	}
	return "", c.fail("archive", dir, code, stderr)
}

// untar unpacks a tar stream into folder dir.
func (c *fsCall) untar(ctx context.Context, dir string, r io.Reader) error {
	src := &errReader{r: r}
	code, stderr, err := c.exec(ctx, fsUntarScript, []string{dir, boolArg(c.root)}, src, nil, 0)
	if err == nil && src.err != nil {
		err = src.err
	}
	if err == nil && code != 0 {
		err = c.fail("unpack into", dir, code, stderr)
	}
	return err
}

// owner returns the uid and gid of the closest existing folder of p.
func (c *fsCall) owner(ctx context.Context, p string) (int, int, error) {
	var out bytes.Buffer
	code, stderr, err := c.exec(ctx, fsOwnerScript, []string{p}, nil, &out, fsQuickTimeout)
	if err != nil {
		return 0, 0, err
	}
	if code != 0 {
		return 0, 0, c.fail("stat", p, code, stderr)
	}
	f := strings.Fields(out.String())
	if len(f) != 2 {
		return 0, 0, errorf(model.ErrInternal, "owner of %s: unexpected output %q", p, out.String())
	}
	uid, err1 := strconv.Atoi(f[0])
	gid, err2 := strconv.Atoi(f[1])
	if err1 != nil || err2 != nil {
		return 0, 0, errorf(model.ErrInternal, "owner of %s: unexpected output %q", p, out.String())
	}
	return uid, gid, nil
}

func boolArg(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// limitWriter keeps the first n bytes and notes that more came.
type limitWriter struct {
	w    io.Writer
	n    int64
	over bool
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.n {
		l.over = true
		_, err := l.w.Write(p[:l.n])
		l.n = 0
		return len(p), err
	}
	l.n -= int64(len(p))
	return l.w.Write(p)
}

// Runner API of the file browser. Every call takes asRoot: run as root
// instead of the den user.

// ListFiles lists a folder of a running den. Without hidden, names that
// start with a dot are left out.
func (r *Runner) ListFiles(ctx context.Context, id, dir string, hidden, asRoot bool) (model.FileList, error) {
	dir, err := cleanPath(dir)
	if err != nil {
		return model.FileList{}, err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.FileList{}, err
	}
	entries, err := c.list(ctx, dir)
	if err != nil {
		return model.FileList{}, err
	}
	if !hidden {
		entries = slices.DeleteFunc(entries, func(e model.FileEntry) bool { return strings.HasPrefix(e.Name, ".") })
	}
	return model.FileList{Path: dir, Entries: entries}, nil
}

// StatFile describes a path. With follow, a link is described by what it points to.
func (r *Runner) StatFile(ctx context.Context, id, p string, follow, asRoot bool) (model.FileStat, error) {
	p, err := cleanPath(p)
	if err != nil {
		return model.FileStat{}, err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.FileStat{}, err
	}
	e, err := c.stat(ctx, p, follow)
	return model.FileStat{Path: p, FileEntry: e}, err
}

// OpenFile is a regular file of a den, ready to read.
type OpenFile struct {
	model.FileStat
	c *fsCall
}

// Read streams length bytes from off (length < 0: to the end).
func (f *OpenFile) Read(ctx context.Context, off, length int64) io.ReadCloser {
	return f.c.open(ctx, f.Path, off, length, length < 0 || off+length >= f.Size)
}

// Open describes file p (links followed) for a read. A folder is 400.
func (r *Runner) Open(ctx context.Context, id, p string, asRoot bool) (*OpenFile, error) {
	p, err := cleanPath(p)
	if err != nil {
		return nil, err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return nil, err
	}
	e, err := c.stat(ctx, p, true)
	if err != nil {
		return nil, err
	}
	switch e.Type {
	case model.FileTypeDir:
		return nil, badRequest("%s is a folder", p)
	case model.FileTypeFile:
	default:
		return nil, badRequest("%s is not a regular file", p)
	}
	return &OpenFile{FileStat: model.FileStat{Path: p, FileEntry: e}, c: c}, nil
}

// WriteFile writes a file, making missing parent folders. With ifMTime the
// write fails with detail modified when the file has another mtime or is gone.
func (r *Runner) WriteFile(ctx context.Context, id, p string, body io.Reader, ifMTime *time.Time, asRoot bool) error {
	p, err := cleanPath(p)
	if err != nil {
		return err
	}
	if p == "/" {
		return badRequest("path must name a file (got %q)", p)
	}
	rec, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return err
	}
	if ifMTime != nil {
		e, err := c.stat(ctx, p, true)
		if Code(err) == model.ErrNotFound {
			return &Error{Code: model.ErrConflict, Detail: model.DetailModified, Message: fmt.Sprintf("%s is gone from den %s", p, rec.Name)}
		}
		if err != nil {
			return err
		}
		if !e.MTime.Equal(*ifMTime) {
			return &Error{Code: model.ErrConflict, Detail: model.DetailModified,
				Message: fmt.Sprintf("%s changed at %s, after %s", p, e.MTime.Format(time.RFC3339Nano), ifMTime.Format(time.RFC3339Nano))}
		}
	}
	return c.write(ctx, p, body)
}

// Mkdir makes a folder and its missing parents.
func (r *Runner) Mkdir(ctx context.Context, id, p string, asRoot bool) (model.FileStat, error) {
	p, err := cleanPath(p)
	if err != nil {
		return model.FileStat{}, err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.FileStat{}, err
	}
	if err := c.mkdir(ctx, p); err != nil {
		return model.FileStat{}, err
	}
	e, err := c.stat(ctx, p, false)
	return model.FileStat{Path: p, FileEntry: e}, err
}

// MovePath moves (op "move") or copies (op "copy") a file or folder.
func (r *Runner) MovePath(ctx context.Context, id, op string, req model.MoveRequest, asRoot bool) (model.FileStat, error) {
	if op != "move" && op != "copy" {
		return model.FileStat{}, badRequest("unknown operation %q", op)
	}
	from, err := cleanPath(req.From)
	if err != nil {
		return model.FileStat{}, err
	}
	to, err := cleanPath(req.To)
	if err != nil {
		return model.FileStat{}, err
	}
	switch {
	case from == "/" || to == "/":
		return model.FileStat{}, badRequest("cannot %s the root folder", op)
	case from == to && op == "copy":
		return model.FileStat{}, badRequest("cannot copy %s onto itself", from)
	case strings.HasPrefix(to, from+"/"):
		return model.FileStat{}, badRequest("cannot %s %s into itself", op, from)
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.FileStat{}, err
	}
	if from != to {
		req.From, req.To = from, to
		if err := c.move(ctx, op, req); err != nil {
			return model.FileStat{}, err
		}
	}
	e, err := c.stat(ctx, to, false)
	return model.FileStat{Path: to, FileEntry: e}, err
}

// DeletePaths deletes files and folders. Every path must exist; none is
// deleted when one is missing.
func (r *Runner) DeletePaths(ctx context.Context, id string, req model.DeleteRequest, asRoot bool) error {
	if len(req.Paths) == 0 {
		return badRequest("give at least one path")
	}
	paths := make([]string, len(req.Paths))
	for i, p := range req.Paths {
		p, err := cleanPath(p)
		if err != nil {
			return err
		}
		if p == "/" {
			return badRequest("cannot delete the root folder")
		}
		paths[i] = p
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return err
	}
	return c.delete(ctx, paths, req.Recursive)
}

// Chmod sets the permission bits of a path. mode is octal text.
func (r *Runner) Chmod(ctx context.Context, id string, req model.ChmodRequest, asRoot bool) (model.FileStat, error) {
	p, err := cleanPath(req.Path)
	if err != nil {
		return model.FileStat{}, err
	}
	m, err := strconv.ParseUint(strings.TrimSpace(req.Mode), 8, 32)
	if err != nil || m > 0o7777 || strings.TrimSpace(req.Mode) == "" {
		return model.FileStat{}, badRequest("mode must be octal from 0 to 7777 (got %q)", req.Mode)
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.FileStat{}, err
	}
	if err := c.chmod(ctx, p, fmt.Sprintf("%04o", m)); err != nil {
		return model.FileStat{}, err
	}
	e, err := c.stat(ctx, p, false)
	return model.FileStat{Path: p, FileEntry: e}, err
}

// DiskUsage measures a file or folder.
func (r *Runner) DiskUsage(ctx context.Context, id, p string, asRoot bool) (model.DiskUsage, error) {
	p, err := cleanPath(p)
	if err != nil {
		return model.DiskUsage{}, err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return model.DiskUsage{}, err
	}
	return c.du(ctx, p)
}

// ArchiveSource checks the paths of an archive download: all in one folder.
// It returns the folder, the base names and the archive name (no extension).
func ArchiveSource(paths []string) (dir string, names []string, name string, err error) {
	if len(paths) == 0 {
		return "", nil, "", badRequest("give at least one path")
	}
	for i, p := range paths {
		p, err := cleanPath(p)
		if err != nil {
			return "", nil, "", err
		}
		if p == "/" {
			return "", nil, "", badRequest("cannot archive the root folder: pick folders in it")
		}
		d, n := path.Split(p)
		d = path.Clean(d)
		if i == 0 {
			dir = d
		} else if d != dir {
			return "", nil, "", badRequest("all paths must be in one folder (%s is not in %s)", p, dir)
		}
		names = append(names, n)
	}
	name = names[0]
	if len(names) > 1 {
		name = path.Base(dir)
		if dir == "/" {
			name = "root"
		}
	}
	return dir, names, name, nil
}

// Archive writes a tar of paths (all in one folder) to w and returns the
// read errors of single files ("" when none).
func (r *Runner) Archive(ctx context.Context, id string, paths []string, asRoot bool, w io.Writer) (string, error) {
	dir, names, _, err := ArchiveSource(paths)
	if err != nil {
		return "", err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return "", err
	}
	return c.tar(ctx, dir, names, w)
}

// Unpack unpacks a tar into folder dir, made when missing. Members are made
// relative to dir; names that leave it, devices and fifos are dropped. As
// root, the files take the owner of the closest existing folder.
func (r *Runner) Unpack(ctx context.Context, id, dir string, tr *tar.Reader, asRoot bool) error {
	dir, err := cleanPath(dir)
	if err != nil {
		return err
	}
	_, c, err := r.fsFor(ctx, id, asRoot)
	if err != nil {
		return err
	}
	uid, gid := -1, -1
	if asRoot {
		if uid, gid, err = c.owner(ctx, dir); err != nil {
			return err
		}
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(copyTar(tar.NewWriter(pw), tr, uid, gid)) }()
	err = c.untar(ctx, dir, pr)
	pr.CloseWithError(errors.New("unpack ended"))
	return err
}

// copyTar copies tr to tw with safe relative names. uid >= 0 sets the owner.
func copyTar(tw *tar.Writer, tr *tar.Reader, uid, gid int) error {
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return tw.Close()
		}
		if err != nil {
			return badRequest("read the archive: %v", err)
		}
		name, ok := SafeTarName(h.Name)
		if !ok {
			continue
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
		case tar.TypeLink:
			ln, ok := SafeTarName(h.Linkname)
			if !ok {
				continue
			}
			h.Linkname = ln
		default:
			continue
		}
		out := &tar.Header{
			Typeflag: h.Typeflag, Name: name, Linkname: h.Linkname, Size: h.Size,
			Mode: h.Mode & 0o7777, ModTime: h.ModTime.Truncate(time.Second), Format: tar.FormatGNU,
			Uid: h.Uid, Gid: h.Gid,
		}
		if uid >= 0 {
			out.Uid, out.Gid = uid, gid
		}
		if h.Typeflag == tar.TypeDir {
			out.Name += "/"
			out.Size = 0
		}
		if err := tw.WriteHeader(out); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	}
}

// SafeTarName makes an archive member name relative and clean. It is false
// for names that leave the target folder or name it.
func SafeTarName(name string) (string, bool) {
	name = strings.TrimLeft(strings.ReplaceAll(name, "\\", "/"), "/")
	if name == "" || strings.ContainsRune(name, 0) {
		return "", false
	}
	name = path.Clean(name)
	if name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return "", false
	}
	return name, true
}
