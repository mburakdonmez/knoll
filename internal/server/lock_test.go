package server

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func shortLockWait(t *testing.T) {
	was := lockWait
	lockWait = 200 * time.Millisecond
	t.Cleanup(func() { lockWait = was })
}

// Two servers never share one state folder, also with two ports.
func TestOneServerForOneHome(t *testing.T) {
	nodes := fakeNodes(t)
	shortLockWait(t)
	cfg := testConfig(t)
	s := start(t, cfg)
	_, err := Start(context.Background(), cfg)
	var in *HomeInUseError
	if !errors.As(err, &in) || in.Home != cfg.Home || !strings.HasPrefix(err.Error(), "Another Knoll server uses the folder "+cfg.Home) {
		t.Fatalf("a second server: %v", err)
	}
	if nodes.count() != 1 {
		t.Fatalf("the second server started a runner: %d", nodes.count())
	}
	s.Close()
	start(t, cfg).Close()
}

func TestStartWaitsForAServerThatEnds(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	s := start(t, cfg)
	type result struct {
		s   *Server
		err error
	}
	second := make(chan result, 1)
	go func() {
		s2, err := Start(context.Background(), cfg)
		second <- result{s2, err}
	}()
	time.Sleep(20 * time.Millisecond) // the second start meets the lock on most runs; the result is the same without it
	s.Close()
	r := <-second
	if r.err != nil {
		t.Fatal(r.err)
	}
	r.s.Close()
}

// A start that fails gives the lock back, and so does a start whose caller leaves.
func TestFailedStartReleasesTheHome(t *testing.T) {
	fakeNodes(t)
	shortLockWait(t)
	cfg := testConfig(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	taken := cfg
	taken.Listen = busy.Addr().String()
	if _, err := Start(context.Background(), taken); err == nil {
		t.Fatal("started on a port that is in use")
	}
	taken = cfg
	taken.RelayHost, taken.RelayListen = true, busy.Addr().String()
	if _, err := Start(context.Background(), taken); err == nil {
		t.Fatal("started a relay on a port that is in use")
	}
	s := start(t, cfg)
	lockWait = time.Hour // the end of the caller ends the wait
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(10*time.Millisecond, cancel)
	if _, err := Start(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("start of a caller that left = %v", err)
	}
	s.Close()
}

// A disk without locks does not stop Knoll.
func TestStartWithoutLocks(t *testing.T) {
	fakeNodes(t)
	cfg := testConfig(t)
	if err := os.Mkdir(LockPath(cfg.Home), 0o700); err != nil { // no file: the lock fails with another error
		t.Fatal(err)
	}
	start(t, cfg)
}

// The options of a service go into config.json, and OptionDiff names those that have no key.
func TestWithOptions(t *testing.T) {
	home := filepath.Join(t.TempDir(), "knoll")
	none := func(string) string { return "" }
	want := Defaults(home)
	want.RelayHost, want.Listen, want.RelayListen, want.BuiltinEngine = true, "127.0.0.1:17777", "127.0.0.1:17780", "off"
	want.Relay.PublicURL, want.Relay.RoutesURL, want.Relay.TrustedProxy = "https://relay.example.com", "https://*.apps.example.com", "127.0.0.1"
	want.Relay.OwnerEmail, want.Relay.Signup = "ops@example.com", "open"
	old := FileConfig{Plans: "on", Signup: "invite", NoRunner: true, SecretVersions: 3, Onboarded: true}
	want.Relay.SecretVersions = 3
	fc := old.WithOptions(want)
	if fc.Plans != "off" || fc.Signup != "open" || fc.NoRunner || !fc.Onboarded || fc.Runtime != "" {
		t.Fatalf("config.json = %+v", fc)
	}
	got, err := ConfigFor(home, fc, none)
	if err != nil || !reflect.DeepEqual(got, want) || len(OptionDiff(got, want)) != 0 {
		t.Fatalf("config %+v, %v, want %+v", got, err, want)
	}

	want.PortIdleTimeout, want.Relay.SMTPURL, want.Relay.StripeSecretKey = time.Minute, "smtp://u:password@mail.example.com", "sk_x"
	if got, err = ConfigFor(home, old.WithOptions(want), none); err != nil {
		t.Fatal(err)
	}
	if diff := OptionDiff(want, got); !slices.Equal(diff, []string{"--port-idle-timeout", "KNOLL_STRIPE_SECRET_KEY", "--smtp-url"}) {
		t.Fatalf("options without a key = %q", diff)
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[Config](), reflect.TypeFor[RelayConfig]()} {
		for i := range typ.NumField() {
			switch f := typ.Field(i); f.Type.Kind() {
			case reflect.String, reflect.Bool, reflect.Int, reflect.Int64, reflect.Float64:
				if optionNames[f.Name] == "" {
					t.Errorf("optionNames has no flag for %s", f.Name)
				}
			}
		}
	}
}

// A service without --relay-listen: the app uses the address that the relay of the service saved.
func TestWithOptionsKeepsTheRelayAddress(t *testing.T) {
	fakeNodes(t)
	asked := relayListens(t)
	cfg := testConfig(t)
	cfg.RelayHost = true // as from --relay-host
	start(t, cfg).Close()
	fc, err := ReadFileConfig(cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	none := func(string) string { return "" }
	service, err := ConfigFor(cfg.Home, fc, none)
	if err != nil {
		t.Fatal(err)
	}
	service.RelayHost, service.Listen, service.Relay.SecretsStore = true, anyPort, "file:plain"
	app, err := ConfigFor(cfg.Home, fc.WithOptions(service), none)
	if err != nil || app.RelayListen != DefaultRelayListen || len(OptionDiff(service, app)) != 0 {
		t.Fatalf("the app gets %+v, %v, want %+v", app, err, service)
	}
	start(t, app)
	wantListens(t, asked, DefaultRelayListen, DefaultRelayListen)
}
