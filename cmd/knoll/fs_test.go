package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

const devID = "aaaaaaaaaaaa"

// runFs executes a fresh fs command tree against hub.
func runFs(t *testing.T, hub *apiclienttest.Hub, stdin string, args ...string) result {
	t.Helper()
	t.Setenv("KNOLL_HOME", tempDir(t))
	t.Setenv("KNOLL_TOKEN", "")
	cli = clientFlags{}
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(fsCommand())
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(append([]string{"fs", "--url", hub.URL(), "--token", hub.Token}, args...))
	var res result
	res.err = root.Execute()
	res.stdout, res.stderr = out.String(), errOut.String()
	return res
}

// lastCall returns the last file call of endpoint.
func lastCall(t *testing.T, hub *apiclienttest.Hub, method, endpoint string) apiclienttest.FSCall {
	t.Helper()
	calls := hub.FSCalls()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].Method == method && calls[i].Endpoint == endpoint {
			return calls[i]
		}
	}
	t.Fatalf("no %s %s call in %+v", method, endpoint, calls)
	return apiclienttest.FSCall{}
}

func TestFsLs(t *testing.T) {
	hub := newHub(t)
	hub.SetDir("n1", devID, "/home/knoll/proj")
	hub.SetFile("n1", devID, "/home/knoll/a.txt", []byte("hello"))
	hub.SetFile("n1", devID, "/home/knoll/.hidden", nil)
	hub.SetLink("n1", devID, "/home/knoll/ln", "a.txt")

	r := runFs(t, hub, "", "ls", "dev")
	if r.err != nil || r.stdout != "proj/\na.txt\nln\n" {
		t.Fatalf("ls: %+v", r)
	}
	if c := lastCall(t, hub, "GET", "fs/list"); c.Query.Get("path") != "/home/knoll" || c.Query.Has("hidden") || c.Query.Has("as") {
		t.Fatalf("ls query %v", c.Query)
	}
	if r = runFs(t, hub, "", "ls", "-a", "dev:"); r.err != nil || r.stdout != "proj/\n.hidden\na.txt\nln\n" {
		t.Fatalf("ls -a: %+v", r)
	}
	if c := lastCall(t, hub, "GET", "fs/list"); c.Query.Get("hidden") != "1" {
		t.Fatalf("ls -a query %v", c.Query)
	}
	r = runFs(t, hub, "", "ls", "-l", "dev")
	for _, want := range []string{"MODE", "drwxr-xr-x", "-rw-r--r--  knoll  5", "proj/", "ln -> a.txt", "lrwxrwxrwx"} {
		if r.err != nil || !strings.Contains(r.stdout, want) {
			t.Fatalf("ls -l misses %q: %+v", want, r)
		}
	}
	r = runFs(t, hub, "", "--json", "ls", "dev")
	var list model.FileList
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil || list.Path != "/home/knoll" || len(list.Entries) != 3 {
		t.Fatalf("ls --json: %v %+v", err, r)
	}
	if r = runFs(t, hub, "", "ls", "dev:a.txt"); r.err != nil || r.stdout != "a.txt\n" {
		t.Fatalf("ls of a file: %+v", r)
	}
	if r = runFs(t, hub, "", "ls", "./local"); r.err == nil || !strings.Contains(r.err.Error(), "<den>:<path>") {
		t.Fatalf("ls of a local path: %+v", r)
	}
}

func TestFsMkdirMvRmChmodDuStat(t *testing.T) {
	hub := newHub(t)
	hub.SetFile("n1", devID, "/home/knoll/a.txt", []byte("hello"))

	if r := runFs(t, hub, "", "mkdir", "dev:/tmp/x/y"); r.err != nil || !strings.Contains(r.stdout, "Made dev:/tmp/x/y") {
		t.Fatalf("mkdir: %+v", r)
	}
	if c := lastCall(t, hub, "POST", "fs/mkdir"); c.Body != `{"path":"/tmp/x/y"}` {
		t.Fatalf("mkdir body %s", c.Body)
	}
	if r := runFs(t, hub, "", "mkdir", "dev:/tmp/x/y"); r.err == nil || !strings.Contains(r.err.Error(), "exists") {
		t.Fatalf("mkdir of an existing path: %+v", r)
	}

	if r := runFs(t, hub, "", "mv", "dev:a.txt", "dev:/tmp/x/"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "POST", "fs/move"); c.Body != `{"from":"/home/knoll/a.txt","to":"/tmp/x/a.txt"}` {
		t.Fatalf("mv body %s", c.Body)
	}
	if r := runFs(t, hub, "", "mv", "dev:/tmp/x/a.txt", "dev:/tmp/x/y"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, ok := hub.File("n1", devID, "/tmp/x/y/a.txt"); !ok || string(got) != "hello" {
		t.Fatal("mv into an existing folder must keep the name")
	}
	hub.SetFile("n1", devID, "/tmp/b", []byte("b"))
	hub.SetFile("n1", devID, "/tmp/c", []byte("c"))
	if r := runFs(t, hub, "", "mv", "dev:/tmp/b", "dev:/tmp/c"); r.err == nil || !strings.Contains(r.err.Error(), "Add -f") {
		t.Fatalf("mv over a file: %+v", r)
	}
	if r := runFs(t, hub, "", "mv", "-f", "dev:/tmp/b", "dev:/tmp/c"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "POST", "fs/move"); !strings.Contains(c.Body, `"overwrite":true`) {
		t.Fatalf("mv -f body %s", c.Body)
	}
	if got, _ := hub.File("n1", devID, "/tmp/c"); string(got) != "b" {
		t.Fatalf("mv -f: %q", got)
	}
	if r := runFs(t, hub, "", "mv", "dev:/tmp/c", "desk:/c"); r.err == nil || !strings.Contains(r.err.Error(), "one den") {
		t.Fatalf("mv between dens: %+v", r)
	}

	if r := runFs(t, hub, "", "chmod", "755", "dev:/tmp/c"); r.err != nil || !strings.Contains(r.stdout, "0755 (-rwxr-xr-x)") {
		t.Fatalf("chmod: %+v", r)
	}
	if st, _ := hub.Stat("n1", devID, "/tmp/c"); st.Mode != "0755" {
		t.Fatalf("chmod mode %s", st.Mode)
	}
	if r := runFs(t, hub, "", "chmod", "9z", "dev:/tmp/c"); r.err == nil || !strings.Contains(r.err.Error(), "octal") {
		t.Fatalf("bad mode: %+v", r)
	}
	if r := runFs(t, hub, "", "du", "dev:/tmp"); r.err != nil || r.stdout != "6 B\tdev:/tmp\n" {
		t.Fatalf("du: %+v", r)
	}
	if r := runFs(t, hub, "", "stat", "dev:/tmp/c"); r.err != nil || !strings.Contains(r.stdout, "Type:     file") || !strings.Contains(r.stdout, "Owner:    knoll (1000:1000)") {
		t.Fatalf("stat: %+v", r)
	}

	if r := runFs(t, hub, "", "rm", "dev:/tmp/x"); r.err == nil || !strings.Contains(r.err.Error(), "Add -r") {
		t.Fatalf("rm of a full folder: %+v", r)
	}
	if r := runFs(t, hub, "", "rm", "-r", "dev:/tmp/x", "dev:/tmp/c"); r.err != nil || r.stdout != "Removed dev:/tmp/x\nRemoved dev:/tmp/c\n" {
		t.Fatalf("rm -r: %+v", r)
	}
	if c := lastCall(t, hub, "POST", "fs/delete"); c.Body != `{"paths":["/tmp/c"],"recursive":true}` {
		t.Fatalf("rm body %s", c.Body)
	}
	if _, ok := hub.Stat("n1", devID, "/tmp/x/y"); ok {
		t.Fatal("rm -r left content")
	}
	if r := runFs(t, hub, "", "rm", "dev:/nope"); r.err == nil || !strings.Contains(r.err.Error(), "not_found") {
		t.Fatalf("rm of a missing path: %+v", r)
	}
	if r := runFs(t, hub, "", "rm", "-f", "dev:/nope"); r.err != nil {
		t.Fatalf("rm -f of a missing path: %+v", r)
	}
}

func TestFsRoot(t *testing.T) {
	hub := newHub(t)
	hub.SetFile("n1", devID, "/root/secret", []byte("s3"))
	hub.SetRootOnly("n1", devID, "/root")

	if r := runFs(t, hub, "", "ls", "dev:/root"); r.err == nil || !strings.Contains(r.err.Error(), "--root") {
		t.Fatalf("permission error must offer --root: %+v", r)
	}
	if r := runFs(t, hub, "", "ls", "--root", "dev:/root"); r.err != nil || r.stdout != "secret\n" {
		t.Fatalf("ls --root: %+v", r)
	}
	if c := lastCall(t, hub, "GET", "fs/list"); c.Query.Get("as") != "root" {
		t.Fatalf("--root query %v", c.Query)
	}
	if r := run(t, hub, "", "cp", "dev:/root/secret", "-"); r.err == nil || !strings.Contains(r.err.Error(), "--root") {
		t.Fatalf("den cp without --root: %+v", r)
	}
	if r := run(t, hub, "", "cp", "--root", "dev:/root/secret", "-"); r.err != nil || r.stdout != "s3" {
		t.Fatalf("den cp --root: %+v", r)
	}
	if c := lastCall(t, hub, "GET", "files"); c.Query.Get("as") != "root" {
		t.Fatalf("cp --root query %v", c.Query)
	}
	if r := runFs(t, hub, "new", "cp", "--root", "-", "dev:/root/new"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "PUT", "files"); c.Query.Get("as") != "root" || c.Query.Get("path") != "/root/new" {
		t.Fatalf("fs cp --root query %v", c.Query)
	}
}

func TestCpBothWays(t *testing.T) {
	hub := newHub(t)
	dir := tempDir(t)
	src := filepath.Join(dir, "report.bin")
	payload := bytes.Repeat([]byte{0, 9, 255}, 4000)
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	if r := run(t, hub, "", "cp", src, "dev:/tmp/"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, ok := hub.File("n1", devID, "/tmp/report.bin"); !ok || !bytes.Equal(got, payload) {
		t.Fatalf("upload with trailing slash keeps the name: %v %d", ok, len(got))
	}
	if r := run(t, hub, "", "cp", src, "dev:/tmp"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "PUT", "files"); c.Query.Get("path") != "/tmp/report.bin" {
		t.Fatalf("upload into an existing folder keeps the name: %v", c.Query)
	}
	if r := run(t, hub, "", "cp", src, "dev:notes/r.bin"); r.err != nil {
		t.Fatal(r.err)
	}
	if _, ok := hub.File("n1", devID, "/home/knoll/notes/r.bin"); !ok {
		t.Fatal("relative den path must be under /home/knoll")
	}
	if r := run(t, hub, "hello from stdin", "cp", "-", "dev:/tmp/in.txt"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, _ := hub.File("n1", devID, "/tmp/in.txt"); string(got) != "hello from stdin" {
		t.Fatalf("stdin upload: %q", got)
	}
	if r := run(t, hub, "x", "cp", "-", "dev:/tmp/"); r.err == nil || !strings.Contains(r.err.Error(), "file name") {
		t.Fatalf("stdin into a folder: %+v", r)
	}

	out := filepath.Join(dir, "back.bin")
	if r := run(t, hub, "", "cp", "dev:/tmp/report.bin", out); r.err != nil {
		t.Fatal(r.err)
	}
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("download: %v %d", err, len(got))
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := run(t, hub, "", "cp", "dev:/tmp/in.txt", sub); r.err != nil {
		t.Fatal(r.err)
	}
	if got, err := os.ReadFile(filepath.Join(sub, "in.txt")); err != nil || string(got) != "hello from stdin" {
		t.Fatalf("download into a directory: %q %v", got, err)
	}
	if r := run(t, hub, "", "cp", "dev:/tmp/in.txt", "-"); r.err != nil || r.stdout != "hello from stdin" {
		t.Fatalf("download to stdout: %+v", r)
	}
	if r := run(t, hub, "", "cp", "dev:/tmp/in.txt", "desk:/copy.txt"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, _ := hub.File("n1", "bbbbbbbbbbbb", "/copy.txt"); string(got) != "hello from stdin" {
		t.Fatalf("den to den: %q", got)
	}

	missing := filepath.Join(dir, "missing.txt")
	if r := run(t, hub, "", "cp", "dev:/nope", missing); r.err == nil || !strings.Contains(r.err.Error(), "not_found") {
		t.Fatalf("missing remote file: %+v", r)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("a failed download must not leave a file")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Fatalf("temp files left behind: %v", entries)
	}
	if r := run(t, hub, "", "cp", src, filepath.Join(dir, "x")); r.err == nil {
		t.Fatal("local to local must fail")
	}
}

func TestParseCpArg(t *testing.T) {
	tests := []struct {
		in   string
		den  string
		path string
	}{
		{"dev:/tmp/a", "dev", "/tmp/a"},
		{"dev:", "dev", "/home/knoll/"},
		{"dev:a/b", "dev", "/home/knoll/a/b"},
		{"aaaaaaaaaaaa:/x", "aaaaaaaaaaaa", "/x"},
		{"./dev:/x", "", "./dev:/x"},
		{"/abs/file", "", "/abs/file"},
		{"-", "", "-"},
	}
	if runtime.GOOS == "windows" {
		tests = append(tests, struct{ in, den, path string }{`C:\x`, "", `C:\x`})
	}
	for _, tt := range tests {
		got, err := parseCpArg(tt.in)
		if err != nil || got.den != tt.den || got.path != tt.path {
			t.Errorf("parseCpArg(%q) = %+v, %v; want %q %q", tt.in, got, err, tt.den, tt.path)
		}
	}
	if got, err := parseFsArg("dev"); err != nil || got.den != "dev" || got.path != "/home/knoll" {
		t.Errorf("parseFsArg(dev) = %+v, %v", got, err)
	}
}

func TestCpFolders(t *testing.T) {
	hub := newHub(t)
	dir := tempDir(t)
	proj := filepath.Join(dir, "proj")
	if err := os.MkdirAll(filepath.Join(proj, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "a.txt"), []byte("alpha"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "sub", "b.txt"), []byte("beta"), 0o600); err != nil {
		t.Fatal(err)
	}
	links := runtime.GOOS != "windows"
	if links {
		if err := os.Symlink("a.txt", filepath.Join(proj, "ln")); err != nil {
			t.Fatal(err)
		}
	}

	// Local folder to a den folder that exists: the copy goes inside it.
	hub.SetDir("n1", devID, "/work")
	if r := run(t, hub, "", "cp", proj, "dev:/work"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "PUT", "fs/archive"); c.Query.Get("path") != "/work" {
		t.Fatalf("archive upload query %v", c.Query)
	}
	if got, ok := hub.File("n1", devID, "/work/proj/sub/b.txt"); !ok || string(got) != "beta" {
		t.Fatalf("upload: %q %v", got, ok)
	}
	if st, _ := hub.Stat("n1", devID, "/work/proj/a.txt"); st.Mode != "0640" {
		t.Fatalf("upload mode %s", st.Mode)
	}
	if st, ok := hub.Stat("n1", devID, "/work/proj/ln"); links && (!ok || st.Type != model.FileTypeLink || st.LinkTarget != "a.txt") {
		t.Fatalf("upload link %+v %v", st, ok)
	}
	// A new destination name renames the folder.
	if r := run(t, hub, "", "cp", proj, "dev:/work/renamed"); r.err != nil {
		t.Fatal(r.err)
	}
	if _, ok := hub.File("n1", devID, "/work/renamed/a.txt"); !ok {
		t.Fatal("upload to a new name")
	}

	// Den folder to a new local folder, then into an existing local folder.
	back := filepath.Join(dir, "back")
	if r := run(t, hub, "", "cp", "dev:/work/proj", back); r.err != nil {
		t.Fatal(r.err)
	}
	if got, err := os.ReadFile(filepath.Join(back, "sub", "b.txt")); err != nil || string(got) != "beta" {
		t.Fatalf("download: %q %v", got, err)
	}
	if st, err := os.Stat(filepath.Join(back, "a.txt")); err != nil || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o640) {
		t.Fatalf("download mode: %v %v", st, err)
	}
	if target, err := os.Readlink(filepath.Join(back, "ln")); links && (err != nil || target != "a.txt") {
		t.Fatalf("download link: %q %v", target, err)
	}
	if r := run(t, hub, "", "cp", "dev:/work/proj", back); r.err != nil {
		t.Fatal(r.err)
	}
	if _, err := os.Stat(filepath.Join(back, "proj", "a.txt")); err != nil {
		t.Fatalf("download into an existing folder: %v", err)
	}
	if r := run(t, hub, "", "cp", "dev:/work/proj", "-"); r.err == nil || !strings.Contains(r.err.Error(), "folder") {
		t.Fatalf("folder to stdout: %+v", r)
	}

	// Den to den: the same name pipes the archive, a new name renames it.
	if r := run(t, hub, "", "cp", "dev:/work/proj", "desk:/tmp/"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, _ := hub.File("n1", "bbbbbbbbbbbb", "/tmp/proj/sub/b.txt"); string(got) != "beta" {
		t.Fatalf("den to den: %q", got)
	}
	if r := run(t, hub, "", "cp", "dev:/work/proj", "desk:/copy"); r.err != nil {
		t.Fatal(r.err)
	}
	if got, _ := hub.File("n1", "bbbbbbbbbbbb", "/copy/a.txt"); string(got) != "alpha" {
		t.Fatalf("den to den with a new name: %q", got)
	}

	// In one den the den copies: a folder without overwrite, a file with it.
	if r := runFs(t, hub, "", "cp", "dev:/work/proj", "dev:/backup"); r.err != nil || !strings.Contains(r.stderr, "Copied to dev:/backup") {
		t.Fatalf("same den folder: %+v", r)
	}
	if c := lastCall(t, hub, "POST", "fs/copy"); c.Body != `{"from":"/work/proj","to":"/backup"}` {
		t.Fatalf("fs/copy body %s", c.Body)
	}
	if got, _ := hub.File("n1", devID, "/backup/sub/b.txt"); string(got) != "beta" {
		t.Fatalf("same den copy: %q", got)
	}
	if r := run(t, hub, "", "cp", "dev:/work/proj/a.txt", "dev:/work/"); r.err != nil {
		t.Fatal(r.err)
	}
	if c := lastCall(t, hub, "POST", "fs/copy"); c.Body != `{"from":"/work/proj/a.txt","to":"/work/a.txt","overwrite":true}` {
		t.Fatalf("fs/copy file body %s", c.Body)
	}
}

type tarMember struct {
	name, link string
	typ        byte
}

func tarGz(t *testing.T, members ...tarMember) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, m := range members {
		hdr := &tar.Header{Name: m.name, Typeflag: m.typ, Linkname: m.link, Mode: 0o644}
		data := []byte("x")
		if m.typ == tar.TypeReg {
			hdr.Size = int64(len(data))
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if m.typ == tar.TypeReg {
			_, _ = tw.Write(data)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestCpRejectsUnsafeArchives(t *testing.T) {
	hub := newHub(t)
	hub.SetDir("n1", devID, "/work/proj")
	top := tarMember{name: "proj/", typ: tar.TypeDir}
	tests := map[string][]tarMember{
		"dot dot":       {top, {name: "proj/../x", typ: tar.TypeReg}},
		"parent":        {{name: "../x", typ: tar.TypeReg}},
		"absolute":      {top, {name: "/tmp/x", typ: tar.TypeReg}},
		"link escapes":  {top, {name: "proj/l", link: "../../x", typ: tar.TypeSymlink}},
		"absolute link": {top, {name: "proj/l", link: "/etc", typ: tar.TypeSymlink}},
		"through link":  {top, {name: "proj/sub/", typ: tar.TypeDir}, {name: "proj/l", link: "sub", typ: tar.TypeSymlink}, {name: "proj/l/x", typ: tar.TypeReg}},
	}
	for name, members := range tests {
		t.Run(name, func(t *testing.T) {
			if name == "through link" && runtime.GOOS == "windows" {
				t.Skip("symbolic links")
			}
			dir := tempDir(t)
			hub.ServeArchive(tarGz(t, members...))
			r := run(t, hub, "", "cp", "dev:/work/proj", filepath.Join(dir, "out"))
			if r.err == nil || !strings.Contains(r.err.Error(), "unsafe") {
				t.Fatalf("got %+v", r)
			}
			if _, err := os.Stat(filepath.Join(dir, "x")); !os.IsNotExist(err) {
				t.Fatal("a member was written outside the target")
			}
		})
	}
	hub.ServeArchive(nil)
}

func TestCheckLinkTarget(t *testing.T) {
	ok := [][2]string{{"a/l", "../b"}, {"l", "b/c"}, {"a/b/l", "../../c"}, {"l", "./x"}}
	bad := [][2]string{{"l", "../x"}, {"a/l", "r/.."}, {"l", "/etc"}, {"a/l", "../../x"}, {"l", ""}}
	for _, c := range ok {
		if err := checkLinkTarget(c[0], c[1]); err != nil {
			t.Errorf("%s -> %s: %v", c[0], c[1], err)
		}
	}
	for _, c := range bad {
		if err := checkLinkTarget(c[0], c[1]); err == nil {
			t.Errorf("%s -> %s must be refused", c[0], c[1])
		}
	}
}

// knoll den export writes the archive with 0600 (it holds /home/knoll and the environment of the den),
// also over an existing file with 0644.
func TestWriteFileAtomicMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	p := filepath.Join(tempDir(t), "dev.den.tar.zst")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := writeFileAtomic(p, strings.NewReader("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
}
