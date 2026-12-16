//go:build integration

package nodeapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// portApps runs in the den: an echo on 127.0.0.1:7000 (loopback only),
// a source on 9001 (sends the size the client asks for) and a sink on 9002
// (answers the byte count after the client's EOF).
const portApps = `import socket, threading
def serve(port, host, fn):
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind((host, port)); s.listen(128)
    while True:
        c, _ = s.accept(); threading.Thread(target=fn, args=(c,), daemon=True).start()
def echo(c):
    while True:
        b = c.recv(262144)
        if not b: break
        c.sendall(b)
    c.shutdown(socket.SHUT_WR); c.close()
def source(c):
    line = b""
    while not line.endswith(b"\n"):
        line += c.recv(64)
    n = int(line); buf = b"\0" * 262144
    while n > 0:
        k = min(n, len(buf)); c.sendall(buf[:k]); n -= k
    c.close()
def sink(c):
    n = 0
    while True:
        b = c.recv(262144)
        if not b: break
        n += len(b)
    c.sendall(str(n).encode()); c.close()
for port, host, fn in ((7000, "127.0.0.1", echo), (9001, "0.0.0.0", source), (9002, "0.0.0.0", sink)):
    threading.Thread(target=serve, args=(port, host, fn), daemon=True).start()
threading.Event().wait()
`

func TestPortsIntegration(t *testing.T) {
	if os.Getenv("DOCKER_HOST") == "" {
		t.Skip("DOCKER_HOST is not set")
	}
	mb, _ := strconv.Atoi(envOr("KNOLL_TEST_PORTS_MB", "256"))
	home, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	ctx := context.Background()
	nodeID := "knoll-it-" + strings.ToLower(rand.Text()[:8])
	cfg := runner.Config{Home: home, NodeID: nodeID, DefaultRuntime: "auto"}
	r, err := runner.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(r))
	c := &client{t: t, base: srv.URL}
	be, err := docker.New("")
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	defer func() {
		conts, _ := be.List(context.Background(), map[string]string{backend.LabelNode: nodeID})
		for _, ct := range conts {
			_ = be.Remove(context.Background(), ct.ID)
		}
	}()

	var b model.Den
	c.do("POST", "/api/v1/dens", model.CreateDenRequest{Kind: model.KindShell, Isolation: os.Getenv("KNOLL_TEST_RUNTIME")}, 201, &b)
	b = c.waitRunning(b.ID, 10*time.Minute)
	id := b.ID
	t.Logf("shell den %s on %s, isolation %s", b.Name, b.Engine, b.Isolation)
	c.do("PUT", "/api/v1/dens/"+id+"/files?path=/home/knoll/apps.py", []byte(portApps), 204, nil)
	res := c.exec(id, model.ExecRequest{Shell: "mkdir -p /home/knoll/site && head -c 1048576 /dev/urandom > /home/knoll/site/blob.bin && cd /home/knoll/site && " +
		"(setsid nohup python3 -m http.server 8000 >/tmp/http.log 2>&1 &) && (setsid nohup python3 /home/knoll/apps.py >/tmp/apps.log 2>&1 &)"})
	if res.ExitCode != 0 {
		t.Fatalf("start apps: %+v", res)
	}

	// Detection: the listening ports show up with their processes.
	var ls []model.ListeningPort
	deadline := time.Now().Add(30 * time.Second)
	for {
		ls = nil
		c.do("GET", "/api/v1/dens/"+id+"/listening", nil, 200, &ls)
		have := map[int]model.ListeningPort{}
		for _, l := range ls {
			have[l.Port] = l
		}
		if len(have) >= 4 && have[7000].Address == "127.0.0.1" && have[8000].Process == "python3" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("listening ports: %+v", ls)
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Logf("listening: %+v", ls)

	// HTTP: enabled while the den runs, no restart.
	tunnelURL := func(port int) string {
		return wsURL(srv.URL, fmt.Sprintf("/api/v1/dens/%s/ports/%d/tunnel", id, port))
	}
	c.do("GET", "/api/v1/dens/"+id+"/ports/8000/http/", nil, 409, nil)
	c.do("PUT", "/api/v1/dens/"+id+"/ports/8000", model.PortRequest{HTTP: new(true)}, 200, nil)
	if page := c.do("GET", "/api/v1/dens/"+id+"/ports/8000/http/", nil, 200, nil); !bytes.Contains(page, []byte("blob.bin")) {
		t.Fatalf("directory page: %s", page)
	}
	blob := c.do("GET", "/api/v1/dens/"+id+"/ports/8000/http/blob.bin", nil, 200, nil)
	sum := c.exec(id, model.ExecRequest{Shell: "sha256sum /home/knoll/site/blob.bin | cut -d' ' -f1"})
	if fmt.Sprintf("%x", sha256.Sum256(blob)) != strings.TrimSpace(sum.Stdout) {
		t.Fatal("blob through the HTTP proxy differs")
	}

	// Tunnel to a loopback-only port: byte exact, many at once.
	ictx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	c.do("PUT", "/api/v1/dens/"+id+"/ports/7000", model.PortRequest{}, 200, nil)
	data := make([]byte, 32<<20)
	rand.Read(data)
	got, err := tunnelRoundTrip(ictx, tunnelURL(7000), data)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("32 MiB echo: %d bytes, %v", len(got), err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := make([]byte, 1<<20+i*7)
			rand.Read(d)
			got, err := tunnelRoundTrip(ictx, tunnelURL(7000), d)
			if err == nil && !bytes.Equal(got, d) {
				err = fmt.Errorf("conn %d differs", i)
			}
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// Latency: open a tunnel and get the first echo; then round trips on it.
	var opens, rtts []time.Duration
	for range 10 {
		start := time.Now()
		ws, _, err := websocket.Dial(ictx, tunnelURL(7000), nil)
		if err != nil {
			t.Fatal(err)
		}
		ws.Write(ictx, websocket.MessageBinary, []byte("x"))
		if _, _, err := ws.Read(ictx); err != nil {
			t.Fatal(err)
		}
		opens = append(opens, time.Since(start))
		for range 20 {
			s := time.Now()
			ws.Write(ictx, websocket.MessageBinary, []byte("ping"))
			if _, _, err := ws.Read(ictx); err != nil {
				t.Fatal(err)
			}
			rtts = append(rtts, time.Since(s))
		}
		ws.Close(websocket.StatusNormalClosure, "")
	}
	t.Logf("latency: open+first echo median %s (min %s, max %s); round trip on an open tunnel median %s",
		median(opens), slices.Min(opens), slices.Max(opens), median(rtts))

	// Throughput through the node tunnel.
	size := mb << 20
	c.do("PUT", "/api/v1/dens/"+id+"/ports/9001", model.PortRequest{}, 200, nil)
	c.do("PUT", "/api/v1/dens/"+id+"/ports/9002", model.PortRequest{}, 200, nil)
	ws, _, err := websocket.Dial(ictx, tunnelURL(9001), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(-1)
	start := time.Now()
	ws.Write(ictx, websocket.MessageBinary, []byte(strconv.Itoa(size)+"\n"))
	n := 0
	for n < size {
		typ, msg, err := ws.Read(ictx)
		if err != nil {
			t.Fatalf("download after %d bytes: %v", n, err)
		}
		if typ == websocket.MessageBinary {
			n += len(msg)
		}
	}
	down := time.Since(start)
	ws.CloseNow()
	up := make([]byte, size)
	start = time.Now()
	back, err := tunnelRoundTrip(ictx, tunnelURL(9002), up)
	upT := time.Since(start)
	if err != nil || string(back) != strconv.Itoa(size) {
		t.Fatalf("upload: %q %v", back, err)
	}
	t.Logf("throughput (node tunnel, %d MiB): download %.0f MB/s, upload %.0f MB/s", mb, float64(size)/1e6/down.Seconds(), float64(size)/1e6/upT.Seconds())

	// Disable while a tunnel is open: it closes at once; new tunnels are refused.
	ws, _, err = websocket.Dial(ictx, tunnelURL(7000), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.Write(ictx, websocket.MessageBinary, []byte("x"))
	ws.Read(ictx)
	var ps []model.Port
	c.do("GET", "/api/v1/dens/"+id+"/ports", nil, 200, &ps)
	start = time.Now()
	c.do("PUT", "/api/v1/dens/"+id+"/ports/7000", model.PortRequest{Enabled: new(false)}, 200, nil)
	_, _, err = ws.Read(ictx)
	if websocket.CloseStatus(err) != closePortDisabled {
		t.Fatalf("open tunnel after disable: %v", err)
	}
	t.Logf("disable closed the open tunnel after %s", time.Since(start).Round(time.Millisecond))
	if _, _, err := websocket.Dial(ictx, tunnelURL(7000), nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("tunnel to a disabled port: %v", err)
	}
	c.do("PUT", "/api/v1/dens/"+id+"/ports/7001", model.PortRequest{}, 200, nil)
	c.do("GET", "/api/v1/dens/"+id+"/ports/7001/tunnel", nil, 503, nil)

	// A node restart keeps the ports; forwarding works again without a den restart.
	srv.Close()
	r.Close()
	r, err = runner.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	srv = httptest.NewServer(New(r))
	defer srv.Close()
	c = &client{t: t, base: srv.URL}
	ps = nil
	c.do("GET", "/api/v1/dens/"+id+"/ports", nil, 200, &ps)
	var nums []string
	for _, p := range ps {
		nums = append(nums, fmt.Sprintf("%d:%v:%v", p.Port, p.Enabled, p.HTTP))
	}
	sort.Strings(nums)
	if strings.Join(nums, ",") != "7000:false:false,7001:true:false,8000:true:true,9001:true:false,9002:true:false" {
		t.Fatalf("ports after restart: %v", nums)
	}
	if page := c.do("GET", "/api/v1/dens/"+id+"/ports/8000/http/", nil, 200, nil); !bytes.Contains(page, []byte("blob.bin")) {
		t.Fatal("HTTP after restart")
	}
	c.do("DELETE", "/api/v1/dens/"+id, nil, 204, nil)
}

func median(d []time.Duration) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2].Round(100 * time.Microsecond)
}
