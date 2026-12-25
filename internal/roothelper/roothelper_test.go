//go:build !windows

package roothelper

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testSocket is a short socket path: macOS limits a unix socket path to 104 bytes.
func testSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "wrh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

// serve runs s on a new socket with the real peer credentials of the kernel.
func serve(t *testing.T, s *Server) *Client {
	t.Helper()
	sock := testSocket(t)
	if s.Config.Socket == "" {
		s.Config.Socket = sock
	}
	l, err := Listen(s.Config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &Client{Path: s.Config.Socket}
}

func testConfig(uids ...int) *Config {
	c := &Config{Service: "knoll-root-test.service", Exe: "/usr/local/lib/knoll/knoll-root"}
	for _, u := range uids {
		c.Users = append(c.Users, User{UID: u})
	}
	return c
}

func echo(_ context.Context, c *Call) (any, error) {
	var a ServiceArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	c.Line("one")
	c.Line("two")
	return ServiceArgs{Name: strings.ToUpper(a.Name)}, nil
}

func TestPingAndCall(t *testing.T) {
	c := serve(t, &Server{Config: testConfig(os.Getuid()), Handlers: Handlers{OpServiceRestart: echo}, Version: "v0.2.91"})
	ctx := context.Background()
	p, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.Version != "v0.2.91" || p.UID != os.Getuid() || !slices.Equal(p.Ops, []string{OpPing, OpServiceRestart}) || !p.Has(OpServiceRestart) {
		t.Fatalf("ping %+v", p)
	}
	var lines []string
	var res ServiceArgs
	if err := c.Call(ctx, OpServiceRestart, ServiceArgs{Name: "knoll-relay.service"}, &res, func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	if res.Name != "KNOLL-RELAY.SERVICE" || !slices.Equal(lines, []string{"one", "two"}) {
		t.Fatalf("result %+v, lines %q", res, lines)
	}
}

// The kernel tells the helper who connected: a uid that the config does not name is refused.
func TestPeerUIDAllowedAndDenied(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may always call the helper")
	}
	// The handler runs in a server goroutine; the reply comes through the socket, which the race
	// detector does not see as a synchronization, so the flag is atomic.
	var ran atomic.Bool
	h := Handlers{OpServiceRestart: func(context.Context, *Call) (any, error) { ran.Store(true); return nil, nil }}
	denied := serve(t, &Server{Config: testConfig(os.Getuid() + 1), Handlers: h})
	err := denied.Call(context.Background(), OpServiceRestart, ServiceArgs{Name: "x"}, nil, nil)
	if !IsCode(err, CodeDenied) || ran.Load() {
		t.Fatalf("other uid: err %v, ran %v", err, ran.Load())
	}
	if _, err := denied.Ping(context.Background()); !IsCode(err, CodeDenied) {
		t.Fatalf("ping of a denied uid: %v", err)
	}
	allowed := serve(t, &Server{Config: testConfig(os.Getuid()+1, os.Getuid()), Handlers: h})
	if err := allowed.Call(context.Background(), OpServiceRestart, ServiceArgs{Name: "x"}, nil, nil); err != nil || !ran.Load() {
		t.Fatalf("allowed uid: err %v, ran %v", err, ran.Load())
	}
}

// The helper refuses a caller without a read of the request. This request does not fit in the socket, so its write
// always fails when the helper closes the connection. The client still gives the answer.
func TestAnswerBeforeRequest(t *testing.T) {
	denied := serve(t, &Server{Config: testConfig(os.Getuid() + 1), Peer: func(net.Conn) (Caller, error) { return Caller{UID: os.Getuid()}, nil }})
	big := ServiceArgs{Name: strings.Repeat("a", 8<<20)}
	if err := denied.Call(context.Background(), OpServiceRestart, big, nil, nil); !IsCode(err, CodeDenied) {
		t.Fatalf("denied before the request: %v", err)
	}
}

// A helper that closes the connection with no answer: the client gives the error of the write.
func TestWriteErrorWithoutAnswer(t *testing.T) {
	sock := testSocket(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if conn, err := l.Accept(); err == nil {
			conn.Close()
		}
	}()
	c := &Client{Path: sock}
	err = c.Call(context.Background(), OpServiceRestart, ServiceArgs{Name: strings.Repeat("a", 8<<20)}, nil, nil)
	if err == nil || !strings.HasPrefix(err.Error(), "send to the Knoll root helper: ") {
		t.Fatalf("no answer: %v", err)
	}
}

// Only the operations of the list run: no shell, no unknown op, no unknown argument.
func TestClosedOperationList(t *testing.T) {
	c := serve(t, &Server{Config: testConfig(os.Getuid()), Handlers: Handlers{OpServiceRestart: echo}})
	ctx := context.Background()
	if err := c.Call(ctx, "shell", map[string]string{"cmd": "id"}, nil, nil); !IsCode(err, CodeUnknown) {
		t.Fatalf("unknown op: %v", err)
	}
	if err := c.Call(ctx, OpServiceRestart, map[string]string{"name": "x", "script": "id"}, nil, nil); !IsCode(err, CodeBadArgs) {
		t.Fatalf("unknown argument: %v", err)
	}
	if err := c.Call(ctx, OpServiceRestart, nil, nil, nil); !IsCode(err, CodeBadArgs) {
		t.Fatalf("no arguments: %v", err)
	}
	// Another protocol version is refused.
	conn, err := net.Dial("unix", c.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte(`{"v":9,"op":"ping"}` + "\n"))
	var f Frame
	if err := json.NewDecoder(conn).Decode(&f); err != nil || f.Err == nil || f.Err.Code != CodeBadArgs {
		t.Fatalf("protocol 9: %+v %v", f, err)
	}
}

// A request line larger than the limit is refused before it is parsed.
func TestRequestLimit(t *testing.T) {
	c := serve(t, &Server{Config: testConfig(os.Getuid()), Handlers: Handlers{OpServiceRestart: echo}})
	err := c.Call(context.Background(), OpServiceRestart, ServiceArgs{Name: strings.Repeat("a", maxRequest+10)}, nil, nil)
	if !IsCode(err, CodeBadArgs) {
		t.Fatalf("big request: %v", err)
	}
}

func TestMissingHelper(t *testing.T) {
	c := &Client{Path: filepath.Join(t.TempDir(), "none.sock")}
	if _, err := c.Ping(context.Background()); !errors.Is(err, ErrMissing) {
		t.Fatalf("ping: %v", err)
	}
}

// helper.update asks for a restart: Serve ends with ErrRestart after the reply.
func TestRestartAfterReply(t *testing.T) {
	sock := testSocket(t)
	cfg := testConfig(os.Getuid())
	cfg.Socket = sock
	path := filepath.Join(t.TempDir(), "root.json")
	b, _ := json.Marshal(cfg)
	os.WriteFile(path, b, 0o644)
	h := Handlers{OpHelperUpdate: func(_ context.Context, c *Call) (any, error) { c.Restart(); return nil, nil }}
	s := &Server{Config: cfg, Handlers: h}
	l, err := Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.AfterReply = cancel
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	if err := (&Client{Path: sock}).Call(context.Background(), OpHelperUpdate, BinaryArgs{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not stop after helper.update")
	}
}

// The config must belong to root, and only root may write it.
func TestConfigOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "root.json")
	b, _ := json.Marshal(Config{Users: []User{{UID: 1000}}, Socket: "/run/x.sock", Service: "knoll-root.service", Exe: "/usr/local/lib/knoll/knoll-root"})
	os.WriteFile(path, b, 0o644)
	_, err := LoadConfig(path)
	if os.Getuid() != 0 && (err == nil || !strings.Contains(err.Error(), "root")) {
		t.Fatalf("a config of uid %d: %v", os.Getuid(), err)
	}
	os.Chmod(path, 0o666)
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("a config that others may write")
	}
}

func TestConfigLists(t *testing.T) {
	c := testConfig(1000)
	c.AddUser(User{UID: 1000, Name: "me"})
	c.AddUser(User{UID: 1001})
	c.AddBinary("/usr/local/bin/knoll")
	c.AddBinary("/usr/local/bin/knoll")
	if len(c.Users) != 2 || c.Users[0].Name != "me" || len(c.Binaries) != 1 {
		t.Fatalf("%+v", c)
	}
	switch {
	case !c.Allowed(1001, ""), c.Allowed(1002, ""), !c.Allowed(0, ""):
		t.Fatal("Allowed")
	case !c.HasBinary("/usr/local/bin/knoll"), c.HasBinary("/usr/local/bin/../bin/knoll"), c.HasBinary(c.Exe), c.HasBinary("/usr/bin/knoll"):
		t.Fatal("HasBinary")
	}
}

func TestChooseSetup(t *testing.T) {
	o := SetupOptions{Exe: "/home/b/.local/bin/knoll", Binaries: []string{"/usr/local/bin/knoll"}}
	install := "/home/b/.local/bin/knoll root-helper install --user 1000 --name b --binary /usr/local/bin/knoll"
	base := SetupSystem{UID: 1000, Name: "b", Sudo: "/usr/bin/sudo", Pkexec: "/usr/bin/pkexec"}
	cases := []struct {
		name             string
		sys              SetupSystem
		prompt, terminal bool
		way, argv        string
	}{
		{"root", SetupSystem{Root: true, UID: 1000, Name: "b"}, false, false, SetupRoot, install},
		{"sudo -n", func() SetupSystem { s := base; s.SudoNoPassword = true; return s }(), false, false, SetupSudo, "/usr/bin/sudo -n " + install},
		{"terminal", base, false, true, SetupTerminal, "/usr/bin/sudo " + install},
		{"polkit on the desktop", func() SetupSystem { s := base; s.Graphical = true; return s }(), true, false, SetupPkexec, "/usr/bin/pkexec " + install},
		{"no desktop", base, true, false, "", ""},
		{"no prompt allowed", func() SetupSystem { s := base; s.Graphical = true; return s }(), false, false, "", ""},
	}
	for _, c := range cases {
		o := o
		o.Prompt, o.Terminal = c.prompt, c.terminal
		way, argv, reason := ChooseSetup(o, c.sys)
		if way != c.way || strings.Join(argv, " ") != c.argv || (way == "") != (reason != "") {
			t.Errorf("%s: %s %q (%s)", c.name, way, argv, reason)
		}
	}
	mac := SetupSystem{UID: 501, Name: "o'neil", GUILogin: true, Sudo: "/usr/bin/sudo"}
	way, argv, _ := ChooseSetup(SetupOptions{Exe: "/Applications/Knoll.app/Contents/Resources/bin/knoll", Prompt: true}, mac)
	want := `do shell script "'/Applications/Knoll.app/Contents/Resources/bin/knoll' 'root-helper' 'install' '--user' '501' '--name' 'o'\\''neil'" with administrator privileges`
	if way != SetupAdmin || argv[0] != "/usr/bin/osascript" || argv[2] != want {
		t.Fatalf("macOS: %s %q", way, argv)
	}
	win := SetupSystem{Windows: true, SID: "S-1-5-21-1-2-3-1001", Name: "b"}
	way, argv, _ = ChooseSetup(SetupOptions{Exe: `C:\w\knoll.exe`, Prompt: true}, win)
	if way != SetupUAC || strings.Join(argv, " ") != `C:\w\knoll.exe root-helper install --user S-1-5-21-1-2-3-1001 --name b` {
		t.Fatalf("Windows: %s %q", way, argv)
	}
}

// Setup runs the install as root once, then waits until the helper answers this user.
func TestSetupWaitsForTheHelper(t *testing.T) {
	sock := testSocket(t)
	var ran [][]string
	o := SetupOptions{
		Exe: "/w/knoll", Prompt: true, Client: &Client{Path: sock},
		Sys: &SetupSystem{UID: os.Getuid(), Name: "me", Pkexec: "/usr/bin/pkexec", Graphical: true},
		Run: func(ctx context.Context, way string, argv []string) error {
			ran = append(ran, argv)
			cfg := testConfig(os.Getuid())
			cfg.Socket = sock
			l, err := Listen(cfg)
			if err != nil {
				return err
			}
			sctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			go (&Server{Config: cfg}).Serve(sctx, l)
			return nil
		},
	}
	way, err := Setup(context.Background(), o)
	if err != nil || way != SetupPkexec || len(ran) != 1 || ran[0][0] != "/usr/bin/pkexec" {
		t.Fatalf("setup: %s %v %q", way, err, ran)
	}
	st := Status(context.Background(), &Client{Path: sock}, o, *o.Sys)
	if st.State != "ready" {
		t.Fatalf("status %+v", st)
	}
	o.Sys.Graphical = false
	st = Status(context.Background(), &Client{Path: filepath.Join(t.TempDir(), "none")}, o, *o.Sys)
	if st.State != "missing" || st.Setup != "" || st.Reason == "" {
		t.Fatalf("status without a way %+v", st)
	}
}

// A helper that answers but may not replace the binary of a system install is not ready: its setup adds
// the binary (silent with sudo -n). A helper that does not tell its binaries (0.2.27 and older) stays ready.
func TestStatusNeedsSetupForAMissingBinary(t *testing.T) {
	const target = "/usr/local/bin/knoll"
	cfg := testConfig(os.Getuid())
	c := serve(t, &Server{Config: cfg, Version: "v0.2.25"})
	o := SetupOptions{Exe: "/w/knoll", Binaries: []string{target}}
	sys := SetupSystem{UID: os.Getuid(), Sudo: "/usr/bin/sudo", SudoNoPassword: true}
	st := Status(context.Background(), c, o, sys)
	if st.State != "missing" || st.Setup != "silent" || st.Version != "v0.2.25" || !strings.Contains(st.Reason, target) {
		t.Fatalf("status without the binary %+v", st)
	}
	if st := Status(context.Background(), c, SetupOptions{}, sys); st.State != "ready" {
		t.Fatalf("status without binaries to check %+v", st)
	}
	cfg2 := testConfig(os.Getuid())
	cfg2.Binaries = []string{target}
	c2 := serve(t, &Server{Config: cfg2, Version: "v0.2.26"})
	if st := Status(context.Background(), c2, o, sys); st.State != "ready" || st.Version != "v0.2.26" {
		t.Fatalf("status with the binary %+v", st)
	}
	var old, none PingResult
	json.Unmarshal([]byte(`{"version":"v0.2.25","ops":["ping"],"uid":1}`), &old)
	json.Unmarshal([]byte(`{"version":"v0.2.28","ops":["ping"],"uid":1,"binaries":[]}`), &none)
	if old.Refused(o.Binaries) != nil || !slices.Equal(none.Refused(o.Binaries), o.Binaries) {
		t.Fatalf("refused: old helper %q, helper without binaries %q", old.Refused(o.Binaries), none.Refused(o.Binaries))
	}
}
