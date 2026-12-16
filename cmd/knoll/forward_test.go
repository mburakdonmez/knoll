package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// lineBuffer is an io.Writer that tests read while a command writes.
type lineBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lineBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// waitMatch waits until re matches the buffer and returns the submatches.
func (b *lineBuffer) waitMatch(t *testing.T, re string) []string {
	t.Helper()
	r := regexp.MustCompile(re)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m := r.FindStringSubmatch(b.String()); m != nil {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no match for %q in:\n%s", re, b.String())
	return nil
}

// portsRoot builds a fresh command tree with the forward and ports commands.
func portsRoot(t *testing.T, hub *apiclienttest.Hub, out, errOut io.Writer, args ...string) *cobra.Command {
	t.Helper()
	return portsRootURL(t, hub.URL(), hub.Token, out, errOut, args...)
}

// portsRootURL is portsRoot for any hub URL and token.
func portsRootURL(t *testing.T, url, token string, out, errOut io.Writer, args ...string) *cobra.Command {
	t.Helper()
	t.Setenv("KNOLL_HOME", tempDir(t))
	t.Setenv("KNOLL_TOKEN", "")
	cli = clientFlags{}
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	b := &cobra.Command{Use: "den"}
	addClientFlags(b, true)
	b.AddCommand(denForwardCmd(), denForwardsCmd(), denPortsCmd())
	root.AddCommand(b)
	root.SetOut(out)
	root.SetErr(errOut)
	root.SetArgs(append([]string{"den", "--url", url, "--token", token}, args...))
	return root
}

// startForward runs `den forward` in the background, with poll as the poll interval.
func startForward(t *testing.T, hub *apiclienttest.Hub, poll time.Duration, args ...string) (out, errOut *lineBuffer, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	out, errOut = &lineBuffer{}, &lineBuffer{}
	root := portsRoot(t, hub, out, errOut, append([]string{"forward"}, args...)...)
	ctx, cancel := context.WithCancel(context.Background())
	old := forwardPoll
	forwardPoll = poll
	res := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		res <- root.ExecuteContext(ctx)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(15 * time.Second):
			t.Error("forward did not end")
		}
		forwardPoll = old
	})
	return out, errOut, cancel, res
}

func waitDone(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("forward did not end")
		return nil
	}
}

func dialLocal(t *testing.T, addr string) *net.TCPConn {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	return c.(*net.TCPConn)
}

func TestParseForwardSpec(t *testing.T) {
	for in, want := range map[string]forwardSpec{
		"8000": {8000, 8000, "tcp", true}, "8000:18080": {8000, 18080, "tcp", false}, "1:0": {1, 0, "tcp", true},
		"65535:65535": {65535, 65535, "tcp", false}, "53:5353/udp": {53, 5353, "udp", false}, "53/udp": {53, 53, "udp", true},
		"8000/tcp": {8000, 8000, "tcp", true},
	} {
		if got, err := parseForwardSpec(in); err != nil || got != want {
			t.Errorf("%s: got %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{"0", "65536", "x", "", "8000:", "8000:-1", "8000:65536", ":8000", "80:80:80", "53/sctp", "53/", "/udp", "53/udp/udp"} {
		if _, err := parseForwardSpec(in); err == nil {
			t.Errorf("%s: want error", in)
		}
	}
}

func TestForwardPortDisabled(t *testing.T) {
	hub := newHub(t)
	out, errOut, _, done := startForward(t, hub, 50*time.Millisecond, "dev", "8000:0")
	out.waitMatch(t, `Enabled port 8000 on dev\n`)
	addr := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:8000\n`)[1]

	// Echo through the tunnel with a half-close from the local side.
	c := dialLocal(t, addr)
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hello" {
		t.Fatalf("echo %q, %v", got, err)
	}

	open := dialLocal(t, addr)
	if _, err := open.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(open, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}

	api := apiclient.New(hub.URL(), hub.Token)
	if _, err := api.SetPort(t.Context(), "n1", "aaaaaaaaaaaa", 8000, "tcp", model.PortRequest{Enabled: new(false)}); err != nil {
		t.Fatal(err)
	}
	out.waitMatch(t, `Port 8000 is disabled on dev: stopped `+regexp.QuoteMeta(addr)+`\n`)
	if err := waitDone(t, done); err == nil || !strings.Contains(err.Error(), "no forwarded port is left") {
		t.Fatalf("forward must fail when no port is left: %v", err)
	}
	if n, err := open.Read(buf); err == nil {
		t.Fatalf("open connection must end, read %d bytes", n)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("dial after disable must be refused")
	}
	if e := errOut.String(); e != forwardFallbackNote+"\n" {
		t.Fatalf("stderr %q", e)
	}
}

func TestForwardCtrlC(t *testing.T) {
	hub := newHub(t)
	api := apiclient.New(hub.URL(), hub.Token)
	if _, err := api.SetPort(t.Context(), "n1", "aaaaaaaaaaaa", 5000, "tcp", model.PortRequest{}); err != nil {
		t.Fatal(err)
	}
	out, _, cancel, done := startForward(t, hub, 50*time.Millisecond, "dev", "8000:0", "5000:0")
	a := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:8000\n`)[1]
	b := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:5000\n`)[1]
	if strings.Contains(out.String(), "Enabled port 5000") {
		t.Fatalf("an enabled port must not be enabled again:\n%s", out)
	}
	open := dialLocal(t, b)
	if _, err := open.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(open, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatalf("Ctrl-C must exit 0: %v", err)
	}
	for _, addr := range []string{a, b} {
		if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
			c.Close()
			t.Fatalf("%s still listens after Ctrl-C", addr)
		}
	}
	if _, err := open.Read(make([]byte, 1)); err == nil {
		t.Fatal("open connection must end after Ctrl-C")
	}
}

func TestForwardDenStopped(t *testing.T) {
	hub := newHub(t)
	out, _, _, done := startForward(t, hub, 50*time.Millisecond, "dev", "8000:0")
	addr := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:8000\n`)[1]
	api := apiclient.New(hub.URL(), hub.Token)
	if _, err := api.StopDen(t.Context(), "n1", "aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	out.waitMatch(t, `Den dev is stopped: stopped `+regexp.QuoteMeta(addr)+`\n`)
	if err := waitDone(t, done); err == nil {
		t.Fatal("forward must fail when the den stops")
	}
}

func TestForwardDialFailure(t *testing.T) {
	hub := newHub(t)
	out, errOut, cancel, done := startForward(t, hub, time.Hour, "dev", "8000:0")
	addr := out.waitMatch(t, `Forwarding (127\.0\.0\.1:\d+) -> dev:8000\n`)[1]
	api := apiclient.New(hub.URL(), hub.Token)
	if _, err := api.StopDen(t.Context(), "n1", "aaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	c := dialLocal(t, addr)
	if _, err := c.Write(bytes.Repeat([]byte("x"), 64<<10)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(c); err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("local connection must end: %v", err)
	}
	errOut.waitMatch(t, `Port 8000: den dev is stopped \(conflict\)\n`)
	if n := strings.Count(errOut.String(), "\n"); n != 2 || !strings.HasPrefix(errOut.String(), forwardFallbackNote+"\n") {
		t.Fatalf("want the fallback note and one error line, got:\n%s", errOut)
	}
	cancel()
	if err := waitDone(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestForwardRefusesStoppedDen(t *testing.T) {
	hub := newHub(t)
	hub.AddDen("n1", model.Den{ID: "cccccccccccc", Name: "off", Kind: model.KindShell, State: model.StateStopped})
	err := portsRoot(t, hub, io.Discard, io.Discard, "forward", "off", "8000").Execute()
	if err == nil || !strings.Contains(err.Error(), "knoll den start off") {
		t.Fatalf("got %v", err)
	}
	if err := portsRoot(t, hub, io.Discard, io.Discard, "forward", "dev", "70000").Execute(); err == nil {
		t.Fatal("invalid port must fail")
	}
	if len(hub.PortRequests()) != 0 {
		t.Fatalf("nothing must be enabled: %+v", hub.PortRequests())
	}
}

func TestPortsCommands(t *testing.T) {
	hub := newHub(t)
	runPorts := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := portsRoot(t, hub, &out, io.Discard, args...).Execute()
		return out.String(), err
	}
	got, err := runPorts("ports", "enable", "dev", "8000", "--http", "--name", "web")
	if err != nil || got != "Enabled port 8000 on dev (HTTP)\n" {
		t.Fatalf("enable: %q, %v", got, err)
	}
	if _, err := runPorts("ports", "enable", "dev", "5432"); err != nil {
		t.Fatal(err)
	}
	if _, err := runPorts("ports", "disable", "dev", "5432"); err != nil {
		t.Fatal(err)
	}
	hub.SetListening("aaaaaaaaaaaa", []model.ListeningPort{
		{Port: 3000, Protocol: "tcp", Address: "0.0.0.0", Process: "node"},
		{Port: 3000, Protocol: "tcp", Address: "::", Process: "node"},
		{Port: 5432, Protocol: "tcp", Address: "127.0.0.1"},
		{Port: 8000, Protocol: "tcp", Address: "0.0.0.0", Process: "python3"},
	})
	got, err = runPorts("ports", "dev")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 4 || strings.Fields(lines[0])[0] != "PORT" ||
		strings.Join(strings.Fields(lines[1]), " ") != "5432 - no no 0" ||
		strings.Join(strings.Fields(lines[2]), " ") != "8000 web yes yes 0" ||
		!strings.HasPrefix(lines[3], "LISTENING  3000 (node), 5432: enable one with `knoll den ports enable dev <port>`") {
		t.Fatalf("table:\n%s", got)
	}

	got, err = runPorts("ports", "dev", "--json")
	var view portsView
	if err != nil || json.Unmarshal([]byte(got), &view) != nil || len(view.Ports) != 2 || len(view.Listening) != 4 {
		t.Fatalf("json %q, %v", got, err)
	}

	got, err = runPorts("ports", "url", "dev", "8000")
	if err != nil || got != hub.URL()+"/p/t-aaaaaaaaaaaa-8000/\n" {
		t.Fatalf("url %q, %v", got, err)
	}
	if got, err = runPorts("ports", "url", "dev", "8000", "--browser"); err != nil || !strings.HasSuffix(got, "/p/t-aaaaaaaaaaaa-8000/\n") {
		t.Fatalf("url --browser %q, %v", got, err)
	}
	// As the Proxy URL buttons of the UI: a disabled port is enabled as HTTP first.
	if got, err = runPorts("ports", "url", "dev", "5432"); err != nil || got != hub.URL()+"/p/t-aaaaaaaaaaaa-5432/\n" {
		t.Fatalf("url of a disabled port %q, %v", got, err)
	}
	if !slices.ContainsFunc(hub.Ports("aaaaaaaaaaaa"), func(p model.Port) bool { return p.Port == 5432 && p.Enabled && p.HTTP }) {
		t.Fatalf("url must enable 5432 as HTTP: %+v", hub.Ports("aaaaaaaaaaaa"))
	}
	before := len(hub.PortRequests())
	if _, err := runPorts("ports", "url", "dev", "53/udp"); err == nil || !strings.Contains(err.Error(), "a proxy URL is HTTP only") {
		t.Fatalf("url of a UDP port: %v", err)
	}
	if _, err := runPorts("ports", "url", "dev", "8000", "--via", "lan"); err == nil || !strings.Contains(err.Error(), "want local or relay") {
		t.Fatalf("url --via lan: %v", err)
	}
	if n := len(hub.PortRequests()); n != before {
		t.Fatalf("refused urls must not touch the ports: %d requests", n-before)
	}
	// The fake answers as a local hub whose node n1 is on no relay.
	if got, err = runPorts("ports", "url", "dev", "8000", "--via", "local"); err != nil || got != hub.URL()+"/p/t-aaaaaaaaaaaa-8000/\n" {
		t.Fatalf("url --via local %q, %v", got, err)
	}
	if _, err := runPorts("ports", "url", "dev", "8000", "--via", "relay"); err == nil || !strings.Contains(err.Error(), "is not on a relay") {
		t.Fatalf("url --via relay of a node on no relay: %v", err)
	}

	got, err = runPorts("ports", "disable", "dev", "8000")
	if err != nil || got != "Disabled port 8000 on dev\n" {
		t.Fatalf("disable %q, %v", got, err)
	}
	got, err = runPorts("ports", "rm", "dev", "8000")
	if err != nil || got != "Removed port 8000 from dev\n" {
		t.Fatalf("rm %q, %v", got, err)
	}
	if _, err := runPorts("ports", "rm", "dev", "8000"); !apiclient.IsNotFound(err) {
		t.Fatalf("rm twice: %v", err)
	}
	if _, err := runPorts("ports", "enable", "dev", "0"); err == nil || !strings.Contains(err.Error(), "1-65535") {
		t.Fatalf("port 0 must fail: %v", err)
	}
	if p := hub.Ports("aaaaaaaaaaaa"); len(p) != 1 || p[0].Port != 5432 || !p[0].Enabled || !p[0].HTTP {
		t.Fatalf("ports left %+v", p)
	}
}
