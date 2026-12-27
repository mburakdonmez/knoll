package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/launchd"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
)

const moveToken = "local-token-of-the-test"

// fakeMac is a Mac with a service, an app and one Knoll home. No program of the real Mac runs.
type fakeMac struct {
	t        *testing.T
	m        *serverMove
	out      bytes.Buffer
	args     []string          // the options of the service
	env      map[string]string // its variables
	versions map[string]string // by binary
	relay    *httptest.Server
	broken   map[string]bool // "app" or "service" does not start its server

	mu     sync.Mutex
	did    []string // the changes: bootout, bootstrap, open, quit
	runs   string   // "app", "service" or "" for no server
	srv    *httptest.Server
	unlock func()
}

func newFakeMac(t *testing.T) *fakeMac {
	t.Helper()
	user := tempDir(t)
	f := &fakeMac{t: t, versions: map[string]string{}, broken: map[string]bool{}}
	f.relay = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.runs == "" || r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(f.relay.Close)
	f.args = []string{"--relay-host", "--relay-listen", f.relay.Listener.Addr().String(), "--public-url=https://relay.example.com",
		"--routes-url=https://*.apps.example.com", "--owner-email=ops@example.com", "--signup=open", "--plans=off", "--trusted-proxy=127.0.0.1", "--builtin-engine=off"}
	f.env = map[string]string{"PATH": "/usr/bin"}
	f.m = &serverMove{out: &f.out, confirm: func(string) error { return nil }, user: launchd.User{Home: user, Run: f.run}, run: f.run, uid: 501,
		home: filepath.Join(user, ".knoll"), app: filepath.Join(user, "Applications", "Knoll.app"), gui: func() bool { return true },
		poll: time.Millisecond, stopWait: 20 * time.Second, answerWait: 40 * time.Second}
	appKnoll := filepath.Join(f.m.app, "Contents", "Resources", "bin", "knoll")
	for file, text := range map[string]string{
		f.m.user.Plist(): "plist", appKnoll: "", filepath.Join(f.m.home, "local-token"): moveToken,
		// Nothing listens on port 1. Without the key, the default port could be the one of a real Knoll.
		configfile.Path(f.m.home): `{"listen": "127.0.0.1:1", "node_name": "studio", "signup": "invite", "docker_endpoint": "unix:///x.sock"}`,
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.versions["/bin/knoll"], f.versions[appKnoll] = "v0.3.3", "v0.3.3"
	t.Cleanup(f.stop)
	return f
}

func (f *fakeMac) run(_ context.Context, program string, args ...string) (string, error) {
	cmd := strings.Join(append([]string{filepath.Base(program)}, args...), " ")
	switch {
	case program == "/usr/bin/plutil":
		b, err := json.Marshal(map[string]any{"Label": launchd.Label, "ProgramArguments": append([]string{"/bin/knoll", "serve"}, f.args...), "EnvironmentVariables": f.env})
		return string(b), err
	case slices.Equal(args, []string{"--version"}) && f.versions[program] != "":
		return "knoll version " + f.versions[program] + "\n", nil
	case cmd == "launchctl bootout gui/501/"+launchd.Label:
		f.note("bootout")
		if f.running() != "service" {
			return "", errors.New("launchctl: exit status 3: No such process")
		}
		f.stop()
	case cmd == "launchctl bootstrap gui/501 "+f.m.user.Plist():
		f.note("bootstrap")
		if _, err := os.Stat(f.m.user.Plist()); err != nil {
			return "", err
		}
		if f.running() == "" {
			f.start("service")
		}
	case cmd == "open -g "+f.m.app:
		f.note("open")
		if f.running() == "" {
			f.start("app")
		}
	default:
		f.t.Errorf("runs %s", cmd)
	}
	return "", nil
}

func (f *fakeMac) note(what string) { f.mu.Lock(); defer f.mu.Unlock(); f.did = append(f.did, what) }

func (f *fakeMac) running() string { f.mu.Lock(); defer f.mu.Unlock(); return f.runs }

// start is a server of who. As the real one, it locks the home and writes its address into config.json.
func (f *fakeMac) start(who string) {
	if f.broken[who] {
		return
	}
	unlock, err := configfile.TryLock(server.LockPath(f.m.home))
	if err != nil {
		f.t.Errorf("%s starts next to another server: %v", who, err)
		return
	}
	mux := http.NewServeMux()
	reply := func(pattern string, v any) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+moveToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(v)
		})
	}
	reply("GET /api/v1/me", model.Me{Version: "v0.3.3", PID: 4242})
	reply("GET /api/v1/nodes", []model.NodeSummary{{ID: "other"}, {ID: "node1", Local: true}})
	if who == "app" {
		reply("GET /api/v1/desktop/cli", map[string]string{"state": "installed"})
		reply("GET /api/v1/desktop/start-at-login", map[string]string{"state": "approval", "message": "Allow Knoll in Login Items."})
		mux.HandleFunc("POST /api/v1/desktop/quit", func(w http.ResponseWriter, _ *http.Request) {
			f.note("quit")
			w.WriteHeader(http.StatusAccepted)
			go f.stop()
		})
	}
	srv := httptest.NewServer(mux)
	if err := configfile.Set(f.m.home, "listen", srv.Listener.Addr().String()); err != nil {
		f.t.Error(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs, f.srv, f.unlock = who, srv, unlock
}

func (f *fakeMac) stop() {
	f.mu.Lock()
	srv, unlock := f.srv, f.unlock
	f.runs, f.srv = "", nil
	f.mu.Unlock()
	if srv != nil {
		srv.Close()
		unlock()
	}
}

// check compares the state of the Mac: who runs the server, what the command did, and which file of the service is there.
func (f *fakeMac) check(who, did string, on bool) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := strings.Join(f.did, " "); f.runs != who || got != did {
		f.t.Errorf("the server of %q runs after %q, want %q after %q\n%s", f.runs, got, who, did, f.out.String())
	}
	_, onErr := os.Stat(f.m.user.Plist())
	_, offErr := os.Stat(f.m.user.OffPlist())
	if (onErr == nil) != on || (offErr == nil) == on {
		f.t.Errorf("the plist is there: %v, the .off file: %v, want the service on: %v", onErr == nil, offErr == nil, on)
	}
}

func (f *fakeMac) file() (fc server.FileConfig, raw map[string]json.RawMessage) {
	f.t.Helper()
	fc, err := server.ReadFileConfig(f.m.home)
	if err != nil {
		f.t.Fatal(err)
	}
	if raw, err = configfile.Read(f.m.home); err != nil {
		f.t.Fatal(err)
	}
	return fc, raw
}

func TestMoveServerToAppAndBack(t *testing.T) {
	f := newFakeMac(t)
	f.start("service")
	if err := f.m.toApp(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("app", "bootout open", false)
	fc, raw := f.file()
	if !fc.RelayHost || fc.PublicURL != "https://relay.example.com" || fc.TrustedProxy != "127.0.0.1" || fc.BuiltinEngine != "off" ||
		fc.Signup != "open" || !fc.StartAtLoginOn() || fc.NodeName != "studio" || string(raw["docker_endpoint"]) != `"unix:///x.sock"` {
		t.Errorf("config.json = %+v", fc)
	}
	for _, want := range []string{"The app runs the server now (process 4242).", "Start at login: Allow Knoll in Login Items.", "knoll move-server --to service"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, f.out.String())
		}
	}
	f.did = nil
	if err := f.m.toApp(t.Context()); err != nil { // a second time: nothing to do
		t.Fatal(err)
	}
	f.check("app", "", false)

	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "quit bootstrap", true)
	f.did = nil
	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "", true)
}

// Without --relay-listen, the relay of the service uses the address that it saved in config.json. The app uses it too.
func TestMoveServerWithoutRelayListen(t *testing.T) {
	f := newFakeMac(t)
	addr := f.relay.Listener.Addr().String()
	f.args = slices.DeleteFunc(f.args, func(a string) bool { return a == "--relay-listen" || a == addr })
	if err := configfile.Set(f.m.home, "relay_listen", addr); err != nil {
		t.Fatal(err)
	}
	f.start("service")
	for _, c := range []struct {
		runs string
		move func(context.Context) error
	}{{"app", f.m.toApp}, {"service", f.m.toService}} {
		if err := c.move(t.Context()); err != nil {
			t.Fatal(err)
		}
		if fc, _ := f.file(); f.running() != c.runs || fc.RelayListen != addr || !fc.RelayHost {
			t.Fatalf("the server of %q runs, want %q, with config.json %+v", f.running(), c.runs, fc)
		}
	}
}

// A check that fails changes nothing, and no text shows the value of a variable.
func TestMoveServerRefuses(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(f *fakeMac)
		want   string
	}{
		{"options without a key", func(f *fakeMac) {
			f.args = append(f.args, "--smtp-url=smtp://u:hunter2@mail.example.com")
			f.env["KNOLL_STRIPE_SECRET_KEY"], f.env["DOCKER_HOST"], f.env["KNOLL_SIGNUP"] = "sk_hunter2", "tcp://hunter2", "invite"
		}, "--smtp-url, DOCKER_HOST, KNOLL_STRIPE_SECRET_KEY"},
		{"another version", func(f *fakeMac) {
			for bin := range f.versions {
				f.versions[bin] = "v0.3.4"
			}
		}, "the service has Knoll v0.3.3, and the app has v0.3.4"},
		{"no app", func(f *fakeMac) { f.m.app += "x" }, "Knoll.app is not at"},
		{"no desktop login", func(f *fakeMac) { f.m.gui = func() bool { return false } }, "nobody is logged in"},
		{"another folder", func(f *fakeMac) { f.args = append(f.args, "--home", "/srv/knoll") }, "Set KNOLL_HOME to the folder of the service"},
		{"both files", func(f *fakeMac) { os.WriteFile(f.m.user.OffPlist(), nil, 0o600) }, "both "},
		{"the user says no", func(f *fakeMac) { f.m.confirm = func(string) error { return errors.New("canceled") } }, "canceled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeMac(t)
			f.start("service")
			c.change(f)
			_, before := f.file()
			err := f.m.toApp(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error()+f.out.String(), "hunter2") {
				t.Errorf("a value is in the text: %v\n%s", err, f.out.String())
			}
			_, after := f.file()
			if len(after) != len(before) || after["relay_host"] != nil || f.running() != "service" || len(f.did) != 0 {
				t.Errorf("something changed: %s, %q", after, f.did)
			}
		})
	}
	f := newFakeMac(t)
	if err := os.Remove(f.m.user.Plist()); err != nil {
		t.Fatal(err)
	}
	for _, move := range []func(context.Context) error{f.m.toApp, f.m.toService} {
		if err := move(t.Context()); err == nil || !strings.Contains(err.Error(), "no launchd service") {
			t.Errorf("without a service: %v", err)
		}
	}
}

func TestMoveServerFailsAndGoesBack(t *testing.T) {
	t.Run("the app does not start", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		f.broken["app"], f.m.answerWait = true, 200*time.Millisecond
		if err := f.m.toApp(t.Context()); err == nil || !strings.Contains(err.Error(), "the service runs again") {
			t.Fatalf("error %v", err)
		}
		f.check("service", "bootout open open bootstrap", true)
		if fc, raw := f.file(); raw["relay_host"] != nil || raw["start_at_login"] != nil || fc.Signup != "invite" || fc.NodeName != "studio" {
			t.Errorf("config.json = %+v, want the old one", fc)
		}
	})
	t.Run("nothing starts", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		f.broken["app"], f.broken["service"], f.m.answerWait = true, true, 100*time.Millisecond
		err := f.m.toApp(t.Context())
		if err == nil || !strings.Contains(err.Error(), "launchctl bootstrap gui/501 "+f.m.user.Plist()) {
			t.Fatalf("error %v, want the way to repair it", err)
		}
	})
	t.Run("the service does not start", func(t *testing.T) {
		f := newFakeMac(t)
		if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
			t.Fatal(err)
		}
		f.start("app")
		f.broken["service"], f.m.answerWait = true, 200*time.Millisecond
		if err := configfile.Set(f.m.home, "relay_host", false); err != nil { // the relay of the app can be off
			t.Fatal(err)
		}
		if err := f.m.toService(t.Context()); err == nil || !strings.Contains(err.Error(), "the app runs the server again") {
			t.Fatalf("error %v", err)
		}
		f.check("app", "quit bootstrap bootout open", false)
	})
	t.Run("the versions differ on the way back", func(t *testing.T) {
		f := newFakeMac(t)
		if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
			t.Fatal(err)
		}
		f.start("app")
		f.versions["/bin/knoll"] = "v0.3.2"
		if err := f.m.toService(t.Context()); err == nil || !strings.Contains(err.Error(), "Run `knoll update` first") {
			t.Fatalf("error %v", err)
		}
		f.check("app", "", false)
	})
}

// A move that was interrupted goes on with the same command.
func TestMoveServerAfterAnInterruption(t *testing.T) {
	f := newFakeMac(t)
	if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
		t.Fatal(err)
	}
	f.start("service") // the file has its new name, and launchd still runs the service
	if err := f.m.toApp(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("app", "bootout open", false)

	f = newFakeMac(t)
	if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
		t.Fatal(err)
	}
	if err := f.m.toApp(t.Context()); err != nil { // no server runs
		t.Fatal(err)
	}
	f.check("app", "bootout open", false)

	f = newFakeMac(t) // the file is back, and launchd does not have the service
	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "bootstrap", true)
}

// The wait for the end looks at the port and at the lock of the folder.
func TestMoveServerWaitsForTheEnd(t *testing.T) {
	f := newFakeMac(t)
	f.m.stopWait = 50 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.waitEnd(t.Context(), ln.Addr().String()); err == nil || !strings.Contains(err.Error(), "still listens") {
		t.Errorf("with the port in use: %v", err)
	}
	ln.Close()
	unlock, err := configfile.TryLock(server.LockPath(f.m.home))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.waitEnd(t.Context(), ln.Addr().String()); err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Errorf("with the lock in use: %v", err)
	}
	unlock()
	if err := f.m.waitEnd(t.Context(), ln.Addr().String()); err != nil {
		t.Errorf("after the end: %v", err)
	}
}
