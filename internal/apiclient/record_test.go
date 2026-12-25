package apiclient_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Ids of the dens of recordHub.
const (
	deskID = "dddddddddddd"
	shID   = "eeeeeeeeeeee"
)

func recordHub(t *testing.T) (*apiclienttest.Hub, *apiclient.Client) {
	t.Helper()
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Local: true, Online: true})
	hub.AddDen("n1", model.Den{ID: deskID, Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	hub.AddDen("n1", model.Den{ID: shID, Name: "sh", Kind: model.KindShell, State: model.StateRunning})
	return hub, apiclient.New(hub.URL(), "tok")
}

func TestNodeRecordings(t *testing.T) {
	_, c := recordHub(t)
	ctx := ctx(t)

	rec, err := c.StartRecording(ctx, "n1", deskID, model.RecordingRequest{Name: "demo", RecordOptions: model.RecordOptions{FPS: 10}})
	if err != nil || rec.State != model.RecordingRunning || rec.Path != apiclienttest.RecordDefaultFolder+"/desk/demo.mp4" || rec.FPS != 10 {
		t.Fatalf("start: %+v %v", rec, err)
	}
	if b, _ := c.Den(ctx, "n1", deskID); !b.Recording {
		t.Fatal("den.recording must be true while a recording runs")
	}
	if err := c.DeleteRecording(ctx, "n1", deskID, rec.ID); !apiclient.IsConflict(err) {
		t.Fatalf("delete while running: %v", err)
	}
	stopped, err := c.StopRecording(ctx, "n1", deskID, rec.ID)
	if err != nil || stopped.State != model.RecordingDone || stopped.StopReason != model.StopUser || stopped.Bytes == 0 {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	got, err := c.Recording(ctx, "n1", deskID, rec.ID)
	if err != nil || got.State != model.RecordingDone {
		t.Fatalf("get: %+v %v", got, err)
	}
	r, err := c.RecordingFile(ctx, "n1", deskID, rec.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(r)
	r.Close()
	if string(data) != string(apiclienttest.RecordingContent(rec.ID, 1)) {
		t.Fatalf("file %q", data)
	}
	if _, err := c.RecordingFile(ctx, "n1", deskID, rec.ID, 2); !apiclient.IsNotFound(err) {
		t.Fatalf("missing part: %v", err)
	}
	if list, err := c.Recordings(ctx, "n1", deskID); err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := c.DeleteRecording(ctx, "n1", deskID, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartRecording(ctx, "n1", shID, model.RecordingRequest{}); !apiclient.IsConflict(err) {
		t.Fatalf("shell den: %v", err)
	}
	if _, err := c.StartRecording(ctx, "n1", deskID, model.RecordingRequest{RecordOptions: model.RecordOptions{FPS: 60}}); !apiclient.IsBadRequest(err) {
		t.Fatalf("fps 60: %v", err)
	}
}

func TestRecordFoldersAndScreenshotSave(t *testing.T) {
	_, c := recordHub(t)
	ctx := ctx(t)

	if _, err := c.SaveScreenshot(ctx, "n1", deskID, model.ScreenshotSaveRequest{Dir: "/etc"}); !apiclient.IsForbidden(err) {
		t.Fatalf("outside the folders: %v", err)
	}
	f, err := c.SetRecordFolders(ctx, "n1", model.RecordFolders{Allowed: []string{"/data/videos/"}})
	if err != nil || f.Default != apiclienttest.RecordDefaultFolder || len(f.Allowed) != 1 || f.Allowed[0] != "/data/videos" {
		t.Fatalf("set folders: %+v %v", f, err)
	}
	if _, err := c.SetRecordFolders(ctx, "n1", model.RecordFolders{Allowed: []string{"rel"}}); !apiclient.IsBadRequest(err) {
		t.Fatalf("relative folder: %v", err)
	}
	if f, err = c.RecordFolders(ctx, "n1"); err != nil || f.Allowed[0] != "/data/videos" {
		t.Fatalf("get folders: %+v %v", f, err)
	}
	saved, err := c.SaveScreenshot(ctx, "n1", deskID, model.ScreenshotSaveRequest{Dir: "/data/videos/a", Name: "shot"})
	if err != nil || saved.Path != "/data/videos/a/shot.png" || saved.Bytes == 0 {
		t.Fatalf("save: %+v %v", saved, err)
	}
	e, err := c.MkdirRecordFolder(ctx, "n1", deskID, "/data/videos/new")
	if err != nil || e.Name != "new" {
		t.Fatalf("mkdir: %+v %v", e, err)
	}
	list, err := c.ListRecordFolders(ctx, "n1", deskID, "/data/videos")
	if err != nil || len(list.Folders) != 1 || list.Folders[0].Path != "/data/videos/new" {
		t.Fatalf("list folders: %+v %v", list, err)
	}
	if roots, err := c.ListRecordFolders(ctx, "n1", deskID, ""); err != nil || len(roots.Roots) != 2 || roots.Default != apiclienttest.RecordDefaultFolder+"/desk" {
		t.Fatalf("roots: %+v %v", roots, err)
	}
}

func TestRecordStreamRunsUntilClosed(t *testing.T) {
	hub, c := recordHub(t)
	sctx, cancel := context.WithCancel(ctx(t))
	r, err := c.RecordStream(sctx, "n1", deskID, model.RecordOptions{Format: model.RecordFormatWebM, FPS: 5, Scale: 0.5}, "")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if n, err := io.ReadAtLeast(r, buf, 12); err != nil || !strings.HasPrefix(string(buf[:n]), "frame\n") {
		t.Fatalf("stream: %q %v", buf[:n], err)
	}
	cancel()
	_, _ = io.Copy(io.Discard, r)
	r.Close()
	if hub.Streams() != 1 {
		t.Fatalf("streams %d", hub.Streams())
	}
}

func TestStopStreamEndsWithEOF(t *testing.T) {
	hub, c := recordHub(t)
	ctx := ctx(t)
	if err := c.StopStream(ctx, "n1", deskID, "rec_000000000001"); !apiclient.IsNotFound(err) {
		t.Fatalf("stop of an unknown stream: %v", err)
	}
	r, err := c.RecordStream(ctx, "n1", deskID, model.RecordOptions{}, "rec_000000000001")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := io.ReadFull(r, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	if err := c.StopStream(ctx, "n1", deskID, "rec_000000000001"); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(r)
	last := apiclienttest.StreamLast(model.RecordFormatMP4)
	if err != nil || !strings.HasSuffix(string(rest), string(last)) {
		t.Fatalf("after stop: %q %v", rest, err)
	}
	if stops := hub.StreamStops(); len(stops) != 1 || stops[0] != "rec_000000000001" {
		t.Fatalf("stops %v", stops)
	}
}

func TestLocalRecordings(t *testing.T) {
	hub, c := recordHub(t)
	ctx := ctx(t)

	if _, err := c.StartLocalRecording(ctx, model.LocalRecordingRequest{Node: "n1", Den: deskID, Path: "videos/a.mp4"}); !apiclient.IsBadRequest(err) {
		t.Fatalf("relative path: %v", err)
	}
	rec, err := c.StartLocalRecording(ctx, model.LocalRecordingRequest{Node: "n1", Den: deskID, Path: "~/clips/"})
	if err != nil || rec.Where != model.RecordLocal || !strings.HasPrefix(rec.Path, apiclienttest.LocalHome+"/clips/desk-") {
		t.Fatalf("start: %+v %v", rec, err)
	}
	if list, err := c.LocalRecordings(ctx); err != nil || len(list) != 1 || list[0].ID != rec.ID {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := c.RevealLocalRecording(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteLocalRecording(ctx, rec.ID); !apiclient.IsConflict(err) {
		t.Fatalf("delete while running: %v", err)
	}
	if stopped, err := c.StopLocalRecording(ctx, rec.ID); err != nil || stopped.State != model.RecordingDone {
		t.Fatalf("stop: %+v %v", stopped, err)
	}
	if err := c.DeleteLocalRecording(ctx, rec.ID); err != nil || len(hub.LocalRecordings()) != 0 {
		t.Fatalf("delete: %v", err)
	}
	shot, err := c.LocalScreenshot(ctx, model.LocalScreenshotRequest{Node: "n1", Den: deskID, Path: "/tmp/s.png"})
	if err != nil || shot.Path != "/tmp/s.png" {
		t.Fatalf("screenshot: %+v %v", shot, err)
	}
	node, _ := c.StartRecording(ctx, "n1", deskID, model.RecordingRequest{Name: "n"})
	_, _ = c.StopRecording(ctx, "n1", deskID, node.ID)
	dl, err := c.LocalDownload(ctx, model.LocalDownloadRequest{Node: "n1", Den: deskID, Recording: node.ID})
	if err != nil || dl.Path != apiclienttest.LocalDefaultFolder+"/n.mp4" {
		t.Fatalf("download: %+v %v", dl, err)
	}
	if f, err := c.LocalFolders(ctx, ""); err != nil || f.Default != apiclienttest.LocalDefaultFolder {
		t.Fatalf("folders: %+v %v", f, err)
	}
}

func TestRecordOnOldNodeNeedsUpgrade(t *testing.T) {
	hub, c := recordHub(t)
	hub.SetNodeVersion("n1", "0.2.3")
	ctx := ctx(t)
	calls := map[string]func() error{
		"start":      func() error { _, err := c.StartRecording(ctx, "n1", deskID, model.RecordingRequest{}); return err },
		"list":       func() error { _, err := c.Recordings(ctx, "n1", deskID); return err },
		"folders":    func() error { _, err := c.RecordFolders(ctx, "n1"); return err },
		"stream":     func() error { _, err := c.RecordStream(ctx, "n1", deskID, model.RecordOptions{}, ""); return err },
		"stop":       func() error { return c.StopStream(ctx, "n1", deskID, "rec_000000000001") },
		"screenshot": func() error { _, err := c.SaveScreenshot(ctx, "n1", deskID, model.ScreenshotSaveRequest{}); return err },
	}
	for name, call := range calls {
		err := call()
		if !apiclient.IsNeedsUpgrade(err) || !apiclient.IsNotFound(err) || !strings.Contains(err.Error(), "record needs Knoll v0.2.4") {
			t.Errorf("%s on 0.2.3: %v", name, err)
		}
	}
	// GET screenshot works on every node.
	if _, err := c.Screenshot(ctx, "n1", deskID); err != nil {
		t.Fatalf("thumbnail on an old node: %v", err)
	}
}

func TestRecordViewerForbidden(t *testing.T) {
	hub, _ := recordHub(t)
	hub.AddUser("ann@example.com", "pw")
	hub.AddUser("vic@example.com", "pw")
	team := hub.AddTeam("acme", "ann@example.com")
	hub.AddMember(team, "vic@example.com", model.RoleViewer)
	c := apiclient.New(hub.URL(), hub.Session("vic@example.com")).WithTeam(team)
	ctx := ctx(t)
	if _, err := c.StartRecording(ctx, "n1", deskID, model.RecordingRequest{}); !apiclient.IsForbidden(err) {
		t.Fatalf("viewer start: %v", err)
	}
	if _, err := c.SaveScreenshot(ctx, "n1", deskID, model.ScreenshotSaveRequest{}); !apiclient.IsForbidden(err) {
		t.Fatalf("viewer screenshot save: %v", err)
	}
	if _, err := c.RecordStream(ctx, "n1", deskID, model.RecordOptions{}, ""); !apiclient.IsForbidden(err) {
		t.Fatalf("viewer stream: %v", err)
	}
}
