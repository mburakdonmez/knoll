package nodeapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

func TestParseRange(t *testing.T) {
	type res struct {
		off, n int64
		ok     bool
		err    bool
	}
	tests := map[string]res{
		"bytes=0-99":      {0, 100, true, false},
		"bytes=10-":       {10, 990, true, false},
		"bytes=-100":      {900, 100, true, false},
		"bytes=-5000":     {0, 1000, true, false},
		"bytes=990-5000":  {990, 10, true, false},
		"bytes=1000-":     {0, 0, false, true},
		"bytes=-0":        {0, 0, false, true},
		"bytes=5-2":       {0, 0, false, false},
		"bytes=0-1,5-6":   {0, 0, false, false},
		"items=0-1":       {0, 0, false, false},
		"bytes=x-1":       {0, 0, false, false},
		"bytes= 0-0":      {0, 1, true, false},
		"bytes=999-999":   {999, 1, true, false},
		"bytes=1000-1000": {0, 0, false, true},
	}
	for h, want := range tests {
		off, n, ok, err := parseRange(h, 1000)
		if off != want.off || n != want.n || ok != want.ok || (err != nil) != want.err {
			t.Errorf("parseRange(%q) = %d %d %v %v", h, off, n, ok, err)
		}
	}
	if _, _, _, err := parseRange("bytes=0-", 0); err == nil {
		t.Error("any range of an empty file is not satisfiable")
	}
}

func TestAsRoot(t *testing.T) {
	for q, want := range map[string]int{"": 0, "?as=root": 1, "?as=knoll": -1, "?as=": -1} {
		got, err := asRoot(httptest.NewRequest("GET", "/x"+q, nil))
		switch {
		case want < 0 && err == nil, want >= 0 && err != nil, want == 1 && !got, want == 0 && got:
			t.Errorf("%q: %v %v", q, got, err)
		}
	}
}

// fsRoutes answers bad input before it calls the runner, so a nil runner works.
func TestFSRoutingErrors(t *testing.T) {
	h := New(nil)
	const b = "/api/v1/dens/0123456789ab"
	tests := []struct {
		method, path, body string
		status             int
	}{
		{"POST", b + "/fs/list", "", 405},
		{"GET", b + "/fs/mkdir", "", 405},
		{"DELETE", b + "/fs/archive", "", 405},
		{"GET", b + "/fs/nope", "", 404},
		{"GET", b + "/fs/list?as=admin", "", 400},
		{"POST", b + "/fs/mkdir", "{", 400},
		{"POST", b + "/fs/move", "", 400},
		{"GET", b + "/fs/archive?path=/x&format=rar", "", 400},
		{"GET", b + "/fs/archive", "", 400},
		{"GET", b + "/fs/archive?path=/a/x&path=/b/y", "", 400},
		{"PUT", b + "/files?path=/x&if_mtime=yesterday", "", 400},
		{"GET", b + "/files?path=/x&as=nobody", "", 400},
	}
	for _, tt := range tests {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)))
		if rec.Code != tt.status {
			t.Errorf("%s %s: %d %s, want %d", tt.method, tt.path, rec.Code, rec.Body.String(), tt.status)
		}
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", b+"/fs/archive?path=/x", strings.NewReader(""))
	req.ContentLength = maxFileBody + 1
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized archive: %d", rec.Code)
	}
}

// testTar is a tar as the fs tar script makes it: names start with "./".
func testTar(t *testing.T) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mt := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for _, h := range []*tar.Header{
		{Typeflag: tar.TypeDir, Name: "./proj/", Mode: 0o755, ModTime: mt},
		{Typeflag: tar.TypeReg, Name: "./proj/a b.txt", Mode: 0o640, Size: 5, ModTime: mt},
		{Typeflag: tar.TypeSymlink, Name: "./proj/ln", Linkname: "a b.txt", Mode: 0o777, ModTime: mt},
		{Typeflag: tar.TypeLink, Name: "./proj/hard", Linkname: "./proj/a b.txt", ModTime: mt},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			_, _ = tw.Write([]byte("hello"))
		}
	}
	tw.Close()
	return buf.Bytes()
}

func convert(t *testing.T, conv func(io.Writer) archiveWriter, warning string) []byte {
	t.Helper()
	var out bytes.Buffer
	src := bytes.NewReader(append(testTar(t), make([]byte, 10240)...))
	tr := tar.NewReader(src)
	first, err := tr.Next()
	if err != nil {
		t.Fatal(err)
	}
	warn := make(chan string, 1)
	warn <- warning
	if err := convertArchive(conv(&out), tr, first, src, warn); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestConvertTarGz(t *testing.T) {
	data := convert(t, func(w io.Writer) archiveWriter { return newTarGzConv(w) }, "tar: ./proj/secret: Permission denied")
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var got []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		got = append(got, h.Name+"|"+h.Linkname+"|"+string(body))
	}
	want := []string{"proj/||", "proj/a b.txt||hello", "proj/ln|a b.txt|", "proj/hard|proj/a b.txt|",
		archiveErrorsName + "||Knoll could not read some files:\ntar: ./proj/secret: Permission denied\n"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("members\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestConvertZip(t *testing.T) {
	data := convert(t, func(w io.Writer) archiveWriter { return newZipConv(w) }, "")
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(rc)
		rc.Close()
		got = append(got, f.Name+"|"+f.Mode().String()+"|"+string(body))
	}
	want := []string{"proj/|drwxr-xr-x|", "proj/a b.txt|-rw-r-----|hello", "proj/ln|Lrwxrwxrwx|a b.txt"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("zip\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestModifiedIs412(t *testing.T) {
	a := &api{}
	rec := httptest.NewRecorder()
	a.fail(rec, httptest.NewRequest("PUT", "/x", nil), &runner.Error{Code: model.ErrConflict, Detail: model.DetailModified, Message: "changed"})
	if rec.Code != http.StatusPreconditionFailed || errorBody(t, rec).Detail != model.DetailModified {
		t.Fatalf("modified: %d %s", rec.Code, rec.Body.String())
	}
}
