package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

const fsTreeScript = `set -e; umask 022
mkdir -p /t/sub /t/emptydir /t/own && cd /t
printf hello > 'a b'; printf x > "$(printf 'new\nline')"; printf u > 'ünï cödé ✓'
printf s > sub/inner; touch .hidden ./-dash 'tail ' 'arrow -> x'
ln -s 'a b' link; ln -s sub dirlink; ln -s nope broken; ln -s "$(printf 'odd\ntarget')" oddlink
mkfifo fifo; touch suid; chmod 4755 suid; mkdir sticky; chmod 1777 sticky
chown 1000:1000 'a b' own`

var fsTreeNames = []string{"a b", "new\nline", "ünï cödé ✓", ".hidden", "-dash", "tail ", "arrow -> x", "link", "dirlink",
	"broken", "oddlink", "fifo", "suid", "sticky", "sub", "emptydir", "own"}

// checkTree checks a listing of fsTreeScript.
func checkTree(t *testing.T, entries []model.FileEntry, chain string, now time.Time) {
	t.Helper()
	byName := map[string]model.FileEntry{}
	var names []string
	for _, e := range entries {
		byName[e.Name] = e
		names = append(names, e.Name)
	}
	want := slices.Clone(fsTreeNames)
	slices.Sort(want)
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Fatalf("%s names %q, want %q", chain, names, want)
	}
	check := func(name, typ, mode, target, ltype string) {
		t.Helper()
		e := byName[name]
		if e.Type != typ || (mode != "" && e.Mode != mode) || e.LinkTarget != target || e.LinkType != ltype {
			t.Errorf("%s %q: %+v", chain, name, e)
		}
	}
	check("a b", model.FileTypeFile, "0644", "", "")
	check("sub", model.FileTypeDir, "0755", "", "")
	check("link", model.FileTypeLink, "", "a b", model.FileTypeFile)
	check("dirlink", model.FileTypeLink, "", "sub", model.FileTypeDir)
	check("broken", model.FileTypeLink, "", "nope", "")
	check("oddlink", model.FileTypeLink, "", "odd\ntarget", "")
	check("fifo", model.FileTypeOther, "", "", "")
	check("suid", model.FileTypeFile, "04755", "", "")
	check("sticky", model.FileTypeDir, "01777", "", "")
	check("new\nline", model.FileTypeFile, "", "", "")
	check("arrow -> x", model.FileTypeFile, "", "", "")
	ab := byName["a b"]
	if ab.Size != 5 || ab.UID != 1000 || ab.GID != 1000 || now.Sub(ab.MTime) > time.Hour || now.Sub(ab.MTime) < -time.Hour {
		t.Errorf("%s a b: %+v", chain, ab)
	}
	if byName["sub"].User != "root" {
		t.Errorf("%s sub user %q", chain, byName["sub"].User)
	}
	if entries[0].Type != model.FileTypeDir && entries[0].LinkType != model.FileTypeDir {
		t.Errorf("%s: folders must come first: %q", chain, entries[0].Name)
	}
}

// fixtureNow is when the fixtures in testdata/fs were made (fsTreeScript at 00:03 UTC).
var fixtureNow = time.Date(2026, 10, 31, 0, 30, 0, 0, time.UTC)

// The fixtures are raw fsListScript output of fsTreeScript on real images
// (ubuntu: GNU find, coreutils stat and ls; alpine: busybox stat and ls).
func TestParseListingFixtures(t *testing.T) {
	files, _ := filepath.Glob("testdata/fs/*-list.bin")
	if len(files) < 5 {
		t.Fatalf("fixtures: %q", files)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			entries, chain, err := parseListing(data, true, fixtureNow)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(f, "-"+chain+"-") {
				t.Fatalf("chain %s", chain)
			}
			if chain != fsChainGNU {
				image, _, _ := strings.Cut(filepath.Base(f), "-"+chain+"-")
				links, err := os.ReadFile(filepath.Join("testdata/fs", image+"-links.bin"))
				if err != nil {
					t.Fatal(err)
				}
				parseLinks(links, entries)
				sortEntries(entries)
			}
			checkTree(t, entries, chain, fixtureNow)

			stat, err := os.ReadFile(strings.Replace(f, "-list.bin", "-stat.bin", 1))
			if err != nil {
				t.Fatal(err)
			}
			got, _, err := parseListing(stat, false, fixtureNow)
			if err != nil || len(got) != 1 {
				t.Fatalf("stat: %+v %v", got, err)
			}
			if e := got[0]; e.Type != model.FileTypeLink || e.LinkTarget != "a b" || e.LinkType != model.FileTypeFile || e.User != "root" {
				t.Fatalf("stat of a link: %+v", e)
			}
		})
	}
}

func TestParseListingErrors(t *testing.T) {
	for _, out := range []string{"", "no nul", "passwd\x00", "passwd\x00weird\n", "x\x00gnu\nf  1 644\x00"} {
		if _, _, err := parseListing([]byte(out), true, fixtureNow); Code(err) != model.ErrInternal {
			t.Errorf("%q: %v", out, err)
		}
	}
	// An empty folder.
	for _, chain := range []string{fsChainGNU, fsChainStat, fsChainLs} {
		data := "root:x:0:0::/root:/bin/sh\x00" + chain + "\n"
		if chain != fsChainGNU {
			data += "./.[!.]*\x00./..?*\x00./*\x00\x00"
		}
		if got, _, err := parseListing([]byte(data), true, fixtureNow); err != nil || len(got) != 0 {
			t.Errorf("%s empty folder: %+v %v", chain, got, err)
		}
	}
}

func TestLsHelpers(t *testing.T) {
	m, typ := lsMode("drwsr-S--T")
	if m != 0o7740 || typ != model.FileTypeDir {
		t.Errorf("lsMode: %o %s", m, typ)
	}
	if got := lsTime([]string{"Dec", "31", "23:59"}, fixtureNow); got.Year() != 2025 {
		t.Errorf("a recent time from the future month is last year: %s", got)
	}
	if got := lsTime([]string{"Jan", "2", "2024"}, fixtureNow); !got.Equal(time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("old time: %s", got)
	}
	if got := epoch("1761868980.123456789"); got.Nanosecond() != 123456789 || got.Unix() != 1761868980 {
		t.Errorf("epoch: %s", got)
	}
	if got := epoch("1761868980.5"); got.Nanosecond() != 500000000 {
		t.Errorf("epoch short fraction: %s", got)
	}
	if got := lsEscape("ü\nx"); got != "???x" {
		t.Errorf("lsEscape %q", got)
	}
}

func TestCleanPath(t *testing.T) {
	good := map[string]string{
		"/":                    "/",
		"/home/knoll/":         "/home/knoll",
		"//etc//passwd":        "/etc/passwd",
		"/a/b/../../../../etc": "/etc",
		"/a/./b/.":             "/a/b",
		"/a b/ü":               "/a b/ü",
	}
	for in, want := range good {
		if got, err := cleanPath(in); err != nil || got != want {
			t.Errorf("cleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "relative", "./x", "../etc", "~/x", "/a\x00b", "\\etc"} {
		if _, err := cleanPath(in); Code(err) != model.ErrBadRequest {
			t.Errorf("cleanPath(%q): %v", in, err)
		}
	}
}

func TestSafeTarName(t *testing.T) {
	good := map[string]string{"a": "a", "./a/b": "a/b", "/abs/x": "abs/x", "a/../b": "b", "a/": "a", "dir\\x": "dir/x"}
	for in, want := range good {
		if got, ok := SafeTarName(in); !ok || got != want {
			t.Errorf("SafeTarName(%q) = %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", ".", "./", "..", "../x", "a/../../x", "/../x", "x\x00"} {
		if got, ok := SafeTarName(in); ok {
			t.Errorf("SafeTarName(%q) = %q", in, got)
		}
	}
}

func TestArchiveSource(t *testing.T) {
	dir, names, name, err := ArchiveSource([]string{"/home/knoll/a", "/home/knoll/b/"})
	if err != nil || dir != "/home/knoll" || !slices.Equal(names, []string{"a", "b"}) || name != "knoll" {
		t.Fatalf("%s %q %s %v", dir, names, name, err)
	}
	if _, _, name, _ := ArchiveSource([]string{"/x/proj"}); name != "proj" {
		t.Fatalf("one path: %s", name)
	}
	for _, paths := range [][]string{nil, {"/"}, {"/a/x", "/b/y"}, {"rel"}} {
		if _, _, _, err := ArchiveSource(paths); Code(err) != model.ErrBadRequest {
			t.Errorf("%q: %v", paths, err)
		}
	}
}

func TestCopyTarDropsUnsafeMembers(t *testing.T) {
	var in bytes.Buffer
	tw := tar.NewWriter(&in)
	add := func(h tar.Header, body string) {
		h.Size = int64(len(body))
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	add(tar.Header{Typeflag: tar.TypeDir, Name: "./dir/", Mode: 0o755}, "")
	add(tar.Header{Typeflag: tar.TypeReg, Name: "dir/ok.txt", Uid: 7}, "ok")
	add(tar.Header{Typeflag: tar.TypeReg, Name: "../evil"}, "x")
	add(tar.Header{Typeflag: tar.TypeReg, Name: "/etc/abs"}, "abs")
	add(tar.Header{Typeflag: tar.TypeSymlink, Name: "dir/ln", Linkname: "../ok.txt"}, "")
	add(tar.Header{Typeflag: tar.TypeLink, Name: "hard", Linkname: "../../etc/passwd"}, "")
	add(tar.Header{Typeflag: tar.TypeChar, Name: "dev"}, "")
	add(tar.Header{Typeflag: tar.TypeFifo, Name: "fifo"}, "")
	tw.Close()

	var out bytes.Buffer
	if err := copyTar(tar.NewWriter(&out), tar.NewReader(&in), 1000, 1001); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&out)
	var got []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Uid != 1000 || h.Gid != 1001 {
			t.Errorf("%s owner %d:%d", h.Name, h.Uid, h.Gid)
		}
		got = append(got, h.Name)
	}
	want := []string{"dir/", "dir/ok.txt", "etc/abs", "dir/ln"}
	if !slices.Equal(got, want) {
		t.Fatalf("members %q, want %q", got, want)
	}
	if err := copyTar(tar.NewWriter(io.Discard), tar.NewReader(strings.NewReader("not a tar, long enough to fail........")), -1, -1); Code(err) != model.ErrBadRequest {
		t.Fatalf("broken archive: %v", err)
	}
}

// localFS runs the fs scripts of a fake den with the host /bin/sh, with
// every absolute path argument moved under root.
type localFS struct {
	root   string
	commit func(tmp string) // runs before a save puts its temp file in place
	mu     sync.Mutex
	runs   []backend.ExecOptions
}

func (l *localFS) exec(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
	l.mu.Lock()
	l.runs = append(l.runs, opts)
	l.mu.Unlock()
	if len(opts.Cmd) < 4 || opts.Cmd[0] != "/bin/sh" || opts.Cmd[1] != "-c" {
		return backend.ExecResult{}, nil // id -u knoll and friends
	}
	args := slices.Clone(opts.Cmd[1:])
	for i := 3; i < len(args); i++ {
		if strings.HasPrefix(args[i], "/") {
			args[i] = l.root + args[i]
		}
	}
	if l.commit != nil && args[1] == fsCommitScript {
		l.commit(args[4])
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = opts.Stdin, opts.Stdout, opts.Stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return backend.ExecResult{ExitCode: ee.ExitCode()}, nil
	}
	return backend.ExecResult{}, err
}

func (l *localFS) users() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, o := range l.runs {
		out = append(out, o.User)
	}
	l.runs = nil
	return out
}

func (l *localFS) write(t *testing.T, p, data string) {
	t.Helper()
	p = filepath.Join(l.root, p)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (l *localFS) read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(l.root, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fsRunner(t *testing.T) (*Runner, *localFS, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	root, err := os.MkdirTemp("", "knoll-test-fs-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	root, _ = filepath.EvalSymlinks(root)
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	b, err := r.Create(context.Background(), model.CreateDenRequest{Kind: model.KindShell})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	l := &localFS{root: root}
	f.mu.Lock()
	f.execHook = l.exec
	f.mu.Unlock()
	return r, l, b.ID
}

func detail(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Detail
	}
	return ""
}

// A save sets the time of the file. So gVisor and its host have one time, and the next save sees no false change.
func TestSaveSetsTheTimeOfTheFile(t *testing.T) {
	r, l, id := fsRunner(t)
	const p = "/home/knoll/b.txt"
	l.write(t, p, "old")
	save := func(data string) error {
		return r.WriteFile(context.Background(), id, p, strings.NewReader(data), nil, false)
	}

	early := time.Now().Add(-time.Hour)
	l.commit = func(tmp string) {
		if err := os.Chtimes(tmp, early, early); err != nil {
			t.Error(err)
		}
	}
	if err := save("v1"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(l.root, p))
	if err != nil {
		t.Fatal(err)
	}
	if st.ModTime().Sub(early) < 30*time.Minute {
		t.Errorf("the save kept the time %s of its temp file", st.ModTime())
	}

	l.commit = func(tmp string) { _ = os.Remove(tmp) }
	if err := save("v2"); err == nil || l.read(t, p) != "v1" {
		t.Errorf("a save without its temp file: %v, the file has %q", err, l.read(t, p))
	}

	l.commit = nil
	l.touch(t, "exit 1")
	if err := save("v3"); err != nil || l.read(t, p) != "v3" {
		t.Errorf("a save whose touch fails: %v, the file has %q", err, l.read(t, p))
	}
}

// touch replaces the touch of the scripts with a script.
func (l *localFS) touch(t *testing.T, script string) {
	t.Helper()
	l.write(t, "/bin/touch", "#!/bin/sh\n"+script+"\n")
	if err := os.Chmod(filepath.Join(l.root, "bin/touch"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Join(l.root, "bin")+":"+os.Getenv("PATH"))
}

// A save through a link writes the file in place, and then sets its time too.
func TestSaveThroughALinkSetsTheTime(t *testing.T) {
	r, l, id := fsRunner(t)
	const file, link = "/home/knoll/b.txt", "/home/knoll/link.txt"
	l.write(t, file, "old")
	for name, target := range map[string]string{link: "b.txt", "/home/knoll/broken.txt": "missing/b.txt"} {
		if err := os.Symlink(target, filepath.Join(l.root, name)); err != nil {
			t.Fatal(err)
		}
	}
	save := func(p, data string) error {
		return r.WriteFile(context.Background(), id, p, strings.NewReader(data), nil, false)
	}

	touch, err := exec.LookPath("touch")
	if err != nil {
		t.Fatal(err)
	}
	l.touch(t, "exec '"+touch+"' -d 2001-01-01T00:00:00 \"$@\"") // a write after it would give the time of now
	if err := save(link, "v1"); err != nil || l.read(t, file) != "v1" {
		t.Fatalf("a save through a link: %v, the file has %q", err, l.read(t, file))
	}
	st, err := os.Stat(filepath.Join(l.root, file))
	if err != nil {
		t.Fatal(err)
	}
	if y := st.ModTime().Year(); y > 2001 {
		t.Errorf("the save did not set the time %s of the file", st.ModTime())
	}
	if st, err := os.Lstat(filepath.Join(l.root, link)); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v, %v", st, err)
	}
	if err := save("/home/knoll/broken.txt", "v1"); err == nil {
		t.Error("a save into a missing folder through a link worked")
	}
	t.Run("a read-only file", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write a read-only file")
		}
		name, written := filepath.Join(l.root, file), time.Now().Add(-time.Hour)
		if err := errors.Join(os.Chtimes(name, written, written), os.Chmod(name, 0o444)); err != nil {
			t.Fatal(err)
		}
		if err := save(link, "v2"); Code(err) != model.ErrForbidden || l.read(t, file) != "v1" {
			t.Errorf("a save: %v, the file has %q", err, l.read(t, file))
		}
		st, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if !st.ModTime().Equal(written) {
			t.Errorf("a save that failed changed the time %s of the file to %s", written, st.ModTime())
		}
		if err := os.Chmod(name, 0o644); err != nil {
			t.Fatal(err)
		}
	})

	l.touch(t, "exit 1")
	if err := save(link, "v2"); err != nil || l.read(t, file) != "v2" {
		t.Errorf("a save whose touch fails: %v, the file has %q", err, l.read(t, file))
	}
}

func TestRunnerFiles(t *testing.T) {
	r, l, id := fsRunner(t)
	ctx := context.Background()
	l.write(t, "/home/knoll/b.txt", "hello world")
	// Set the time of the file. gVisor can show another time for a new file some moments later, with no write in between.
	written := time.Now().Add(-time.Minute)
	if err := os.Chtimes(filepath.Join(l.root, "home/knoll/b.txt"), written, written); err != nil {
		t.Fatal(err)
	}
	l.write(t, "/home/knoll/.secret", "s")
	l.write(t, "/home/knoll/Docs/x", "x")

	list, err := r.ListFiles(ctx, id, "/home/knoll/", false, false)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list.Entries {
		names = append(names, e.Name)
	}
	if list.Path != "/home/knoll" || !slices.Equal(names, []string{"Docs", "b.txt"}) {
		t.Fatalf("list %s %q", list.Path, names)
	}
	if u := l.users(); !slices.Equal(u, []string{knollUser}) {
		t.Fatalf("a knoll image lists as knoll: %q", u)
	}
	list, _ = r.ListFiles(ctx, id, "/home/knoll", true, true)
	if len(list.Entries) != 3 || !slices.Equal(l.users(), []string{"0"}) {
		t.Fatalf("hidden as root: %+v", list.Entries)
	}
	if _, err := r.ListFiles(ctx, id, "/home/knoll/b.txt", false, false); Code(err) != model.ErrBadRequest {
		t.Fatalf("list a file: %v", err)
	}
	if _, err := r.ListFiles(ctx, id, "/nope", false, false); Code(err) != model.ErrNotFound {
		t.Fatalf("list a missing folder: %v", err)
	}
	if _, err := r.ListFiles(ctx, id, "home", false, false); Code(err) != model.ErrBadRequest {
		t.Fatalf("relative: %v", err)
	}

	f, err := r.Open(ctx, id, "/home/knoll/b.txt", false)
	if err != nil || f.Size != 11 || f.Name != "b.txt" {
		t.Fatalf("open: %+v %v", f, err)
	}
	read := func(off, n int64) string {
		rc := f.Read(ctx, off, n)
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(0, -1); got != "hello world" {
		t.Fatalf("read %q", got)
	}
	if got := read(6, 3); got != "wor" {
		t.Fatalf("range %q", got)
	}
	if got := read(6, -1); got != "world" {
		t.Fatalf("from 6 %q", got)
	}
	if _, err := r.Open(ctx, id, "/home/knoll/Docs", false); Code(err) != model.ErrBadRequest {
		t.Fatalf("open a folder: %v", err)
	}

	// Save with an mtime check.
	mt := f.MTime
	if err := r.WriteFile(ctx, id, "/home/knoll/b.txt", strings.NewReader("v2"), &mt, false); err != nil {
		t.Fatal(err)
	}
	if got := l.read(t, "/home/knoll/b.txt"); got != "v2" {
		t.Fatalf("after save %q", got)
	}
	old := mt.Add(-time.Hour)
	err = r.WriteFile(ctx, id, "/home/knoll/b.txt", strings.NewReader("v3"), &old, false)
	if Code(err) != model.ErrConflict || detail(err) != model.DetailModified || l.read(t, "/home/knoll/b.txt") != "v2" {
		t.Fatalf("stale save: %v", err)
	}
	if err := r.WriteFile(ctx, id, "/home/knoll/gone.txt", strings.NewReader("x"), &mt, false); detail(err) != model.DetailModified {
		t.Fatalf("save of a deleted file: %v", err)
	}
	if err := r.WriteFile(ctx, id, "/home/knoll/new/deep/c.txt", strings.NewReader("c"), nil, false); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile(ctx, id, "/home/knoll/Docs", strings.NewReader("c"), nil, false); Code(err) != model.ErrBadRequest {
		t.Fatalf("write onto a folder: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(l.root, "home/knoll"))
	for _, e := range ents {
		if strings.Contains(e.Name(), ".knoll-") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}

	if _, err := r.Mkdir(ctx, id, "/home/knoll/m/n", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Mkdir(ctx, id, "/home/knoll/m", false); detail(err) != model.DetailExists {
		t.Fatalf("mkdir an existing folder: %v", err)
	}
	if _, err := r.Mkdir(ctx, id, "/home/knoll/b.txt/x", false); Code(err) != model.ErrBadRequest {
		t.Fatalf("mkdir under a file: %v", err)
	}

	mv := func(op, from, to string, ow bool) error {
		_, err := r.MovePath(ctx, id, op, model.MoveRequest{From: from, To: to, Overwrite: ow}, false)
		return err
	}
	if err := mv("move", "/home/knoll/b.txt", "/home/knoll/m/b.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := mv("copy", "/home/knoll/m", "/home/knoll/m2", false); err != nil {
		t.Fatal(err)
	}
	if got := l.read(t, "/home/knoll/m2/b.txt"); got != "v2" {
		t.Fatalf("copy %q", got)
	}
	if err := mv("copy", "/home/knoll/Docs/x", "/home/knoll/m/b.txt", false); detail(err) != model.DetailExists {
		t.Fatalf("copy onto a file: %v", err)
	}
	if err := mv("copy", "/home/knoll/Docs/x", "/home/knoll/m/b.txt", true); err != nil || l.read(t, "/home/knoll/m/b.txt") != "x" {
		t.Fatalf("overwrite: %v", err)
	}
	if err := mv("move", "/home/knoll/m", "/home/knoll/m2", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.root, "home/knoll/m2/n")); err != nil {
		t.Fatalf("folder overwrite: %v", err)
	}
	for _, c := range [][2]string{{"/home/knoll/m2", "/home/knoll/m2/sub"}, {"/", "/x"}, {"/home/knoll/Docs", "/"}} {
		if err := mv("move", c[0], c[1], true); Code(err) != model.ErrBadRequest {
			t.Errorf("move %s to %s: %v", c[0], c[1], err)
		}
	}
	if err := mv("move", "/home/knoll/nope", "/home/knoll/x", false); Code(err) != model.ErrNotFound {
		t.Fatalf("move a missing path: %v", err)
	}
	if err := mv("rename", "/a", "/b", false); Code(err) != model.ErrBadRequest {
		t.Fatalf("unknown op: %v", err)
	}

	del := func(rec bool, paths ...string) error {
		return r.DeletePaths(ctx, id, model.DeleteRequest{Paths: paths, Recursive: rec}, false)
	}
	if err := del(false, "/home/knoll/m2"); detail(err) != model.DetailNotEmpty {
		t.Fatalf("delete a full folder: %v", err)
	}
	if err := del(true, "/home/knoll/Docs", "/home/knoll/nope"); Code(err) != model.ErrNotFound {
		t.Fatalf("delete with a missing path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.root, "home/knoll/Docs")); err != nil {
		t.Fatal("nothing is deleted when one path is missing")
	}
	if err := del(true, "/home/knoll/Docs", "/home/knoll/m2"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{nil, {"/"}, {"rel"}} {
		if err := del(true, bad...); Code(err) != model.ErrBadRequest {
			t.Errorf("delete %q: %v", bad, err)
		}
	}

	st, err := r.Chmod(ctx, id, model.ChmodRequest{Path: "/home/knoll/new/deep/c.txt", Mode: "600"}, false)
	if err != nil || st.Mode != "0600" {
		t.Fatalf("chmod: %+v %v", st, err)
	}
	for _, m := range []string{"", "9", "x", "17777", "-1"} {
		if _, err := r.Chmod(ctx, id, model.ChmodRequest{Path: "/home/knoll/new", Mode: m}, false); Code(err) != model.ErrBadRequest {
			t.Errorf("chmod %q: %v", m, err)
		}
	}
	du, err := r.DiskUsage(ctx, id, "/home/knoll", false)
	if err != nil || du.Bytes <= 0 || du.Path != "/home/knoll" {
		t.Fatalf("du: %+v %v", du, err)
	}

	var tb bytes.Buffer
	if warn, err := r.Archive(ctx, id, []string{"/home/knoll/new"}, false, &tb); err != nil || warn != "" {
		t.Fatalf("archive: %q %v", warn, err)
	}
	if err := r.Unpack(ctx, id, "/home/knoll/copy", tar.NewReader(&tb), false); err != nil {
		t.Fatal(err)
	}
	if got := l.read(t, "/home/knoll/copy/new/deep/c.txt"); got != "c" {
		t.Fatalf("unpacked %q", got)
	}
}

func TestRunnerFilesStopped(t *testing.T) {
	f := seedImages(newFake())
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, _ := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell})
	waitState(t, r, b.ID, model.StateRunning)
	if _, err := r.Stop(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ListFiles(ctx, b.ID, "/", false, false); Code(err) != model.ErrConflict {
		t.Fatalf("list in a stopped den: %v", err)
	}
	if _, err := r.ListFiles(ctx, "zzzzzzzzzzzz", "/", false, false); Code(err) != model.ErrNotFound {
		t.Fatalf("unknown den: %v", err)
	}
}

func TestFSFail(t *testing.T) {
	c := &fsCall{who: "knoll"}
	cases := []struct {
		code           int
		stderr         string
		want, detail   string
		msgHasPathFrom string
	}{
		{fsExitNotFound, "/x/y\n", model.ErrNotFound, "", "/x/y"},
		{fsExitPermission, "/root\n", model.ErrForbidden, model.DetailPermission, "/root"},
		{fsExitExists, "/a\n", model.ErrConflict, model.DetailExists, "/a"},
		{fsExitNotEmpty, "/d\n", model.ErrConflict, model.DetailNotEmpty, "/d"},
		{fsExitNotDir, "/f\n", model.ErrBadRequest, "", "/f"},
		{fsExitIsDir, "/d\n", model.ErrBadRequest, "", "/d"},
		{fsExitNoTool, "tar\n", model.ErrConflict, "", "tar"},
		{1, "mv: cannot move: Permission denied\n", model.ErrForbidden, model.DetailPermission, "/p"},
		{1, "rm: Operation not permitted", model.ErrForbidden, model.DetailPermission, "/p"},
		{1, "cp: No space left on device", model.ErrConflict, "", "/p"},
		{1, "rmdir: Directory not empty", model.ErrConflict, model.DetailNotEmpty, "/p"},
		{1, "", model.ErrInternal, "", "exit code 1"},
	}
	for _, tc := range cases {
		err := c.fail("op", "/p", tc.code, tc.stderr)
		if Code(err) != tc.want || detail(err) != tc.detail || !strings.Contains(err.Error(), tc.msgHasPathFrom) {
			t.Errorf("fail(%d, %q) = %v (%s, %s)", tc.code, tc.stderr, err, Code(err), detail(err))
		}
	}
}
