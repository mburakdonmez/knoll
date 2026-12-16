package apiclient_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func fsHub(t *testing.T) (*apiclienttest.Hub, *apiclient.Client) {
	t.Helper()
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "box", Kind: model.KindShell, State: model.StateRunning})
	return hub, apiclient.New(hub.URL(), "tok")
}

func lastFSCall(t *testing.T, hub *apiclienttest.Hub) apiclienttest.FSCall {
	t.Helper()
	calls := hub.FSCalls()
	if len(calls) == 0 {
		t.Fatal("no file calls")
	}
	return calls[len(calls)-1]
}

func TestFileCalls(t *testing.T) {
	hub, c := fsHub(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/home/knoll/a.txt", []byte("hello"))
	hub.SetFile("n1", id, "/home/knoll/.rc", nil)

	list, err := c.ListFiles(ctx(t), "n1", id, "/home/knoll", false, false)
	if err != nil || list.Path != "/home/knoll" || len(list.Entries) != 1 || list.Entries[0].Name != "a.txt" || list.Entries[0].Size != 5 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if call := lastFSCall(t, hub); call.Endpoint != "fs/list" || call.Query.Encode() != "path=%2Fhome%2Fknoll" {
		t.Fatalf("list call %+v", call)
	}
	if list, err = c.ListFiles(ctx(t), "n1", id, "/home/knoll", true, true); err != nil || len(list.Entries) != 2 {
		t.Fatalf("list hidden: %+v %v", list, err)
	}
	if q := lastFSCall(t, hub).Query; q.Get("hidden") != "1" || q.Get("as") != model.AsRoot {
		t.Fatalf("list hidden as root query %v", q)
	}

	st, err := c.Mkdir(ctx(t), "n1", id, "/home/knoll/d", false)
	if err != nil || st.Type != model.FileTypeDir || st.Path != "/home/knoll/d" {
		t.Fatalf("mkdir: %+v %v", st, err)
	}
	if call := lastFSCall(t, hub); call.Method != "POST" || call.Body != `{"path":"/home/knoll/d"}` {
		t.Fatalf("mkdir call %+v", call)
	}
	if _, err := c.Mkdir(ctx(t), "n1", id, "/home/knoll/d", false); !apiclient.IsExists(err) || !apiclient.IsConflict(err) {
		t.Fatalf("mkdir twice: %v", err)
	}

	if st, err = c.CopyPath(ctx(t), "n1", id, model.MoveRequest{From: "/home/knoll/a.txt", To: "/home/knoll/d/a.txt"}, false); err != nil || st.Size != 5 {
		t.Fatalf("copy: %+v %v", st, err)
	}
	if call := lastFSCall(t, hub); call.Endpoint != "fs/copy" || call.Body != `{"from":"/home/knoll/a.txt","to":"/home/knoll/d/a.txt"}` {
		t.Fatalf("copy call %+v", call)
	}
	if _, err = c.MovePath(ctx(t), "n1", id, model.MoveRequest{From: "/home/knoll/a.txt", To: "/home/knoll/d/a.txt"}, false); !apiclient.IsExists(err) {
		t.Fatalf("move onto a file: %v", err)
	}
	if st, err = c.MovePath(ctx(t), "n1", id, model.MoveRequest{From: "/home/knoll/a.txt", To: "/home/knoll/d/a.txt", Overwrite: true}, true); err != nil || st.Path != "/home/knoll/d/a.txt" {
		t.Fatalf("move: %+v %v", st, err)
	}
	if call := lastFSCall(t, hub); call.Endpoint != "fs/move" || call.Query.Get("as") != "root" || !strings.Contains(call.Body, `"overwrite":true`) {
		t.Fatalf("move call %+v", call)
	}

	if st, err = c.Chmod(ctx(t), "n1", id, "/home/knoll/d/a.txt", "600", false); err != nil || st.Mode != "0600" {
		t.Fatalf("chmod: %+v %v", st, err)
	}
	if call := lastFSCall(t, hub); call.Body != `{"path":"/home/knoll/d/a.txt","mode":"600"}` {
		t.Fatalf("chmod call %+v", call)
	}
	if st, err = c.StatFile(ctx(t), "n1", id, "/home/knoll/d/a.txt", false); err != nil || st.Mode != "0600" || st.Type != model.FileTypeFile {
		t.Fatalf("stat: %+v %v", st, err)
	}
	du, err := c.DiskUsage(ctx(t), "n1", id, "/home/knoll", false)
	if err != nil || du.Bytes != 5 {
		t.Fatalf("du: %+v %v", du, err)
	}

	if err := c.DeletePaths(ctx(t), "n1", id, model.DeleteRequest{Paths: []string{"/home/knoll/d"}}, false); !apiclient.IsNotEmpty(err) {
		t.Fatalf("delete a full folder: %v", err)
	}
	if err := c.DeletePaths(ctx(t), "n1", id, model.DeleteRequest{Paths: []string{"/home/knoll/d"}, Recursive: true}, false); err != nil {
		t.Fatal(err)
	}
	if call := lastFSCall(t, hub); call.Endpoint != "fs/delete" || call.Body != `{"paths":["/home/knoll/d"],"recursive":true}` {
		t.Fatalf("delete call %+v", call)
	}
	if _, err := c.StatFile(ctx(t), "n1", id, "/home/knoll/d", false); !apiclient.IsNotFound(err) {
		t.Fatalf("stat after delete: %v", err)
	}
}

func TestFilePermissionAndAsRoot(t *testing.T) {
	hub, c := fsHub(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/root/key", []byte("k"))
	hub.SetRootOnly("n1", id, "/root")

	_, err := c.ReadFile(ctx(t), "n1", id, "/root/key", false)
	if !apiclient.IsPermission(err) || !apiclient.IsForbidden(err) {
		t.Fatalf("read as the den user: %v", err)
	}
	if apiclient.IsPermission(&apiclient.Error{Status: 403, Code: model.ErrForbidden}) {
		t.Fatal("a team rule is not a permission error")
	}
	got, err := c.ReadFile(ctx(t), "n1", id, "/root/key", true)
	if err != nil || string(got) != "k" {
		t.Fatalf("read as root: %q %v", got, err)
	}
	if err := c.WriteFile(ctx(t), "n1", id, "/root/new", strings.NewReader("n"), 1, true); err != nil {
		t.Fatal(err)
	}
	if q := lastFSCall(t, hub).Query; q.Get("as") != "root" || q.Get("path") != "/root/new" {
		t.Fatalf("write as root query %v", q)
	}
}

func TestFileRangeAndIfMTime(t *testing.T) {
	hub, c := fsHub(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/f", []byte("0123456789"))
	st, _ := hub.Stat("n1", id, "/f")

	fr, err := c.OpenFileRange(ctx(t), "n1", id, "/f", 2, 3, false)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(fr)
	fr.Close()
	if string(data) != "234" || !fr.Partial || fr.Size != 10 || !fr.MTime.Equal(st.MTime) {
		t.Fatalf("range: %q %+v", data, fr)
	}
	if fr, err = c.OpenFileRange(ctx(t), "n1", id, "/f", 7, -1, false); err != nil {
		t.Fatal(err)
	}
	data, _ = io.ReadAll(fr)
	fr.Close()
	if string(data) != "789" || fr.Size != 10 {
		t.Fatalf("open range: %q %+v", data, fr)
	}
	if fr, err = c.OpenFileRange(ctx(t), "n1", id, "/f", 0, -1, false); err != nil {
		t.Fatal(err)
	}
	data, _ = io.ReadAll(fr)
	fr.Close()
	if string(data) != "0123456789" || fr.Partial || fr.Size != 10 {
		t.Fatalf("whole file: %q %+v", data, fr)
	}

	mtime := st.MTime
	if err := c.WriteFileIf(ctx(t), "n1", id, "/f", strings.NewReader("new"), 3, &mtime, false); err != nil {
		t.Fatal(err)
	}
	if q := lastFSCall(t, hub).Query; q.Get("if_mtime") != mtime.Format(time.RFC3339Nano) {
		t.Fatalf("if_mtime query %v", q)
	}
	err = c.WriteFileIf(ctx(t), "n1", id, "/f", strings.NewReader("lost"), 4, &mtime, false)
	if !apiclient.IsModified(err) {
		t.Fatalf("write over a changed file: %v", err)
	}
	if e, ok := err.(*apiclient.Error); !ok || e.Status != http.StatusPreconditionFailed {
		t.Fatalf("status: %v", err)
	}
}

func TestArchives(t *testing.T) {
	hub, c := fsHub(t)
	const id = "aaaaaaaaaaaa"
	hub.SetFile("n1", id, "/w/proj/a.txt", []byte("alpha"))
	hub.SetFile("n1", id, "/w/proj/sub/b.txt", []byte("beta"))

	rc, name, err := c.OpenArchive(ctx(t), "n1", id, []string{"/w/proj"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	rc.Close()
	if name != "proj.tar.gz" {
		t.Fatalf("file name %q", name)
	}
	if q := lastFSCall(t, hub).Query; q.Get("format") != model.ArchiveTarGz || q.Get("path") != "/w/proj" {
		t.Fatalf("archive query %v", q)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, hdr.Name)
	}
	if strings.Join(names, ",") != "proj/,proj/a.txt,proj/sub/,proj/sub/b.txt" {
		t.Fatalf("members %v", names)
	}

	if err := c.PutArchive(ctx(t), "n1", id, "/copy", bytes.NewReader(raw), true); err != nil {
		t.Fatal(err)
	}
	if call := lastFSCall(t, hub); call.Method != "PUT" || call.Query.Get("path") != "/copy" || call.Query.Get("as") != "root" {
		t.Fatalf("put archive call %+v", call)
	}
	if got, ok := hub.File("n1", id, "/copy/proj/sub/b.txt"); !ok || string(got) != "beta" {
		t.Fatalf("unpacked: %q %v", got, ok)
	}
}

// TestFileRequestShape checks the exact URL, headers and bodies the client sends.
func TestFileRequestShape(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" range="+r.Header.Get("Range")+" "+string(body))
		switch {
		case strings.HasSuffix(r.URL.Path, "/fs/delete"):
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/files"):
			w.Write([]byte("x"))
		default:
			_ = json.NewEncoder(w).Encode(model.FileStat{Path: "/p"})
		}
	}))
	t.Cleanup(srv.Close)
	c := apiclient.New(srv.URL, "")
	_, _ = c.StatFile(ctx(t), "n 1", "b1", "/a b", true)
	_ = c.DeletePaths(ctx(t), "n1", "b1", model.DeleteRequest{Paths: []string{"/x"}}, false)
	if fr, err := c.OpenFileRange(ctx(t), "n1", "b1", "/f", 5, 10, false); err == nil {
		fr.Close()
	}
	want := []string{
		"GET /api/v1/nodes/n 1/api/v1/dens/b1/fs/stat?as=root&path=%2Fa+b range= ",
		`POST /api/v1/nodes/n1/api/v1/dens/b1/fs/delete? range= {"paths":["/x"]}`,
		"GET /api/v1/nodes/n1/api/v1/dens/b1/files?path=%2Ff range=bytes=5-14 ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
