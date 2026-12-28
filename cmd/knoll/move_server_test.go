package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	refuse   int             // launchd refuses so many bootstraps
	bootout  func()          // the end of the service
	stopErr  error           // of bootout: launchd keeps the service
	noNode   string          // the server of "app" or "service" has no node

	mu     sync.Mutex
	did    []string // the changes: bootout, bootstrap, open, quit
	runs   string   // "app", "service", "terminal" or "" for no server
	loaded bool     // launchd has the service
	job    int      // the process of the service, 0 when launchctl prints none
	pid    int      // of the last server
	ending int      // the process of a server that ends: it must not get the token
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
	f.bootout = f.stop
	t.Setenv("KNOLL_PUBLIC_URL", "https://terminal.example.com") // no variable of the terminal gets into the app
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	f.m = &serverMove{out: &f.out, confirm: func(string) error { return nil }, user: launchd.User{Home: user, UID: 501, Run: f.run},
		home: filepath.Join(user, ".knoll"), app: filepath.Join(user, "Applications", "Knoll.app"), gui: func() bool { return true },
		poll: time.Millisecond, stopWait: 20 * time.Second, answerWait: 40 * time.Second}
	appKnoll := filepath.Join(f.m.app, "Contents", "Resources", "bin", "knoll")
	for file, text := range map[string]string{
		f.m.user.Plist(): "plist", appKnoll: "", filepath.Join(f.m.home, "local-token"): moveToken, filepath.Join(f.m.home, "node-id"): "node1\n",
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
	case cmd == "launchctl print gui/501/"+launchd.Label:
		if !f.setLoaded(nil) {
			return "", errors.New("launchctl: exit status 113: Could not find service")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.job != 0 {
			return fmt.Sprintf("gui/501/%s = {\n\tstate = running\n\tpid = %d\n}\n", launchd.Label, f.job), nil
		}
	case cmd == "launchctl bootout gui/501/"+launchd.Label:
		f.note("bootout")
		if f.stopErr != nil {
			f.bootout()
			return "", f.stopErr
		}
		if off := false; !f.setLoaded(&off) {
			return "", errors.New("launchctl: exit status 3: No such process")
		}
		f.bootout()
	case cmd == "launchctl bootstrap gui/501 "+f.m.user.Plist():
		f.note("bootstrap")
		if _, err := os.Stat(f.m.user.Plist()); err != nil {
			return "", err
		}
		if f.refuse > 0 || f.running() == "service" {
			f.refuse--
			return "", errors.New("launchctl: exit status 5: Input/output error")
		}
		on := true
		f.setLoaded(&on)
		if f.running() == "" {
			f.start("service")
		}
	case strings.HasPrefix(cmd, "env -i HOME=") && strings.HasSuffix(cmd, " /usr/bin/open -g "+f.m.app):
		f.note("open")
		if strings.Contains(cmd, "KNOLL_") || strings.Contains(cmd, "DOCKER_") {
			f.t.Errorf("a variable of the terminal is in %s", cmd)
		}
		if f.running() == "" {
			f.start("app")
		}
	default:
		f.t.Errorf("runs %s", cmd)
	}
	return "", nil
}

func (f *fakeMac) note(what string) { f.mu.Lock(); defer f.mu.Unlock(); f.did = append(f.did, what) }

// setLoaded reports whether launchd had the service, and changes that when to is not nil.
func (f *fakeMac) setLoaded(to *bool) (was bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	was = f.loaded
	if to != nil {
		f.loaded = *to
	}
	return was
}

// openApp locks the folder as an open app does.
func (f *fakeMac) openApp() (quit func()) {
	quit, err := configfile.TryLock(server.DesktopLockPath(f.m.home))
	if err != nil {
		f.t.Fatal(err)
	}
	return quit
}

// end marks the server that runs now as one that ends.
func (f *fakeMac) end() { f.mu.Lock(); defer f.mu.Unlock(); f.ending = f.pid }

func (f *fakeMac) running() string { f.mu.Lock(); defer f.mu.Unlock(); return f.runs }

// start is a server of who. As the real one, it locks the home and writes its address into config.json.
func (f *fakeMac) start(who string) {
	if f.broken[who] {
		if who == "app" { // it is open and shows its error
			f.t.Cleanup(f.openApp())
		}
		return
	}
	unlock, err := configfile.TryLock(server.LockPath(f.m.home))
	if err != nil {
		f.t.Errorf("%s starts next to another server: %v", who, err)
		return
	}
	if who == "app" {
		free, app := unlock, f.openApp()
		unlock = func() { free(); app() }
	}
	f.mu.Lock()
	f.pid++
	pid := f.pid
	if who == "service" {
		f.loaded, f.job = true, pid
	}
	f.mu.Unlock()
	mux := http.NewServeMux()
	reply := func(pattern string, v any) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			if f.ending == pid {
				f.t.Errorf("%s of %s goes to a server that ends", pattern, who)
			}
			f.mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+moveToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(v)
		})
	}
	reply("GET /api/v1/me", model.Me{Version: "v0.3.3", PID: pid})
	reply("GET /api/v1/settings", model.Settings{InApp: who == "app"})
	if f.noNode != who {
		reply("GET /api/v1/nodes/node1/api/v1/node", model.NodeInfo{})
	}
	if who == "app" {
		reply("GET /api/v1/desktop/start-at-login", map[string]string{"state": "approval", "message": "Allow Knoll in Login Items."})
		mux.HandleFunc("POST /api/v1/desktop/quit", func(w http.ResponseWriter, _ *http.Request) {
			f.note("quit")
			f.end()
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

func (f *fakeMac) config() string {
	f.t.Helper()
	b, err := os.ReadFile(configfile.Path(f.m.home))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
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
	for _, want := range []string{"The app runs the server now (process 2).", "Start at login: Allow Knoll in Login Items.", "knoll move-server --to service"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, f.out.String())
		}
	}
	f.did = nil
	f.out.Reset()
	if err := f.m.toApp(t.Context()); err != nil { // a second time: nothing to do
		t.Fatal(err)
	}
	f.check("app", "", false)
	if strings.Contains(f.out.String(), "are different") {
		t.Errorf("the same options:\n%s", f.out.String())
	}

	// The operator changes an option in the app: both directions name it without its value.
	if err := configfile.Set(f.m.home, "public_url", "https://new.example.com"); err != nil {
		t.Fatal(err)
	}
	f.out.Reset()
	if err := f.m.toApp(t.Context()); err != nil {
		t.Fatal(err)
	}
	if out := f.out.String(); !strings.Contains(out, "a move uses the ones of the service: --public-url\n") {
		t.Errorf("the output does not name the option:\n%s", out)
	}
	f.out.Reset()
	f.m.confirm = func(string) error {
		if out := f.out.String(); !strings.Contains(out, "a move uses the ones of the service: --public-url\n") || strings.Contains(out, "example.com") {
			t.Errorf("the output before the question:\n%s", out)
		}
		return nil
	}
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
		{"a wrong option", func(f *fakeMac) { f.args = append(f.args, "--trusted-proxy=hunter2") }, "does not accept the options"},
		{"a service that does not answer", func(f *fakeMac) { f.stop() }, "launchctl kickstart -k gui/501/"},
		{"a server of a terminal", func(f *fakeMac) { off := false; f.setLoaded(&off) }, "not in the app and not in the service"},
		{"another version", func(f *fakeMac) {
			for bin := range f.versions {
				f.versions[bin] = "v0.3.4"
			}
		}, "the service has Knoll v0.3.3, and the app has v0.3.4. Run `/bin/knoll update --version 0.3.4`"},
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
			before, runs := f.config(), f.running()
			err := f.m.toApp(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error()+f.out.String(), "hunter2") {
				t.Errorf("a value is in the text: %v\n%s", err, f.out.String())
			}
			if after := f.config(); after != before || f.running() != runs || len(f.did) != 0 {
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
		begin := time.Now()
		err := f.m.toApp(t.Context())
		if err == nil || !strings.Contains(err.Error(), "the service runs again") || !strings.Contains(err.Error(), "If Knoll is open, quit it") ||
			!strings.Contains(err.Error(), filepath.Join(f.m.home, "logs", "desktop.log")) {
			t.Fatalf("error %v", err)
		}
		if took := time.Since(begin); took >= f.m.stopWait {
			t.Errorf("the way back took %s: it waits for an app that has no server", took)
		}
		f.check("service", "bootout open bootstrap", true)
		if fc, raw := f.file(); raw["relay_host"] != nil || raw["start_at_login"] != nil || fc.Signup != "invite" || fc.NodeName != "studio" {
			t.Errorf("config.json = %+v, want the old one", fc)
		}
	})
	t.Run("Ctrl-C while the service ends", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		ctx, cancel := context.WithCancel(t.Context())
		f.bootout = func() { f.end(); cancel(); time.AfterFunc(20*time.Millisecond, f.stop) }
		f.refuse = 2 // launchd is not ready at once
		if err := f.m.toApp(ctx); err == nil || !strings.Contains(err.Error(), "the service runs again") {
			t.Fatalf("error %v", err)
		}
		f.check("service", "bootout bootstrap bootstrap bootstrap", true)
		if f.pid != 2 {
			t.Errorf("the process %d answers, want a new one", f.pid)
		}
	})
	for _, name := range []string{"bootout fails", "Ctrl-C during bootout"} {
		t.Run(name, func(t *testing.T) {
			f := newFakeMac(t)
			f.start("service")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.stopErr, f.bootout = errors.New("launchctl: exit status 1"), func() {}
			if name != "bootout fails" {
				f.bootout = cancel
			}
			if err := f.m.toApp(ctx); err == nil || !strings.Contains(err.Error(), "the service still runs (process 1)") {
				t.Fatalf("error %v", err)
			}
			f.check("service", "bootout", true)
			if fc, raw := f.file(); raw["relay_host"] != nil || raw["start_at_login"] != nil || fc.Signup != "invite" {
				t.Errorf("config.json = %+v, want the old one", fc)
			}
		})
	}
	t.Run("bootout gives an error, but the service ends slowly", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		f.m.poll = 20 * time.Millisecond
		f.bootout = func() { time.AfterFunc(20*f.m.poll, f.stop) }
		f.stopErr = errors.New("launchctl: exit status 36: Operation now in progress")
		if err := f.m.toApp(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.check("app", "bootout open", false)
	})
	t.Run("the service does not end", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		f.bootout = func() {}
		f.m.stopWait, f.m.answerWait = 20*time.Millisecond, 50*time.Millisecond
		if err := f.m.toApp(t.Context()); err == nil || !strings.Contains(err.Error(), "the old server (process 1) still answers") {
			t.Fatalf("error %v, want no claim that the service runs again", err)
		}
	})
	t.Run("nothing starts", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("service")
		f.broken["app"], f.broken["service"], f.m.answerWait = true, true, 100*time.Millisecond
		err := f.m.toApp(t.Context())
		if err == nil || !strings.Contains(err.Error(), "launchctl kickstart -k gui/501/"+launchd.Label) {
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
	t.Run("an installed service does not start, and the app ran the server", func(t *testing.T) {
		f := newFakeMac(t)
		f.start("app")
		f.broken["service"], f.m.answerWait = true, 200*time.Millisecond
		if err := f.m.toService(t.Context()); err == nil || !strings.Contains(err.Error(), "the app runs the server again") {
			t.Fatalf("error %v", err)
		}
		f.check("app", "quit bootstrap bootout open", false)
		for _, want := range []string{"The service is off now, also at the next login. Its file is " + f.m.user.OffPlist(), "Start at login: Allow Knoll in Login Items."} {
			if !strings.Contains(f.out.String(), want) {
				t.Errorf("the output has no %q:\n%s", want, f.out.String())
			}
		}
	})
	t.Run("an installed service does not start, and no app ran", func(t *testing.T) {
		f := newFakeMac(t)
		f.broken["service"], f.m.answerWait = true, 50*time.Millisecond
		before := f.config()
		err := f.m.toService(t.Context())
		if err == nil || !strings.Contains(err.Error(), "launchctl kickstart -k gui/501/"+launchd.Label) || !strings.Contains(err.Error(), f.m.user.Log()) {
			t.Fatalf("error %v, want the log and the start command", err)
		}
		f.check("", "bootstrap", true)
		if after := f.config(); after != before {
			t.Errorf("config.json = %s", after)
		}
	})
	t.Run("the versions differ on the way back", func(t *testing.T) {
		f := newFakeMac(t)
		if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
			t.Fatal(err)
		}
		f.start("app")
		for version, want := range map[string]string{"v0.3.2": "Run `/bin/knoll update --version 0.3.3`", "v0.3.4": "Update the app"} {
			f.versions["/bin/knoll"] = version
			if err := f.m.toService(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("a service with %s: %v, want %q", version, err, want)
			}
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
	f.start("service") // the same state, and the user wants the service back
	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "", true)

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

// The app has the server, and launchd starts the service again and again: it must not take the server during the move.
func TestMoveServerToALoadedService(t *testing.T) {
	f := newFakeMac(t)
	f.start("app")
	f.loaded, f.bootout = true, func() {}
	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "bootout quit bootstrap", true)
}

// An open app that does not run the server stops both directions before a change.
func TestMoveServerWithAnOpenApp(t *testing.T) {
	f := newFakeMac(t)
	f.start("service")
	quit := f.openApp() // it uses the server of the service
	before := f.config()
	if err := f.m.toApp(t.Context()); err == nil || !strings.Contains(err.Error(), "Quit it first") {
		t.Errorf("to the app: %v", err)
	}
	f.check("service", "", true)
	f.stop() // the app waits for the service now
	if err := f.m.toService(t.Context()); err == nil || !strings.Contains(err.Error(), "Quit it first") {
		t.Errorf("to the service: %v", err)
	}
	f.check("", "", true)
	if after := f.config(); after != before {
		t.Errorf("config.json = %s", after)
	}
	quit()
	f.start("service")
	if err := f.m.toApp(t.Context()); err != nil {
		t.Errorf("after the quit: %v", err)
	}
}

// launchd has the service, but the server that answers is another process: a knoll serve of a terminal has the folder.
func TestMoveServerWithAnotherServer(t *testing.T) {
	f := newFakeMac(t)
	f.start("terminal")
	f.loaded, f.job = true, 99
	for _, move := range []func(context.Context) error{f.m.toApp, f.m.toService} {
		if err := move(t.Context()); err == nil || !strings.Contains(err.Error(), "not in the app and not in the service") {
			t.Errorf("error %v", err)
		}
	}
	f.check("terminal", "", true)
	f.job = 0 // launchctl prints no process: that proves nothing
	if err := f.m.toService(t.Context()); err != nil || !strings.Contains(f.out.String(), "The service runs the server already.") {
		t.Errorf("without a process id: %v\n%s", err, f.out.String())
	}
}

// The user moved to the app, changed an option there and quit it: the command names the option before it asks.
func TestMoveServerToAppNamesChangedOptions(t *testing.T) {
	f := newFakeMac(t)
	f.start("service")
	if err := f.m.toApp(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.stop()
	if err := configfile.Set(f.m.home, "public_url", "https://new.example.com"); err != nil {
		t.Fatal(err)
	}
	before := f.config()
	f.out.Reset()
	f.m.confirm = func(string) error { return errors.New("canceled") }
	if err := f.m.toApp(t.Context()); err == nil || err.Error() != "canceled" {
		t.Fatalf("error %v", err)
	}
	if out := f.out.String(); !strings.Contains(out, "a move uses the ones of the service: --public-url\n") || strings.Contains(out, "example.com") {
		t.Errorf("the output before the question:\n%s", out)
	}
	if after := f.config(); after != before {
		t.Errorf("config.json = %s, want no change", after)
	}
}

// An app whose node did not start can give the server back. The node of the new server must answer.
func TestMoveServerAsksTheNodeOfTheNewServer(t *testing.T) {
	f := newFakeMac(t)
	if err := os.Rename(f.m.user.Plist(), f.m.user.OffPlist()); err != nil {
		t.Fatal(err)
	}
	f.noNode = "app"
	f.start("app")
	if err := f.m.toService(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check("service", "quit bootstrap", true)

	f.did, f.m.answerWait = nil, 200*time.Millisecond
	if err := f.m.toApp(t.Context()); err == nil || !strings.Contains(err.Error(), "the node of this Mac does not answer") {
		t.Fatalf("error %v", err)
	}
	f.check("service", "bootout open quit bootstrap", true)
}

// A closed output does not end the command: the write gives an error.
func TestMoveServerClosedOutput(t *testing.T) {
	if os.Getenv("KNOLL_TEST_CLOSED_OUTPUT") == "1" {
		cmd := moveServerCommand()
		cmd.SetArgs([]string{}) // not nil: cobra then takes the flags of this test binary
		cmd.SetErr(io.Discard)
		cmd.SetOut(io.Discard)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--to app or --to service") {
			t.Errorf("without --to: %v", err)
		}
		if _, err := os.Stdout.WriteString("text\n"); err == nil {
			t.Error("the output is not closed")
		}
		return
	}
	if os.Getuid() == 0 {
		t.Skip("the command refuses root")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	defer w.Close()
	home := tempDir(t)
	child := exec.Command(os.Args[0], "-test.run=^TestMoveServerClosedOutput$")
	child.Env = append(os.Environ(), "KNOLL_TEST_CLOSED_OUTPUT=1", "HOME="+home, "KNOLL_HOME="+filepath.Join(home, ".knoll"))
	child.Stdout = w
	if err := child.Run(); err != nil {
		t.Errorf("the process with a closed output: %v", err)
	}
}

// The wait for the end looks at the port and at the lock of the folder.
func TestMoveServerWaitsForTheEnd(t *testing.T) {
	f := newFakeMac(t)
	f.m.stopWait = 50 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := configfile.Set(f.m.home, "listen", ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if err := f.m.waitEnd(t.Context(), false); err == nil || !strings.Contains(err.Error(), "still listens") {
		t.Errorf("with the port in use: %v", err)
	}
	ln.Close()
	unlock, err := configfile.TryLock(server.LockPath(f.m.home))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.waitEnd(t.Context(), false); err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Errorf("with the lock in use: %v", err)
	}
	unlock()
	if err := f.m.waitEnd(t.Context(), false); err != nil {
		t.Errorf("after the end: %v", err)
	}
}

// Only the program that locks the folder gets the local token, and only a refused connection means that no server runs.
func TestMoveServerAsksOnlyTheServerOfTheFolder(t *testing.T) {
	f := newFakeMac(t)
	if a, err := f.m.ask(t.Context()); a.pid != 0 || err != nil {
		t.Errorf("without a server: %+v, %v", a, err)
	}
	var got atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got.Add(1)
		<-r.Context().Done() // no answer
	}))
	defer other.Close()
	if err := configfile.Set(f.m.home, "listen", other.Listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.ask(t.Context()); err == nil || !strings.Contains(err.Error(), "does not lock the folder") || got.Load() != 0 {
		t.Errorf("another program has the port: %v, and it got %d requests", err, got.Load())
	}
	unlock, err := configfile.TryLock(server.LockPath(f.m.home))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if a, err := f.m.ask(ctx); a.pid != 0 || err == nil {
		t.Errorf("a server that does not answer in time: %+v, %v", a, err)
	}
}
