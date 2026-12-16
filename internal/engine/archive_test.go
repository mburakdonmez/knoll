package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, body, link string
	typ              byte
}

func writeTgz(t *testing.T, path string, entries []entry) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o755, Linkname: e.link, Uid: 1001, Uname: "runner"}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	gz.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExtractDockerMembers(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "docker.tgz")
	writeTgz(t, tgz, []entry{
		{name: "docker/", typ: tar.TypeDir},
		{name: "docker/dockerd", body: "d", typ: tar.TypeReg},
		{name: "docker/runc", body: "r", typ: tar.TypeReg},
		{name: "docker/docker", body: "cli", typ: tar.TypeReg},
		{name: "docker/ctr", body: "ctr", typ: tar.TypeReg},
	})
	out := filepath.Join(dir, "bin")
	if err := extract(tgz, out, dockerMembers); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"dockerd", "runc"} {
		if _, err := os.Stat(filepath.Join(out, n)); err != nil {
			t.Errorf("missing %s", n)
		}
	}
	for _, n := range []string{"docker", "ctr"} {
		if _, err := os.Stat(filepath.Join(out, n)); err == nil {
			t.Errorf("%s must be skipped", n)
		}
	}
}

func TestExtractRejectsUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	for i, e := range []entry{
		{name: "../evil", body: "x", typ: tar.TypeReg},
		{name: "link", link: "/etc/passwd", typ: tar.TypeSymlink},
		{name: "link", link: "../../x", typ: tar.TypeSymlink},
	} {
		tgz := filepath.Join(dir, "bad.tgz")
		writeTgz(t, tgz, []entry{e})
		if err := extract(tgz, filepath.Join(dir, "out"), func(n string) string { return n }); err == nil {
			t.Errorf("case %d: unsafe member %q accepted", i, e.name)
		}
	}
}

func TestRepackForcesRootUnderPrefix(t *testing.T) {
	dir := t.TempDir()
	tgz := filepath.Join(dir, "g.tgz")
	writeTgz(t, tgz, []entry{
		{name: "runsc", body: "r", typ: tar.TypeReg},
		{name: "gvisor-bin/", typ: tar.TypeDir},
		{name: "gvisor-bin/gvisor_sentry", body: "s", typ: tar.TypeReg},
		{name: "gvisor-bin/checkpointgofer", body: "c", typ: tar.TypeReg},
		{name: "containerd-shim-runsc-v1", body: "x", typ: tar.TypeReg},
	})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := repack(tw, tgz, "opt/knoll-engine/bin", gvisorMembers); err != nil {
		t.Fatal(err)
	}
	if err := writeFiles(tw, []file{{Path: "/etc/wsl.conf", Mode: 0o644, Content: "x\n"}}); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	tr := tar.NewReader(&buf)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Uid != 0 || h.Uname != "root" && h.Uname != "" {
			t.Errorf("%s owned by %d/%s", h.Name, h.Uid, h.Uname)
		}
		names = append(names, h.Name)
	}
	got := strings.Join(names, ",")
	want := "opt/knoll-engine/bin/runsc,opt/knoll-engine/bin/gvisor-bin/,opt/knoll-engine/bin/gvisor-bin/gvisor_sentry,etc/wsl.conf"
	if got != want {
		t.Fatalf("members\n got %s\nwant %s", got, want)
	}
}
