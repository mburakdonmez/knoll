package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

var recID = regexp.MustCompile(`rec_[0-9a-f]{12}`)

func TestScreenshotRemote(t *testing.T) {
	hub := newHub(t)
	dir := apiclienttest.RecordDefaultFolder + "/shots"
	r := run(t, hub, "", "screenshot", "desk", "--remote", dir)
	if r.err != nil || !strings.HasPrefix(r.stdout, "Saved on node laptop: "+dir+"/desk-") || !strings.HasSuffix(r.stdout, ".png\n") {
		t.Fatalf("screenshot --remote: %+v", r)
	}
	if saves := hub.ScreenshotSaves(); len(saves) != 1 || saves[0].Dir != dir {
		t.Fatalf("saves %+v", saves)
	}
	r = run(t, hub, "", "--json", "screenshot", "desk", "--remote", dir)
	if r.err != nil || !strings.Contains(r.stdout, `"path": "`+dir+`/desk-`) {
		t.Fatalf("screenshot --remote --json: %+v", r)
	}
	if r = run(t, hub, "", "screenshot", "desk", "--remote", ""); r.err == nil || !strings.Contains(r.err.Error(), "--remote needs a folder") {
		t.Fatalf("--remote '': %+v", r)
	}
	if r = run(t, hub, "", "screenshot", "desk", "--remote", dir, "-o", "x.png"); r.err == nil {
		t.Fatal("-o with --remote must fail")
	}
}

func TestRecordForbiddenFolder(t *testing.T) {
	hub := newHub(t)
	hub.SetRecordFolders([]string{"/data/videos"})
	for _, args := range [][]string{{"screenshot", "desk", "--remote", "/etc"}, {"record", "desk", "--remote", "/etc"}} {
		r := run(t, hub, "", args...)
		if r.err == nil {
			t.Fatalf("%v must fail", args)
		}
		msg := r.err.Error()
		for _, want := range []string{"forbidden", "Node laptop writes only into " + apiclienttest.RecordDefaultFolder + ", /data/videos"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%v: %q has no %q", args, msg, want)
			}
		}
	}
	if len(hub.RecordingRequests()) != 0 {
		t.Fatal("no recording may start")
	}
}

func TestRecordOnNode(t *testing.T) {
	hub := newHub(t)
	r := run(t, hub, "", "record", "desk", "--name", "demo", "--fps", "10", "--format", "webm", "--scale", "0.5", "--max-duration", "10m", "--max-size", "500MB")
	if r.err != nil || !strings.Contains(r.stdout, "on node laptop: "+apiclienttest.RecordDefaultFolder+"/desk/demo.webm") || !strings.Contains(r.stdout, "knoll den record stop desk rec_") {
		t.Fatalf("record: %+v", r)
	}
	req := hub.RecordingRequests()[0]
	if req.Dir != "" || req.Name != "demo" || req.FPS != 10 || req.Format != "webm" || req.Scale != 0.5 || req.MaxDurationSec != 600 || req.MaxBytes != 500<<20 {
		t.Fatalf("request %+v", req)
	}
	r = run(t, hub, "", "--json", "record", "desk", "--remote", apiclienttest.RecordDefaultFolder+"/x")
	if r.err != nil || !strings.Contains(r.stdout, `"where": "node"`) || hub.RecordingRequests()[1].Dir != apiclienttest.RecordDefaultFolder+"/x" {
		t.Fatalf("record --remote --json: %+v", r)
	}
	for _, bad := range [][]string{{"--fps", "31"}, {"--format", "avi"}, {"--scale", "0.1"}, {"--max-size", "lots"}, {"--remote", ""}, {"--local", "a", "--remote", "/b"}} {
		if r = run(t, hub, "", append([]string{"record", "desk"}, bad...)...); r.err == nil {
			t.Errorf("record %v must fail", bad)
		}
	}
	if r = run(t, hub, "", "record", "dev"); r.err == nil || !strings.Contains(r.err.Error(), "no display") {
		t.Fatalf("shell den: %+v", r)
	}
}

func TestRecordLocalWithLocalHub(t *testing.T) {
	hub := newHub(t)
	dir := tempDir(t)
	r := run(t, hub, "", "record", "desk", "--local", dir, "--name", "clip")
	if r.err != nil || !strings.Contains(r.stdout, "on this machine: "+filepath.Join(dir, "clip.mp4")) {
		t.Fatalf("record --local: %+v", r)
	}
	req := hub.LocalRecordingRequests()[0]
	if req.Node != "n1" || req.Den != "bbbbbbbbbbbb" || req.Path != filepath.Join(dir, "clip.mp4") || req.FPS != 15 || req.Format != "mp4" {
		t.Fatalf("request %+v", req)
	}
	file := filepath.Join(dir, "sub", "x.webm")
	if r = run(t, hub, "", "record", "desk", "--local", file, "--format", "webm"); r.err != nil || hub.LocalRecordingRequests()[1].Path != file {
		t.Fatalf("record --local file: %+v", r)
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the local hub writes the file, not the CLI")
	}
}

// relayHub is a hub that answers as a relay for a session of ann: no local hub.
func relayHub(t *testing.T) (*apiclienttest.Hub, string) {
	t.Helper()
	hub := apiclienttest.New(t, "tok")
	hub.AddUser("ann@example.com", "pw")
	team := hub.AddTeam("acme", "ann@example.com")
	hub.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team, TeamName: "acme"})
	hub.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	return hub, hub.Session("ann@example.com")
}

// checkStopped checks that a streamed file holds whole boxes and ends with the last frames.
func checkStopped(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	chunk, last := apiclienttest.StreamChunk("mp4"), apiclienttest.StreamLast("mp4")
	if err != nil || !strings.HasPrefix(string(data), string(chunk)) || !strings.HasSuffix(string(data), string(last)) || (len(data)-len(last))%len(chunk) != 0 {
		t.Fatalf("file %q %v", data, err)
	}
}

func TestRecordLocalStreamsWithoutLocalHub(t *testing.T) {
	hub, session := relayHub(t)
	dir := tempDir(t)
	r := run(t, hub, "", "--token", session, "record", "desk", "--local", dir+"/", "--name", "s", "--max-size", "30B")
	want := filepath.Join(dir, "s.mp4")
	if r.err != nil || !strings.HasPrefix(r.stdout, "Saved "+want+" (") || !strings.Contains(r.stderr, "Press Ctrl-C to stop") {
		t.Fatalf("stream: %+v", r)
	}
	checkStopped(t, want)
	if hub.Streams() != 1 || len(hub.LocalRecordingRequests()) != 0 {
		t.Fatalf("streams %d, local requests %d", hub.Streams(), len(hub.LocalRecordingRequests()))
	}
	if stops := hub.StreamStops(); len(stops) != 1 || !recID.MatchString(stops[0]) {
		t.Fatalf("a limit must stop the stream on the node: %v", stops)
	}
	// A second recording with the same name gets a suffix.
	r = run(t, hub, "", "--token", session, "--json", "record", "desk", "--local", want, "--max-duration", "1s")
	if r.err != nil || !strings.Contains(r.stdout, filepath.Join(dir, "s-1.mp4")) || !strings.Contains(r.stdout, `"stop_reason": "max_duration"`) {
		t.Fatalf("second stream: %+v", r)
	}
	checkStopped(t, filepath.Join(dir, "s-1.mp4"))
	if len(hub.StreamStops()) != 2 {
		t.Fatalf("stops %v", hub.StreamStops())
	}
}

func TestRecordStreamCtrlCStopsOnNode(t *testing.T) {
	hub, session := relayHub(t)
	cli = clientFlags{json: true}
	t.Cleanup(func() { cli = clientFlags{} })
	c := apiclient.New(hub.URL(), session)
	n, b, err := c.FindDen(context.Background(), "", "desk", apiclient.EffectOther)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	file := filepath.Join(tempDir(t), "c.mp4")
	if err := recordStream(ctx, cmd, c, n, b, file, model.RecordOptions{Format: "mp4", FPS: 15, Scale: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"stop_reason": "user"`) || len(hub.StreamStops()) != 1 {
		t.Fatalf("ctrl-c: %s, stops %v", out.String(), hub.StreamStops())
	}
	checkStopped(t, file)
}

func TestRecordLsStopRmDownload(t *testing.T) {
	hub := newHub(t)
	r := run(t, hub, "", "record", "desk", "--name", "n")
	nodeRec := recID.FindString(r.stdout)
	r = run(t, hub, "", "record", "desk", "--local", tempDir(t))
	localRec := recID.FindString(r.stdout)
	if nodeRec == "" || localRec == "" || nodeRec == localRec {
		t.Fatalf("ids %q %q", nodeRec, localRec)
	}

	r = run(t, hub, "", "record", "ls", "desk")
	if r.err != nil || !strings.Contains(r.stdout, "ID") || !strings.Contains(r.stdout, nodeRec) || !strings.Contains(r.stdout, localRec) || !strings.Contains(r.stdout, "this machine") {
		t.Fatalf("ls: %+v", r)
	}
	r = run(t, hub, "", "--json", "record", "ls", "desk")
	if r.err != nil || strings.Count(r.stdout, `"id": "rec_`) != 2 {
		t.Fatalf("ls --json: %+v", r)
	}

	if r = run(t, hub, "", "record", "rm", "desk", nodeRec); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("rm without --yes: %+v", r)
	}
	if r = run(t, hub, "", "record", "rm", "desk", nodeRec, "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "Stop it first") {
		t.Fatalf("rm while running: %+v", r)
	}

	for _, id := range []string{nodeRec, localRec} {
		if r = run(t, hub, "", "record", "stop", "desk", id); r.err != nil || !strings.HasPrefix(r.stdout, "Stopped "+id) {
			t.Fatalf("stop %s: %+v", id, r)
		}
	}
	if hub.Recordings("bbbbbbbbbbbb")[0].State != model.RecordingDone || hub.LocalRecordings()[0].State != model.RecordingDone {
		t.Fatal("both recordings must be done")
	}

	out := filepath.Join(tempDir(t), "got.mp4")
	if r = run(t, hub, "", "record", "download", "desk", nodeRec, "-o", out); r.err != nil || !strings.HasPrefix(r.stdout, "Saved "+out) {
		t.Fatalf("download: %+v", r)
	}
	if data, _ := os.ReadFile(out); string(data) != string(apiclienttest.RecordingContent(nodeRec, 1)) {
		t.Fatalf("downloaded %q", data)
	}
	if r = run(t, hub, "", "record", "download", "desk", nodeRec, "--part", "2"); r.err == nil || !strings.Contains(r.err.Error(), "1 part") {
		t.Fatalf("download part 2: %+v", r)
	}
	if r = run(t, hub, "", "record", "download", "desk", localRec); r.err == nil || !strings.Contains(r.err.Error(), "is on this machine") {
		t.Fatalf("download of a local recording: %+v", r)
	}

	for _, id := range []string{nodeRec, localRec} {
		if r = run(t, hub, "", "record", "rm", "desk", id, "-y"); r.err != nil || r.stdout != "Deleted "+id+"\n" {
			t.Fatalf("rm %s: %+v", id, r)
		}
	}
	if len(hub.Recordings("bbbbbbbbbbbb")) != 0 || len(hub.LocalRecordings()) != 0 {
		t.Fatal("recordings must be gone")
	}
}

func TestRecordNeedsUpgrade(t *testing.T) {
	hub := newHub(t)
	hub.SetNodeVersion("n1", "0.2.3")
	for _, args := range [][]string{
		{"record", "desk"},
		{"record", "ls", "desk"},
		{"screenshot", "desk", "--remote", apiclienttest.RecordDefaultFolder},
	} {
		r := run(t, hub, "", args...)
		if r.err == nil || !strings.Contains(r.err.Error(), "node laptop runs Knoll v0.2.3; record needs Knoll v0.2.4 or newer") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if r := run(t, hub, "", "screenshot", "desk", "-o", filepath.Join(tempDir(t), "s.png")); r.err != nil {
		t.Fatalf("a plain screenshot works on an old node: %+v", r)
	}
}

func TestRecordViewerForbidden(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddUser("ann@example.com", "pw")
	hub.AddUser("vic@example.com", "pw")
	team := hub.AddTeam("acme", "ann@example.com")
	hub.AddMember(team, "vic@example.com", model.RoleViewer)
	hub.AddNode(model.NodeSummary{ID: "n9", Name: "server", Online: true, TeamID: team})
	hub.AddDen("n9", model.Den{ID: "cccccccccccc", Name: "desk", Kind: model.KindDesktop, State: model.StateRunning})
	r := run(t, hub, "", "--token", hub.Session("vic@example.com"), "record", "desk")
	if r.err == nil || !strings.Contains(r.err.Error(), "forbidden") {
		t.Fatalf("viewer: %+v", r)
	}
}

func TestParseSize(t *testing.T) {
	good := map[string]int64{"": 0, "30": 30, "30B": 30, "2k": 2048, "500MB": 500 << 20, "1.5GiB": 3 << 29}
	for in, want := range good {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"lots", "-1", "0", "2x"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) must fail", in)
		}
	}
}
