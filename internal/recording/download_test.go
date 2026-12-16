package recording

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A fake node: the den, one file and an archive. paths records each request.
func fileNode(t *testing.T, paths *[]string) NodeDo {
	t.Helper()
	return func(ctx context.Context, method, node, path string) (*http.Response, error) {
		*paths = append(*paths, path)
		rec := httptest.NewRecorder()
		switch {
		case path == "/api/v1/dens/b1":
			rec.WriteString(`{"id":"b1","name":"desk"}`)
		case strings.HasPrefix(path, "/api/v1/dens/b1/files?"):
			rec.WriteString("pdf bytes")
		case strings.HasPrefix(path, "/api/v1/dens/b1/fs/archive?"):
			rec.WriteString("archive bytes")
		default:
			rec.WriteHeader(http.StatusNotFound)
			rec.WriteString(`{"error":{"code":"not_found","message":"no such path"}}`)
		}
		return rec.Result(), nil
	}
}

func TestDownloadFilesWritesTheChosenPath(t *testing.T) {
	var paths []string
	l := NewLocal(t.TempDir(), fileNode(t, &paths), nil)
	dir := t.TempDir()
	ctx := context.Background()

	// One file goes to the exact path the save dialog gave, and replaces a file there.
	dst := filepath.Join(dir, "DS160 - Confirmation Page.pdf")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, err := l.DownloadFiles(ctx, model.LocalFileDownloadRequest{Node: "n", Den: "b1", Paths: []string{"/home/knoll/DS160 - Confirmation Page.pdf"}, Path: dst})
	if err != nil || saved.Path != dst || saved.Bytes != int64(len("pdf bytes")) {
		t.Fatalf("file: %+v %v", saved, err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "pdf bytes" {
		t.Fatalf("content %q", b)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v", st.Mode())
	}

	// Two paths, as root: an archive.
	arch := filepath.Join(dir, "files.zip")
	if _, err := l.DownloadFiles(ctx, model.LocalFileDownloadRequest{Node: "n", Den: "b1", Paths: []string{"/a", "/b"}, Format: "zip", AsRoot: true, Path: arch}); err != nil {
		t.Fatal(err)
	}
	if got := paths[len(paths)-1]; got != "/api/v1/dens/b1/fs/archive?as=root&format=zip&path=%2Fa&path=%2Fb" {
		t.Fatalf("archive path %q", got)
	}

	// A node error leaves no file and no temp file.
	gone := filepath.Join(dir, "missing.txt")
	l2 := NewLocal(t.TempDir(), func(ctx context.Context, method, node, path string) (*http.Response, error) {
		if path == "/api/v1/dens/b1" {
			return fileNode(t, &paths)(ctx, method, node, path)
		}
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"not_found","message":"no such path"}}`))}, nil
	}, nil)
	if _, err := l2.DownloadFiles(ctx, model.LocalFileDownloadRequest{Node: "n", Den: "b1", Paths: []string{"/nope"}, Path: gone}); err == nil {
		t.Fatal("no error for a missing file")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "DS160 - Confirmation Page.pdf" && e.Name() != "files.zip" {
			t.Fatalf("left %s", e.Name())
		}
	}

	// A relative path or a folder is refused.
	for _, p := range []string{"rel.pdf", dir} {
		if _, err := l.DownloadFiles(ctx, model.LocalFileDownloadRequest{Node: "n", Den: "b1", Paths: []string{"/x"}, Path: p}); err == nil {
			t.Fatalf("%q accepted", p)
		}
	}
}

// A den archive holds /home/knoll and the environment of the den: only its owner can read the file.
func TestExportDenWritesAPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes")
	}
	l := NewLocal(t.TempDir(), func(ctx context.Context, method, node, path string) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if path != "/api/v1/dens/b1/export" {
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}
		rec.WriteString("archive bytes")
		return rec.Result(), nil
	}, nil)
	dst := filepath.Join(t.TempDir(), "dev.den.tar.zst")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, err := l.ExportDen(context.Background(), model.LocalDenExportRequest{Node: "n", Den: "b1", Path: dst})
	if err != nil || saved.Bytes != int64(len("archive bytes")) {
		t.Fatalf("export: %+v %v", saved, err)
	}
	if st, _ := os.Stat(dst); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", st.Mode().Perm())
	}
}
