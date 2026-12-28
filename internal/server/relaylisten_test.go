package server

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// busyAddr is an address that another program holds, for relayListens.
const busyAddr = "127.0.0.1:7799"

// relayListens returns the addresses that the server asked for, without anyPort. Each of them gets a free port of
// 127.0.0.1, so no test opens the real port of a relay or a port on all interfaces.
func relayListens(t *testing.T) (asked func() []string) {
	t.Helper()
	var mu sync.Mutex
	var addrs []string
	prev := netListen
	netListen = func(network, addr string) (net.Listener, error) {
		if addr != anyPort {
			mu.Lock()
			addrs = append(addrs, addr)
			mu.Unlock()
		}
		if addr == busyAddr {
			return nil, &net.OpError{Op: "listen", Net: network, Err: syscall.EADDRINUSE}
		}
		return prev(network, anyPort)
	}
	t.Cleanup(func() { netListen = prev })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(addrs)
	}
}

func wantListens(t *testing.T, asked func() []string, want ...string) {
	t.Helper()
	if got := asked(); !slices.Equal(got, want) {
		t.Fatalf("the relay listened on %q, want %q", got, want)
	}
}

func savedRelayListen(t *testing.T, home string) string {
	t.Helper()
	fc, err := ReadFileConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	return fc.RelayListen
}

// startRelayAgain starts a server with a relay on home, as a new `knoll serve --relay-host` does.
func startRelayAgain(t *testing.T, home string) *Server {
	t.Helper()
	cfg, err := configFromHome(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen, cfg.RelayHost, cfg.Relay.SecretsStore = anyPort, true, "file:plain"
	return start(t, cfg)
}

// putSettings sends in to the settings API and returns the status.
func putSettings(t *testing.T, s *Server, in any) int {
	t.Helper()
	return do(t, "PUT", s.LocalURL()+"/api/v1/settings", s.LocalToken(), in, nil)
}

func hasRelayDB(t *testing.T, home string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(home, "relay.db"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// logBuffer is a log that goroutines of a server can write while a test reads it.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureLog collects the log of the servers that start after it.
func captureLog(t *testing.T) *logBuffer {
	t.Helper()
	l := &logBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(l, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return l
}

const (
	// stillOpen is in the warning about a saved [::]:7780.
	stillOpen = "the relay is open to other machines"
	// cutOff is in the warning that other machines cannot connect.
	cutOff = "it now listens on this machine only"
)

// A new relay saves its address before relay.db exists, and keeps it.
func TestNewRelayKeepsItsAddress(t *testing.T) {
	fakeNodes(t)
	log := captureLog(t)
	asked := relayListens(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	s := start(t, cfg)
	if got := savedRelayListen(t, cfg.Home); got != DefaultRelayListen || !hasRelayDB(t, cfg.Home) {
		t.Fatalf("after the first start: relay_listen %q, relay.db there: %v", got, hasRelayDB(t, cfg.Home))
	}
	s.Close()
	startRelayAgain(t, cfg.Home)
	wantListens(t, asked, DefaultRelayListen, DefaultRelayListen)
	if strings.Contains(log.String(), cutOff) {
		t.Fatalf("a new relay cuts nobody off, but the log says so:\n%s", log)
	}
}

func TestRelayOffAndOnKeepsItsAddress(t *testing.T) {
	for _, c := range []struct {
		name string
		all  bool // send all settings back, as the UI does
	}{{"one setting", false}, {"all settings", true}} {
		t.Run(c.name, func(t *testing.T) {
			fakeNodes(t)
			asked := relayListens(t)
			cfg := testConfig(t)
			s := start(t, cfg)
			for _, on := range []bool{true, false, true} {
				var in model.Settings
				if c.all {
					in = s.Settings()
				}
				in.RelayHost = &on
				if code := putSettings(t, s, in); code != 200 {
					t.Fatalf("relay %v = %d", on, code)
				}
				if got := savedRelayListen(t, cfg.Home); got != DefaultRelayListen {
					t.Fatalf("relay %v: relay_listen %q", on, got)
				}
			}
			wantListens(t, asked, DefaultRelayListen, DefaultRelayListen)
		})
	}
}

// A new address that is busy brings the old one back.
func TestRelayAddressAfterARollback(t *testing.T) {
	fakeNodes(t)
	asked := relayListens(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	s := start(t, cfg)
	if code := putSettings(t, s, model.Settings{RelayListen: busyAddr}); code != 409 {
		t.Fatalf("busy address = %d", code)
	}
	if s.RelayAddr() == "" {
		t.Fatal("the relay does not run after the rollback")
	}
	wantListens(t, asked, DefaultRelayListen, busyAddr, DefaultRelayListen)
	if got := savedRelayListen(t, cfg.Home); got != DefaultRelayListen {
		t.Fatalf("relay_listen %q", got)
	}
}

// A start that fails does not change the saved address.
func TestRelayAddressAfterAFailedStart(t *testing.T) {
	fakeNodes(t)
	asked := relayListens(t)
	cfg := testConfig(t)
	cfg.Relay.PublicURL = "http://" // the relay refuses a URL without a host
	s := start(t, cfg)
	on := true
	if code := putSettings(t, s, model.Settings{RelayHost: &on}); code != 409 {
		t.Fatalf("relay on = %d", code)
	}
	if err := os.WriteFile(filepath.Join(cfg.Home, "relay.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := putSettings(t, s, model.Settings{RelayHost: &on}); code != 409 {
		t.Fatalf("relay on again = %d", code)
	}
	wantListens(t, asked, DefaultRelayListen, DefaultRelayListen)
}

// When Knoll cannot save the address, the relay does not start, and there is no relay.db.
func TestRelayNeedsItsSavedAddress(t *testing.T) {
	fakeNodes(t)
	relayListens(t)
	cfg := testConfig(t)
	cfg.RelayHost = true
	if err := os.Mkdir(configfile.Path(cfg.Home)+".lock", 0o700); err != nil { // no write of config.json works now
		t.Fatal(err)
	}
	if s, err := Start(t.Context(), cfg); err == nil {
		s.Close()
		t.Fatal("the server started")
	}
	if hasRelayDB(t, cfg.Home) {
		t.Fatal("the relay made relay.db")
	}
}

// An address of the user stays as it is, and Knoll does not copy it from a flag or a variable to config.json.
func TestRelayListenOfTheUser(t *testing.T) {
	const addr = "0.0.0.0:7790"
	for _, c := range []struct {
		name            string
		flag, env, file string
	}{
		{name: "flag", flag: addr},
		{name: "variable", env: addr},
		{name: "config.json", file: addr},
		{name: "flag over config.json", flag: addr, file: "127.0.0.1:7791"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeNodes(t)
			asked := relayListens(t)
			t.Setenv("KNOLL_RELAY_LISTEN", c.env)
			home := tempHome(t)
			if err := UpdateFileConfig(home, func(f *FileConfig) error { f.RelayListen = c.file; return nil }); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				cfg, err := configFromHome(home)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Listen, cfg.RelayHost, cfg.Relay.SecretsStore = anyPort, true, "file:plain"
				if c.flag != "" {
					cfg.RelayListen = c.flag // what serveConfig does with --relay-listen
				}
				s := start(t, cfg)
				in := s.Settings() // the UI sends all settings back
				notch := !*in.NotchView
				in.NotchView = &notch
				if code := putSettings(t, s, in); code != 200 {
					t.Fatalf("settings = %d", code)
				}
				s.Close()
				if got := savedRelayListen(t, home); got != c.file {
					t.Fatalf("relay_listen in config.json = %q, want %q", got, c.file)
				}
			}
			wantListens(t, asked, addr, addr)
		})
	}
}

// The relay keeps a saved [::]:7780, and each start warns while config.json has it, also when a variable gives the same
// address. Another open address gives no warning.
func TestSavedOpenRelayAddress(t *testing.T) {
	const open = "[::]:7780"
	for _, c := range []struct {
		name, file, env, asked string
		warnings               int // after two starts
	}{
		{"config.json", open, "", open, 2},
		{"0.0.0.0 in config.json", "0.0.0.0:7780", "", "0.0.0.0:7780", 0},
		{"variable", "", open, open, 0},
		{"variable and config.json", open, open, open, 2},
		{"variable over config.json", open, DefaultRelayListen, DefaultRelayListen, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeNodes(t)
			log := captureLog(t)
			asked := relayListens(t)
			t.Setenv("KNOLL_RELAY_LISTEN", c.env)
			home := tempHome(t)
			if err := UpdateFileConfig(home, func(f *FileConfig) error { f.RelayListen = c.file; return nil }); err != nil {
				t.Fatal(err)
			}
			startRelayAgain(t, home).Close()
			startRelayAgain(t, home).Close()
			wantListens(t, asked, c.asked, c.asked)
			if got := savedRelayListen(t, home); got != c.file {
				t.Fatalf("relay_listen in config.json = %q, want %q", got, c.file)
			}
			if n := strings.Count(log.String(), stillOpen); n != c.warnings {
				t.Fatalf("%d warnings after two starts, want %d:\n%s", n, c.warnings, log)
			}
		})
	}
}

// A home with a relay.db and no address gets the default too, and one warning says that other machines cannot connect.
func TestOldRelayWithoutAnAddress(t *testing.T) {
	fakeNodes(t)
	log := captureLog(t)
	asked := relayListens(t)
	home := tempHome(t)
	if err := os.WriteFile(filepath.Join(home, "relay.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	startRelayAgain(t, home).Close()
	startRelayAgain(t, home)
	wantListens(t, asked, DefaultRelayListen, DefaultRelayListen)
	if got := savedRelayListen(t, home); got != DefaultRelayListen {
		t.Fatalf("relay_listen %q", got)
	}
	if n := strings.Count(log.String(), cutOff); n != 1 {
		t.Fatalf("%d warnings after two starts, want 1:\n%s", n, log)
	}
}
