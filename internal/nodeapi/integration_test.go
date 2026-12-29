//go:build integration

// Real-engine test, skipped without DOCKER_HOST. Env: KNOLL_TEST_RUNTIME, KNOLL_TEST_KINDS (shell,desktop), KNOLL_TEST_OUT.
package nodeapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

type client struct {
	t    *testing.T
	base string
}

func (c *client) do(method, path string, body any, want int, out any) []byte {
	c.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		data, _ := json.Marshal(b)
		rd = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, want, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			c.t.Fatalf("%s %s: decode %q: %v", method, path, data, err)
		}
	}
	return data
}

func (c *client) exec(id string, req model.ExecRequest) model.ExecResult {
	c.t.Helper()
	var res model.ExecResult
	c.do("POST", "/api/v1/dens/"+id+"/exec", req, 200, &res)
	return res
}

func (c *client) waitRunning(id string, timeout time.Duration) model.Den {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var b model.Den
		c.do("GET", "/api/v1/dens/"+id, nil, 200, &b)
		switch b.State {
		case model.StateRunning:
			return b
		case model.StateError, model.StateStopped:
			c.t.Fatalf("den %s: state %s: %s", id, b.State, b.Error)
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("den %s not running after %s", id, timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func TestIntegration(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	rt := os.Getenv("KNOLL_TEST_RUNTIME")
	kinds := strings.Split(envOr("KNOLL_TEST_KINDS", "shell,desktop"), ",")
	out := envOr("KNOLL_TEST_OUT", os.TempDir())
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)

	ctx := context.Background()
	nodeID := "knoll-it-" + strings.ToLower(rand.Text()[:8])
	r, err := runner.New(ctx, runner.Config{Home: home, NodeID: nodeID, DefaultRuntime: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	srv := httptest.NewServer(New(r))
	defer srv.Close()
	c := &client{t: t, base: srv.URL}

	be, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	defer func() {
		// Leave nothing behind, even when the test fails half way.
		conts, _ := be.List(context.Background(), map[string]string{backend.LabelNode: nodeID})
		for _, ct := range conts {
			_ = be.Remove(context.Background(), ct.ID)
		}
	}()

	var info model.NodeInfo
	c.do("GET", "/api/v1/node", nil, 200, &info)
	def := info.Engine(info.DefaultEngine)
	if def == nil || !def.Ready {
		t.Fatalf("no ready default engine: %+v", info)
	}
	t.Logf("node: engine=%s os=%s arch=%s isolations=%v hints=%q", def.Engine, info.OS, info.Arch, def.Isolations, def.Hints)
	// A create never builds: prepare the images first as jobs (source from KNOLL_TEST_IMAGE_SOURCE, default build).
	var images []model.DenKind
	for _, kind := range kinds {
		images = append(images, model.DenKind(kind))
	}
	var prep model.PrepareResponse
	c.do("POST", "/api/v1/prepare", model.PrepareRequest{Images: images, Source: envOr("KNOLL_TEST_IMAGE_SOURCE", model.ImageSourceBuild)}, 202, &prep)
	deadline := time.Now().Add(30 * time.Minute)
	for _, pj := range prep.Jobs {
		for {
			var all []model.Job
			c.do("GET", "/api/v1/jobs", nil, 200, &all)
			var j model.Job
			for _, x := range all {
				if x.ID == pj.ID {
					j = x
				}
			}
			if j.State == model.JobDone {
				break
			}
			if j.State == model.JobFailed || j.State == model.JobCanceled || time.Now().After(deadline) {
				t.Fatalf("prepare job %s: %+v", pj.Title, j)
			}
			time.Sleep(2 * time.Second)
		}
	}

	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			c := &client{t: t, base: srv.URL}
			start := time.Now()
			var b model.Den
			c.do("POST", "/api/v1/dens", model.CreateDenRequest{Kind: model.DenKind(kind), Isolation: rt}, 201, &b)
			b = c.waitRunning(b.ID, 20*time.Minute)
			t.Logf("%s den %s (%s, isolation %s, image %s) running after %s", kind, b.Name, b.ID, b.Isolation, b.Image, time.Since(start).Round(time.Millisecond))
			if rt != "" && rt != "auto" && b.Isolation != rt {
				t.Fatalf("isolation %s, want %s", b.Isolation, rt)
			}
			id := b.ID
			testExec(t, c, id)
			testFiles(t, c, id)
			testTerminal(t, srv.URL, id)
			if kind == "desktop" {
				testDesktop(t, c, srv.URL, b, out)
			} else {
				c.do("GET", "/api/v1/dens/"+id+"/screenshot", nil, 409, nil)
				c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "click"}, 409, nil)
			}
			logs := c.do("GET", "/api/v1/dens/"+id+"/logs?tail=50", nil, 200, nil)
			t.Logf("logs: %d bytes", len(logs))

			var st model.Den
			c.do("POST", "/api/v1/dens/"+id+"/stop", nil, 200, &st)
			if st.State != model.StateStopped {
				t.Fatalf("after stop: %s", st.State)
			}
			c.do("POST", "/api/v1/dens/"+id+"/exec", model.ExecRequest{Shell: "true"}, 409, nil)
			start = time.Now()
			c.do("POST", "/api/v1/dens/"+id+"/start", nil, 200, &st)
			if st.State != model.StateRunning {
				t.Fatalf("after start: %s", st.State)
			}
			t.Logf("restart took %s", time.Since(start).Round(time.Millisecond))
			if res := c.exec(id, model.ExecRequest{Shell: "cat /home/knoll/dir/sub/data.bin | wc -c"}); strings.TrimSpace(res.Stdout) != "1048576" {
				t.Fatalf("file lost across stop/start: %+v", res)
			}
			c.do("DELETE", "/api/v1/dens/"+id, nil, 204, nil)
			c.do("GET", "/api/v1/dens/"+id, nil, 404, nil)
			conts, err := be.List(ctx, map[string]string{backend.LabelDen: id})
			if err != nil || len(conts) != 0 {
				t.Fatalf("containers left after delete: %v %v", conts, err)
			}
		})
	}
}

func testExec(t *testing.T, c *client, id string) {
	res := c.exec(id, model.ExecRequest{Shell: "echo hi; id -un; pwd; echo err >&2"})
	if res.ExitCode != 0 || res.Stdout != "hi\nknoll\n/home/knoll\n" || res.Stderr != "err\n" {
		t.Fatalf("exec: %+v", res)
	}
	res = c.exec(id, model.ExecRequest{Cmd: []string{"cat"}, Stdin: "piped input"})
	if res.Stdout != "piped input" {
		t.Fatalf("stdin: %+v", res)
	}
	res = c.exec(id, model.ExecRequest{Shell: "exit 3"})
	if res.ExitCode != 3 {
		t.Fatalf("exit code: %+v", res)
	}
	res = c.exec(id, model.ExecRequest{Shell: "whoami; echo $FOO; pwd", User: "root", Env: map[string]string{"FOO": "bar"}, Workdir: "/tmp"})
	if res.Stdout != "root\nbar\n/tmp\n" {
		t.Fatalf("user/env/workdir: %+v", res)
	}
	start := time.Now()
	res = c.exec(id, model.ExecRequest{Shell: "sleep 30", TimeoutSec: 1})
	if !res.TimedOut || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %+v after %s", res, time.Since(start))
	}
	c.do("POST", "/api/v1/dens/"+id+"/exec", model.ExecRequest{}, 400, nil)
}

func testFiles(t *testing.T, c *client, id string) {
	data := make([]byte, 1<<20)
	rand.Read(data)
	c.do("PUT", "/api/v1/dens/"+id+"/files?path=/home/knoll/dir/sub/data.bin", data, 204, nil)
	got := c.do("GET", "/api/v1/dens/"+id+"/files?path=/home/knoll/dir/sub/data.bin", nil, 200, nil)
	if !bytes.Equal(got, data) {
		t.Fatalf("file round trip: got %d bytes", len(got))
	}
	res := c.exec(id, model.ExecRequest{Shell: "stat -c %U /home/knoll/dir /home/knoll/dir/sub /home/knoll/dir/sub/data.bin"})
	if res.Stdout != "knoll\nknoll\nknoll\n" {
		t.Fatalf("new files must belong to the owner of the parent: %+v", res)
	}
	c.do("GET", "/api/v1/dens/"+id+"/files?path=/nope/missing", nil, 404, nil)
	c.do("GET", "/api/v1/dens/"+id+"/files?path=/home", nil, 400, nil)
	c.do("GET", "/api/v1/dens/"+id+"/files?path=relative", nil, 400, nil)
	c.do("PUT", "/api/v1/dens/"+id+"/files?path=/etc/knoll-test.txt", []byte("root file\n"), 403, nil)
	c.do("PUT", "/api/v1/dens/"+id+"/files?path=/etc/knoll-test.txt&as=root", []byte("root file\n"), 204, nil)
	if got := c.do("GET", "/api/v1/dens/"+id+"/files?path=/etc/knoll-test.txt", nil, 200, nil); string(got) != "root file\n" {
		t.Fatalf("root file: %q", got)
	}
	// /etc/os-release is a symlink: the size must be the target's.
	if got := c.do("GET", "/api/v1/dens/"+id+"/files?path=/etc/os-release", nil, 200, nil); !bytes.Contains(got, []byte("Ubuntu")) {
		t.Fatalf("symlink read: %q", got)
	}
	testFS(t, c, id, data)
}

func testFS(t *testing.T, c *client, id string, data []byte) {
	b := "/api/v1/dens/" + id
	var st model.FileStat
	c.do("GET", b+"/fs/stat?path=/home/knoll/dir/sub/data.bin", nil, 200, &st)
	if st.Type != model.FileTypeFile || st.Size != int64(len(data)) || st.User != "knoll" || st.Mode != "0644" {
		t.Fatalf("stat: %+v", st)
	}
	req, _ := http.NewRequest("GET", c.base+b+"/files?path=/home/knoll/dir/sub/data.bin", nil)
	req.Header.Set("Range", "bytes=1000-1999")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || !bytes.Equal(part, data[1000:2000]) || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 1000-1999/%d", len(data)) {
		t.Fatalf("range: %d %d bytes %q", resp.StatusCode, len(part), resp.Header.Get("Content-Range"))
	}
	mtime := resp.Header.Get("X-Knoll-Mtime")
	if mt, err := time.Parse(time.RFC3339Nano, mtime); err != nil || !mt.Equal(st.MTime) {
		t.Fatalf("mtime header %q, stat %s", mtime, st.MTime)
	}
	c.do("PUT", b+"/files?path=/home/knoll/dir/sub/data.bin&if_mtime="+url.QueryEscape(st.MTime.Add(-time.Second).Format(time.RFC3339Nano)), []byte("x"), 412, nil)
	c.do("PUT", b+"/files?path=/home/knoll/dir/sub/data.bin&if_mtime="+url.QueryEscape(mtime), data, 204, nil)

	c.do("POST", b+"/fs/mkdir", model.MkdirRequest{Path: "/home/knoll/tree/a"}, 200, nil)
	c.do("POST", b+"/fs/mkdir", model.MkdirRequest{Path: "/home/knoll/tree/a"}, 409, nil)
	c.do("POST", b+"/fs/copy", model.MoveRequest{From: "/home/knoll/dir", To: "/home/knoll/tree/a/dir"}, 200, nil)
	c.do("POST", b+"/fs/move", model.MoveRequest{From: "/home/knoll/tree/a/dir", To: "/home/knoll/tree/moved"}, 200, nil)
	c.do("POST", b+"/fs/move", model.MoveRequest{From: "/home/knoll/tree/a", To: "/home/knoll/tree/moved"}, 409, nil)
	var list model.FileList
	c.do("GET", b+"/fs/list?path=/home/knoll/tree", nil, 200, &list)
	if len(list.Entries) != 2 || list.Entries[0].Name != "a" || list.Entries[1].Name != "moved" {
		t.Fatalf("list: %+v", list)
	}
	c.do("GET", b+"/fs/list?path=/root", nil, 403, nil)
	c.do("GET", b+"/fs/list?path=/root&as=root", nil, 200, nil)
	var du model.DiskUsage
	c.do("GET", b+"/fs/du?path=/home/knoll/tree", nil, 200, &du)
	if du.Bytes < int64(len(data)) {
		t.Fatalf("du: %+v", du)
	}
	for _, format := range []string{"tar.gz", "zip"} {
		arch := c.do("GET", b+"/fs/archive?path=/home/knoll/tree&format="+format, nil, 200, nil)
		if len(arch) < 1000 {
			t.Fatalf("%s archive: %d bytes", format, len(arch))
		}
		if format == "tar.gz" {
			c.do("PUT", b+"/fs/archive?path=/home/knoll/unpacked", arch, 204, nil)
		}
	}
	if got := c.do("GET", b+"/files?path=/home/knoll/unpacked/tree/moved/sub/data.bin", nil, 200, nil); !bytes.Equal(got, data) {
		t.Fatalf("unpacked: %d bytes", len(got))
	}
	c.do("POST", b+"/fs/chmod", model.ChmodRequest{Path: "/home/knoll/tree/a", Mode: "700"}, 200, &st)
	if st.Mode != "0700" {
		t.Fatalf("chmod: %+v", st)
	}
	c.do("POST", b+"/fs/delete", model.DeleteRequest{Paths: []string{"/home/knoll/tree"}}, 409, nil)
	c.do("POST", b+"/fs/delete", model.DeleteRequest{Paths: []string{"/home/knoll/tree", "/home/knoll/unpacked"}, Recursive: true}, 204, nil)
	c.do("GET", b+"/fs/stat?path=/home/knoll/tree", nil, 404, nil)
}

func wsURL(base, path string) string { return "ws" + strings.TrimPrefix(base, "http") + path }

func testTerminal(t *testing.T, base, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(base, "/api/v1/dens/"+id+"/terminal?cols=120&rows=40"), nil)
	if err != nil {
		t.Fatalf("terminal dial: %v", err)
	}
	defer conn.CloseNow()
	resize, _ := json.Marshal(map[string]any{"type": "resize", "cols": 100, "rows": 30})
	if err := conn.Write(ctx, websocket.MessageText, resize); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("echo knoll-$((40+2)); stty size; tty; echo user=$USER\r")); err != nil {
		t.Fatal(err)
	}
	var seen bytes.Buffer
	for !(strings.Contains(seen.String(), "knoll-42") && strings.Contains(seen.String(), "30 100") &&
		strings.Contains(seen.String(), "/dev/pts/") && strings.Contains(seen.String(), "user=knoll")) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("terminal read: %v; seen %q", err, seen.String())
		}
		seen.Write(data)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, []byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
				t.Fatalf("terminal should close normally after exit: %v", err)
			}
			break
		}
	}
}

func testDesktop(t *testing.T, c *client, base string, b model.Den, out string) {
	id := b.ID
	shot := func(name string) {
		png := c.do("GET", "/api/v1/dens/"+id+"/screenshot", nil, 200, nil)
		if !bytes.HasPrefix(png, []byte("\x89PNG")) {
			t.Fatalf("screenshot is not a PNG")
		}
		path := filepath.Join(out, fmt.Sprintf("knoll-%s-%s.png", b.Isolation, name))
		if err := os.WriteFile(path, png, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("screenshot %s (%d bytes)", path, len(png))
	}
	shot("desktop")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(base, "/api/v1/dens/"+id+"/vnc"), &websocket.DialOptions{Subprotocols: []string{"binary"}})
	if err != nil {
		t.Fatalf("vnc dial: %v", err)
	}
	_, banner, err := conn.Read(ctx)
	conn.CloseNow()
	if err != nil || !strings.HasPrefix(string(banner), "RFB 003.") {
		t.Fatalf("vnc banner %q: %v", banner, err)
	}
	t.Logf("vnc banner %q", strings.TrimSpace(string(banner)))

	testSpeaker(t, c, base, id)
	testMicrophone(t, c, base, id)

	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "click", X: 640, Y: 400}, 200, nil)
	if res := c.exec(id, model.ExecRequest{Shell: "DISPLAY=:1 xdotool getmouselocation --shell | head -2 | tr '\\n' ' '"}); res.Stdout != "X=640 Y=400 " {
		t.Fatalf("pointer after click: %+v", res)
	}
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "click", X: 640, Y: 2000}, 400, nil)

	// Open a terminal with the XFCE shortcut and type into it.
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "key", Keys: "ctrl+alt+t"}, 200, nil)
	deadline := time.Now().Add(30 * time.Second)
	for {
		res := c.exec(id, model.ExecRequest{Shell: "DISPLAY=:1 xdotool search --onlyvisible --class xfce4-terminal | head -1"})
		if strings.TrimSpace(res.Stdout) != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no terminal window after ctrl+alt+t")
		}
		time.Sleep(500 * time.Millisecond)
	}
	time.Sleep(time.Second)
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "type", Text: "echo typed-by-knoll > /tmp/typed.txt"}, 200, nil)
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "key", Keys: "Return"}, 200, nil)
	deadline = time.Now().Add(15 * time.Second)
	for {
		res := c.exec(id, model.ExecRequest{Shell: "cat /tmp/typed.txt 2>/dev/null"})
		if strings.TrimSpace(res.Stdout) == "typed-by-knoll" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("typed command did not run: %+v", res)
		}
		time.Sleep(300 * time.Millisecond)
	}
	// Characters outside ASCII: more different ones than the keymap can hold, and capital letters.
	const letters = "çğıöşüÇĞİÖŞÜ €ÄÉß中文字符测试输入法键盘😀"
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "type", Text: "echo '" + letters + "' > /tmp/letters.txt\n"}, 200, nil)
	deadline = time.Now().Add(15 * time.Second)
	for {
		res := c.exec(id, model.ExecRequest{Shell: "cat /tmp/letters.txt 2>/dev/null"})
		if strings.HasSuffix(res.Stdout, "\n") {
			if res.Stdout != letters+"\n" {
				t.Fatalf("typed %q, want %q", res.Stdout, letters)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("typed command did not run: %+v", res)
		}
		time.Sleep(300 * time.Millisecond)
	}
	c.do("POST", "/api/v1/dens/"+id+"/input", model.InputRequest{Action: "scroll", DY: 2}, 200, nil)
	shot("typed")

	// The browser starts and shows a window.
	c.exec(id, model.ExecRequest{Shell: "nohup firefox about:blank >/tmp/firefox.log 2>&1 &"})
	deadline = time.Now().Add(60 * time.Second)
	for {
		res := c.exec(id, model.ExecRequest{Shell: "DISPLAY=:1 xdotool search --onlyvisible --class firefox | head -1"})
		if strings.TrimSpace(res.Stdout) != "" {
			break
		}
		if time.Now().After(deadline) {
			log := c.exec(id, model.ExecRequest{Shell: "tail -20 /tmp/firefox.log"})
			t.Fatalf("no Firefox window after 60 s: %s", log.Stdout)
		}
		time.Sleep(time.Second)
	}
	time.Sleep(3 * time.Second)
	shot("firefox")
}

// testSpeaker plays noise in the den and waits for Opus frames.
func testSpeaker(t *testing.T, c *client, base, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(base, "/api/v1/dens/"+id+"/audio/speaker"), nil)
	if err != nil {
		t.Fatalf("speaker dial: %v", err)
	}
	defer conn.CloseNow()
	if _, head, err := conn.Read(ctx); err != nil || !strings.Contains(string(head), `"codec":"opus"`) {
		t.Fatalf("speaker header %q: %v", head, err)
	}
	c.exec(id, model.ExecRequest{Shell: "timeout 10 pacat </dev/urandom >/dev/null 2>&1 &"})
	for frames := 0; frames < 50; {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("speaker after %d frames: %v", frames, err)
		}
		if msg[0] != 1 {
			continue
		}
		frames++
		if err := conn.Write(ctx, websocket.MessageBinary, append([]byte{3}, msg[1:5]...)); err != nil {
			t.Fatal(err)
		}
	}
	// The program of the sound port left the exec that started it.
	if res := c.exec(id, model.ExecRequest{Shell: "ps -o ppid= -p $(cat /run/user/1000/knoll-sound.pid)"}); strings.TrimSpace(res.Stdout) != "1" {
		t.Fatalf("the parent of the sound port is %q: %s", res.Stdout, res.Stderr)
	}
}

// testMicrophone speaks for some seconds. A program in the den records it, and the speaker of the den stays silent.
func testMicrophone(t *testing.T, c *client, base, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL(base, "/api/v1/dens/"+id+"/audio/microphone?codec=pcm"), nil)
	if err != nil {
		t.Fatalf("microphone dial: %v", err)
	}
	defer conn.CloseNow()
	if _, head, err := conn.Read(ctx); err != nil || !strings.Contains(string(head), `"channels":1`) {
		t.Fatalf("microphone header %q: %v", head, err)
	}
	go func() {
		for { // acks and heartbeats
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}()
	go func() {
		msg := bytes.Repeat([]byte{0x11}, 9+960)
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for i := uint32(1); ; i++ {
			msg[0] = 1
			binary.BigEndian.PutUint32(msg[1:], i)
			binary.BigEndian.PutUint32(msg[5:], i*20)
			if conn.Write(ctx, websocket.MessageBinary, msg) != nil {
				return
			}
			<-tick.C
		}
	}()
	record := func(device string) string {
		return "timeout 4 parec --device=" + device + " --channels=1 --rate=48000 --format=s16le | tr -d '\\000' | wc -c"
	}
	// The noise of testSpeaker has an end.
	res := c.exec(id, model.ExecRequest{Shell: "while pgrep -x pacat >/dev/null; do sleep 0.2; done; " + record("@DEFAULT_SOURCE@") + "; " + record("knoll.monitor")})
	var microphone, speaker int
	if _, err := fmt.Sscan(res.Stdout, &microphone, &speaker); err != nil || microphone < 100_000 || speaker != 0 {
		t.Fatalf("the den recorded %d bytes of the microphone and %d of the speaker: %+v", microphone, speaker, res)
	}

	// PulseAudio moves streams when the default device changes. A listener stays on the speaker, and the microphone out of it.
	listener, _, err := websocket.Dial(ctx, wsURL(base, "/api/v1/dens/"+id+"/audio/speaker"), nil)
	if err != nil {
		t.Fatalf("speaker dial: %v", err)
	}
	defer listener.CloseNow()
	if _, _, err := listener.Read(ctx); err != nil {
		t.Fatalf("speaker header: %v", err)
	}
	c.exec(id, model.ExecRequest{Shell: "for d in knoll.monitor knoll_microphone; do pactl set-default-source $d; sleep 0.5; done; " +
		"for d in knoll_mic knoll; do pactl set-default-sink $d; sleep 0.5; done"})
	for beats := 0; beats < 5; {
		_, msg, err := listener.Read(ctx)
		if err != nil || msg[0] == 1 {
			t.Fatalf("the listener got %v, %v after %d heartbeats", msg[:min(len(msg), 9)], err, beats)
		}
		beats++
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
