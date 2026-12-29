package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/launchd"
)

// openedOnce is the config.json of an app that was open one time next to a service with relayFlags.
const openedOnce = `{"listen": "127.0.0.1:7777", "node_name": "studio", "relay_host": true, "onboarded": true, "install_cli": true}`

var relayFlags = []string{"--relay-host", "--node-name=studio", "--public-url=https://relay.example.com", "--routes-url=https://*.apps.example.com",
	"--owner-email=ops@example.com", "--signup=open", "--plans=off", "--trusted-proxy=127.0.0.1", "--builtin-engine=off"}

const missingFlags = "--builtin-engine, --owner-email, --public-url, --routes-url, --trusted-proxy"

// fakeService is a service of a user. Each look takes 5 s of a fake clock.
type fakeService struct {
	user   launchd.User
	home   string
	plist  string // "": plutil cannot read the file
	loaded bool
	looks  int
	texts  []string
}

func newFakeService(t *testing.T, config string, args ...string) *fakeService {
	t.Helper()
	plist, err := json.Marshal(map[string]any{"ProgramArguments": append([]string{"/bin/knoll", "serve"}, args...)})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeService{plist: string(plist)}
	f.user = launchd.User{Home: t.TempDir(), UID: 501, Run: func(_ context.Context, program string, _ ...string) (string, error) {
		switch {
		case program == "/usr/bin/plutil" && f.plist != "":
			return f.plist, nil
		case program == "/bin/launchctl" && f.loaded:
			return "", nil
		}
		return "", errors.New("exit status 1")
	}}
	f.home = f.user.KnollHome()
	for file, text := range map[string]string{f.user.Plist(): "", filepath.Join(f.home, "config.json"): config} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// wait runs a ServiceWait. attach is one try to reach the server.
func (f *fakeService) wait(ctx context.Context, attach func(look int) *Hub) *Hub {
	now := time.Unix(0, 0)
	return ServiceWait{User: f.user, Home: f.home, Poll: time.Millisecond,
		Now:  func() time.Time { now = now.Add(5 * time.Second); return now },
		Show: func(text string) { f.texts = append(f.texts, text) },
		Attach: func() (*Hub, error) {
			f.looks++
			if hub := attach(f.looks); hub != nil {
				return hub, nil
			}
			return nil, errors.New("connection refused")
		}}.Run(ctx)
}

func TestServiceWaitLoaded(t *testing.T) {
	want := NewHub("http://127.0.0.1:1", "t")
	f := newFakeService(t, "{}")
	f.loaded = true
	if hub := f.wait(t.Context(), func(look int) *Hub {
		if look == 3 { // it starts after the app
			return want
		}
		return nil
	}); hub != want || len(f.texts) != 0 {
		t.Errorf("a service that starts: %v, texts %q", hub, f.texts)
	}

	// launchd has the service: the app waits without end, also with the same options.
	f = newFakeService(t, "{}")
	f.loaded = true
	if hub := f.wait(t.Context(), func(look int) *Hub {
		if look == 50 {
			return want
		}
		return nil
	}); hub != want {
		t.Errorf("a service that does not answer: %v after %d looks", hub, f.looks)
	}
	if len(f.texts) == 0 || !strings.Contains(f.texts[0], "launchctl kickstart -k gui/501/"+launchd.Label) || !strings.Contains(f.texts[0], f.user.Log()) {
		t.Errorf("texts %q", f.texts)
	}

	f = newFakeService(t, "{}")
	f.loaded = true
	ctx, cancel := context.WithCancel(t.Context())
	if hub := f.wait(ctx, func(int) *Hub { cancel(); return nil }); hub != nil || f.looks != 1 {
		t.Errorf("after the end of the app: %v after %d looks", hub, f.looks)
	}
}

func TestServiceWaitNotLoaded(t *testing.T) {
	never := func(int) *Hub { return nil }
	f := newFakeService(t, `{"relay_host": true, "public_url": "https://relay.example.com"}`, "--relay-host", "--public-url=https://relay.example.com")
	if hub := f.wait(t.Context(), never); hub != nil || f.looks != 3 || len(f.texts) != 0 {
		t.Errorf("with the same options: %v after %d looks (15 s), texts %q", hub, f.looks, f.texts)
	}

	// The setup of an app that was open one time next to the service saved relay_host. The other options of the relay are only
	// flags of the service: a relay in the app must not run without them.
	want := NewHub("http://127.0.0.1:1", "t")
	back := func(look int) *Hub {
		if look < 50 {
			return nil
		}
		return want // the user started the service
	}
	f = newFakeService(t, openedOnce, relayFlags...)
	if hub := f.wait(t.Context(), back); hub != want || len(f.texts) == 0 {
		t.Fatalf("with other options: %v after %d looks, texts %q", hub, f.looks, f.texts)
	}
	for _, text := range []string{missingFlags + "\n",
		"launchctl bootstrap gui/501 " + f.user.Plist(), f.user.Log(), "quit Knoll, then run:\nknoll move-server --to app"} {
		if !strings.Contains(f.texts[0], text) {
			t.Errorf("the page does not have %q:\n%s", text, f.texts[0])
		}
	}
	if strings.Contains(f.texts[0], "example.com") {
		t.Errorf("the page shows a value:\n%s", f.texts[0])
	}

	f = newFakeService(t, "{}")
	f.plist = ""
	if hub := f.wait(t.Context(), back); hub != want || len(f.texts) == 0 || !strings.Contains(f.texts[0], "cannot read the file") {
		t.Errorf("with a file that nobody can read: %v after %d looks, texts %q", hub, f.looks, f.texts)
	}
}

// The user removes the service while the app waits for it: the app starts no server, also with the same options.
func TestServiceWaitRemoved(t *testing.T) {
	want := NewHub("http://127.0.0.1:1", "t")
	f := newFakeService(t, "{}")
	hub := f.wait(t.Context(), func(look int) *Hub {
		switch look {
		case 1:
			os.Remove(f.user.Plist())
		case 9:
			return want
		}
		return nil
	})
	if hub != want || len(f.texts) == 0 || !strings.Contains(f.texts[0], "Quit Knoll and open it again") {
		t.Errorf("%v after %d looks, texts %q", hub, f.looks, f.texts)
	}
}

func TestOptionVars(t *testing.T) {
	env := []string{"PATH=/bin", "KNOLL_HOME=/k", "KNOLL_SIGNUP=open", "KNOLL_DESKTOP_LABEL=x", "DOCKER_HOST=tcp://a", "DOCKER_CONTEXT=b",
		"DOCKER_CONFIG=/d", "KNOLL_PLANS=on"}
	want := []string{"KNOLL_SIGNUP", "DOCKER_HOST", "DOCKER_CONTEXT", "KNOLL_PLANS"}
	if got := OptionVars(env); !slices.Equal(got, want) {
		t.Errorf("names %q, want %q", got, want)
	}
}
