package runner_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/nodeapi"
	"github.com/mburakdonmez/knoll/internal/runner"
)

type actHarness struct {
	t    *testing.T
	r    *runner.Runner
	h    http.Handler
	link string
	hdr  http.Header
}

func newActHarness(t *testing.T) *actHarness {
	exec := func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error) {
		if opts.Stdout != nil {
			_, _ = opts.Stdout.Write([]byte("ok\n"))
		}
		return backend.ExecResult{}, nil
	}
	r := runner.NewFakeRunner(t, exec)
	return &actHarness{t: t, r: r, h: nodeapi.New(r)}
}

func (a *actHarness) call(method, path string, body any, out any) int {
	a.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "127.0.0.1:5000"
	for k, v := range a.hdr {
		req.Header[k] = v
	}
	if a.link != "" {
		req = req.WithContext(runner.WithLink(req.Context(), a.link))
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if out != nil && rec.Code < 300 {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			a.t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body.String())
		}
	}
	return rec.Code
}

func (a *actHarness) events(id string, query string) []model.ActivityEvent {
	a.t.Helper()
	a.r.Activity().Flush()
	var page model.ActivityPage
	if code := a.call("GET", "/api/v1/dens/"+id+"/activity?limit=1000&detailed=1"+query, nil, &page); code != 200 {
		a.t.Fatalf("activity: %d", code)
	}
	return page.Events
}

// one returns the only entry with action, and fails on none or more.
func (a *actHarness) one(id, action string) model.ActivityEvent {
	a.t.Helper()
	var got []model.ActivityEvent
	for _, e := range a.events(id, "") {
		if e.Action == action {
			got = append(got, e)
		}
	}
	if len(got) != 1 {
		a.t.Fatalf("%s: %d entries, want 1", action, len(got))
	}
	return got[0]
}

func (a *actHarness) create(req model.CreateDenRequest) model.Den {
	a.t.Helper()
	var b model.Den
	if code := a.call("POST", "/api/v1/dens", req, &b); code != 201 {
		a.t.Fatalf("create: %d", code)
	}
	runner.WaitState(a.t, a.r, b.ID, model.StateRunning)
	return b
}

func TestActivityEventCoverageLocal(t *testing.T) {
	a := newActHarness(t)
	a.hdr = http.Header{model.HeaderClient: {"cli"}}
	b := a.create(model.CreateDenRequest{Kind: model.KindShell, Name: "audit"})
	id := b.ID
	p := "/api/v1/dens/" + id

	e := a.one(id, "den.create")
	if e.Actor.Kind != model.ActorLocal || e.Actor.Label != "CLI (local)" || e.Via != "local" || e.IP != "127.0.0.1" || e.Group != model.ActivityGroupLifecycle {
		t.Fatalf("create entry %+v", e)
	}
	if e.Details["image"] == "" || e.Target != "audit" {
		t.Fatalf("create details %+v", e)
	}
	if s := a.one(id, "den.state"); s.Actor.Kind != model.ActorNode || s.Via != "node" {
		t.Fatalf("provision entry %+v", s)
	}

	a.call("POST", p+"/exec", model.ExecRequest{Cmd: []string{"echo", "hi there"}, Stdin: "secret"}, nil)
	e = a.one(id, "exec.run")
	if e.Target != `echo "hi there"` || e.Details["exit_code"] != float64(0) || e.Details["stdin_bytes"] != nil {
		t.Fatalf("exec entry %+v", e)
	}

	a.call("POST", p+"/stop", nil, nil)
	a.call("POST", p+"/start", nil, nil)
	a.one(id, "den.stop")
	a.one(id, "den.start")

	a.call("POST", p+"/fs/mkdir", model.MkdirRequest{Path: "/home/knoll/new"}, nil)
	a.call("POST", p+"/fs/move", model.MoveRequest{From: "/a", To: "/b"}, nil)
	a.call("POST", p+"/fs/copy", model.MoveRequest{From: "/a", To: "/c"}, nil)
	a.call("POST", p+"/fs/delete", model.DeleteRequest{Paths: []string{"/b"}}, nil)
	a.call("POST", p+"/fs/chmod", model.ChmodRequest{Path: "/c", Mode: "644"}, nil)
	a.call("GET", p+"/fs/list?path=/", nil, nil)
	for _, act := range []string{"file.mkdir", "file.move", "file.copy", "file.delete", "file.chmod"} {
		if e := a.one(id, act); e.Group != model.ActivityGroupFiles || e.Target == "" {
			t.Fatalf("%s entry %+v", act, e)
		}
	}

	a.call("PUT", p+"/ports/8000", model.PortRequest{}, nil)
	a.call("PUT", p+"/ports/8000", model.PortRequest{Enabled: new(false)}, nil)
	a.call("DELETE", p+"/ports/8000", nil, nil)
	if e := a.one(id, "port.enable"); e.Details["port"] != float64(8000) {
		t.Fatalf("port entry %+v", e)
	}
	a.one(id, "port.disable")
	a.one(id, "port.delete")

	if code := a.call("POST", p+"/activity/events", model.ActivityReport{Action: "forward.start", Target: "8000",
		Details: map[string]any{"local_port": 18000, "remote_port": 8000}}, nil); code != 204 {
		t.Fatalf("report: %d", code)
	}
	if e := a.one(id, "forward.start"); e.Details["local_port"] != float64(18000) || e.Actor.Kind != model.ActorLocal ||
		e.Text != "Started the forward 127.0.0.1:18000 → port 8000" {
		t.Fatalf("report entry %+v", e)
	}
	if code := a.call("POST", p+"/activity/events", model.ActivityReport{Action: "den.tags",
		Details: map[string]any{"before": []string{}, "after": []string{"prod", "gpu"}}}, nil); code != 204 {
		t.Fatalf("tags report: %d", code)
	}
	if e := a.one(id, "den.tags"); e.Text != "Set the tags: prod, gpu" {
		t.Fatalf("tags entry text %q", e.Text)
	}
	if code := a.call("POST", p+"/activity/events", model.ActivityReport{Action: "exec.run"}, nil); code != 400 {
		t.Fatalf("report of a node action: %d", code)
	}

	// Lists and stats are not logged.
	for _, e := range a.events(id, "") {
		if strings.HasPrefix(e.Action, "file.list") || e.Action == "file.stat" {
			t.Fatalf("read logged: %+v", e)
		}
	}

	if code := a.call("DELETE", p, nil, nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	a.one(id, "den.delete")
	var st model.ActivityStatus
	if code := a.call("GET", p+"/activity/status", nil, &st); code != 200 || st.DeletedAt == nil {
		t.Fatalf("status of a deleted den: %d %+v", code, st)
	}
	var v model.ActivityVerify
	if a.call("GET", p+"/activity/verify", nil, &v); !v.OK {
		t.Fatalf("verify %+v", v)
	}
}

func TestActivityRelayActorAndScope(t *testing.T) {
	a := newActHarness(t)
	a.link = "link-1"
	a.hdr = http.Header{}
	for k, v := range map[string]string{
		"X-Knoll-User": "u1", model.HeaderUserEmail: "ana@example.com", model.HeaderTokenName: "deploy",
		model.HeaderClientIP: "203.0.113.9", model.HeaderRequestID: "req-1", model.HeaderRelayHost: "relay.example.com",
		model.HeaderClient: "mcp", model.HeaderAgent: "Claude-Code",
	} {
		a.hdr.Set(k, v)
	}
	b := a.create(model.CreateDenRequest{Kind: model.KindShell})
	e := a.one(b.ID, "den.create")
	want := model.ActivityActor{Kind: model.ActorUser, ID: "u1", Email: "ana@example.com", Token: "deploy", Client: "mcp", Agent: "claude-code",
		Label: "agent:claude-code via token deploy (ana@example.com)"}
	if e.Actor != want || e.Via != "relay" || e.Relay != "relay.example.com" || e.IP != "203.0.113.9" || e.RequestID != "req-1" {
		t.Fatalf("relay entry %+v", e)
	}
	// Another link sees no log.
	a.link = "link-2"
	if code := a.call("GET", "/api/v1/dens/"+b.ID+"/activity", nil, nil); code != 404 {
		t.Fatalf("other link: %d", code)
	}
	// A local call ignores relay headers.
	a.link = ""
	a.call("POST", "/api/v1/dens/"+b.ID+"/stop", nil, nil)
	if e := a.one(b.ID, "den.stop"); e.Actor.Kind != model.ActorLocal || e.Actor.Email != "" || e.Actor.Label != "agent:claude-code (local)" {
		t.Fatalf("local entry %+v", e)
	}
}

func TestActivityDetailedModeAPI(t *testing.T) {
	a := newActHarness(t)
	b := a.create(model.CreateDenRequest{Kind: model.KindDesktop, Activity: &model.ActivitySettings{Mode: model.ActivityDetailed}})
	p := "/api/v1/dens/" + b.ID
	if b.Activity != model.ActivityDetailed {
		t.Fatalf("create mode %q", b.Activity)
	}
	a.call("POST", p+"/input", model.InputRequest{Action: model.InputType, Text: "hunter2"}, nil)
	e := a.one(b.ID, "input.api")
	if !e.Detailed || e.Details["text"] != "hunter2" {
		t.Fatalf("input entry %+v", e)
	}
	a.call("POST", p+"/exec", model.ExecRequest{Shell: "cat", Stdin: "12345"}, nil)
	if e := a.one(b.ID, "exec.run"); e.Details["stdin_bytes"] != float64(5) {
		t.Fatalf("exec stdin %+v", e)
	}
	// Basic readers do not get detailed entries.
	var page model.ActivityPage
	a.call("GET", p+"/activity?limit=1000", nil, &page)
	for _, e := range page.Events {
		if e.Detailed {
			t.Fatalf("detailed entry without detailed=1: %+v", e)
		}
	}

	// The display: an RFB 3.8 client with security None types "ab" and clicks.
	srv := httptest.NewServer(a.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+p+"/vnc", &websocket.DialOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		t.Fatal(err)
	}
	msgs := [][]byte{[]byte("RFB 003.008\n"), {1}, {1}, key('a'), key('b'), pointer(1, 10, 20), pointer(0, 10, 20)}
	for _, m := range msgs {
		if err := c.Write(ctx, websocket.MessageBinary, m); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	c.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(3 * time.Second)
	for {
		var in []model.ActivityEvent
		for _, e := range a.events(b.ID, "") {
			if e.Action == "display.input" {
				in = append(in, e)
			}
		}
		if len(in) == 1 && in[0].Details["typed"] == "ab" && in[0].Details["clicks"] == float64(1) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("display input %+v", in)
		}
		time.Sleep(20 * time.Millisecond)
	}
	a.one(b.ID, "display.open")

	// Mode change by a caller writes an activity.mode entry.
	var st model.ActivityStatus
	basic := model.ActivityBasic
	if code := a.call("PUT", p+"/activity/settings", model.ActivitySettingsRequest{Mode: &basic}, &st); code != 200 || st.Settings.Mode != basic || st.Capturing {
		t.Fatalf("mode off: %d %+v", code, st)
	}
	if e := a.one(b.ID, "activity.mode"); e.Details["from"] != "detailed" || e.Details["to"] != "basic" {
		t.Fatalf("mode entry %+v", e)
	}

	// Export and delete.
	req := httptest.NewRequest("GET", p+"/activity/export?format=csv&detailed=1", nil)
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "-activity.csv") || !strings.HasPrefix(rec.Body.String(), "seq,time,group") {
		t.Fatalf("export %d %q", rec.Code, rec.Body.String()[:min(80, rec.Body.Len())])
	}
	if code := a.call("POST", p+"/activity/delete", model.ActivityDeleteRequest{Confirm: "wrong"}, nil); code != 400 {
		t.Fatalf("delete with a wrong name: %d", code)
	}
	if code := a.call("POST", p+"/activity/delete", model.ActivityDeleteRequest{Confirm: b.Name}, &st); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	evs := a.events(b.ID, "")
	for _, e := range evs {
		if e.Group != model.ActivityGroupLog {
			t.Fatalf("entry left after delete: %+v", e)
		}
	}
	a.one(b.ID, "activity.delete")
	a.one(b.ID, "activity.mode")
	var v model.ActivityVerify
	if a.call("GET", p+"/activity/verify", nil, &v); !v.OK {
		t.Fatalf("verify after delete %+v", v)
	}
}

// The log of a moved den has entries of its old team: only the local hub deletes it. A shorter retention also
// deletes entries, so the settings have the same rule.
func TestActivityDeleteAfterMove(t *testing.T) {
	a := newActHarness(t)
	a.link = "old"
	b := a.create(model.CreateDenRequest{Kind: model.KindShell})
	path, req := "/api/v1/dens/"+b.ID+"/activity/delete", model.ActivityDeleteRequest{Confirm: b.Name}
	if code := a.call("POST", path, req, nil); code != 200 {
		t.Fatalf("delete before the move = %d", code)
	}
	days := 1
	settings, retention := "/api/v1/dens/"+b.ID+"/activity/settings", model.ActivitySettingsRequest{BasicRetentionDays: &days}
	if code := a.call("PUT", settings, retention, nil); code != 200 {
		t.Fatalf("settings before the move = %d", code)
	}
	ctx := context.Background()
	if code := a.call("POST", "/api/v1/dens/"+b.ID+"/stop", nil, nil); code != 200 {
		t.Fatalf("stop = %d", code)
	}
	if n, err := a.r.MoveLinkDens(ctx, "old", "new"); err != nil || n != 1 {
		t.Fatalf("move = %d, %v", n, err)
	}
	a.link = "new"
	if code := a.call("POST", path, req, nil); code != 409 {
		t.Fatalf("delete through the new link = %d", code)
	}
	if code := a.call("PUT", settings, retention, nil); code != 409 {
		t.Fatalf("settings through the new link = %d", code)
	}
	a.link = ""
	a.one(b.ID, "den.stop")
	if code := a.call("PUT", settings, retention, nil); code != 200 {
		t.Fatalf("settings on the local hub = %d", code)
	}
	if code := a.call("POST", path, req, nil); code != 200 {
		t.Fatalf("delete on the local hub = %d", code)
	}
}

// A recording that ends by itself (a limit, the den stop) gets a node entry; a stop call has its own.
func TestActivityRecordingEndByNode(t *testing.T) {
	a := newActHarness(t)
	b := a.create(model.CreateDenRequest{Kind: model.KindShell})
	a.r.LogRecordingEnd(model.Recording{ID: "rec_1", DenID: b.ID, State: model.RecordingDone, StopReason: model.StopUser})
	a.r.LogRecordingEnd(model.Recording{ID: "rec_2", DenID: b.ID, State: model.RecordingRunning})
	a.r.LogRecordingEnd(model.Recording{ID: "rec_3", DenID: b.ID, State: model.RecordingDone, StopReason: model.StopMaxDuration, Bytes: 5})
	e := a.one(b.ID, "recording.stop")
	if e.Target != "rec_3" || e.Actor.Kind != model.ActorNode || e.Text != "The recording stopped at its time limit" || e.Details["reason"] != model.StopMaxDuration {
		t.Fatalf("recording end entry %+v", e)
	}
	a.r.LogRecordingEnd(model.Recording{ID: "rec_4", DenID: b.ID, State: model.RecordingFailed, Error: "encoder exited"})
	var failed int
	for _, e := range a.events(b.ID, "") {
		if e.Target == "rec_4" && e.Result == model.ActivityFailed && e.Error == "encoder exited" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("failed recording entries: %d", failed)
	}
}

func TestActivityFollow(t *testing.T) {
	a := newActHarness(t)
	b := a.create(model.CreateDenRequest{Kind: model.KindShell})
	a.r.Activity().Flush()
	var page model.ActivityPage
	a.call("GET", "/api/v1/dens/"+b.ID+"/activity", nil, &page)
	done := make(chan model.ActivityPage, 1)
	go func() {
		var p model.ActivityPage
		req := httptest.NewRequest("GET", "/api/v1/dens/"+b.ID+"/activity?wait=5&after="+itoa(page.Latest), nil)
		rec := httptest.NewRecorder()
		a.h.ServeHTTP(rec, req)
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		done <- p
	}()
	time.Sleep(50 * time.Millisecond)
	a.call("POST", "/api/v1/dens/"+b.ID+"/stop", nil, nil)
	select {
	case p := <-done:
		if len(p.Events) != 1 || p.Events[0].Action != "den.stop" {
			t.Fatalf("follow %+v", p.Events)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("long poll did not wake")
	}
}

func itoa(n int64) string { return strings.TrimSpace(string(must(json.Marshal(n)))) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func key(sym uint32) []byte {
	m := []byte{4, 1, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(m[4:], sym)
	return m
}

func pointer(mask byte, x, y int) []byte {
	m := []byte{5, mask, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(m[2:], uint16(x))
	binary.BigEndian.PutUint16(m[4:], uint16(y))
	return m
}
