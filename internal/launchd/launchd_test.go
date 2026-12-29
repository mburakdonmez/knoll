package launchd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// userWith is a user whose plist reads as this JSON.
func userWith(t *testing.T, plist string) User {
	t.Helper()
	u := User{Home: t.TempDir(), UID: 501}
	u.Run = func(_ context.Context, program string, args ...string) (string, error) {
		if program == "/bin/launchctl" && slices.Equal(args, []string{"print", "gui/501/" + Label}) {
			return "", errors.New("exit status 113")
		}
		if program != "/usr/bin/plutil" || !slices.Equal(args, []string{"-convert", "json", "-o", "-", u.Plist()}) {
			t.Errorf("runs %s %q", program, args)
		}
		if plist == "" {
			return "", errors.New("exit status 1")
		}
		return plist, nil
	}
	if err := os.MkdirAll(filepath.Dir(u.Plist()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(u.Plist(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestReadService(t *testing.T) {
	for _, c := range []struct{ name, plist, home string }{
		{"of install.sh", `{"ProgramArguments": ["/bin/knoll", "serve"], "EnvironmentVariables": {"PATH": "/usr/bin"}}`, ""},
		{"the variable", `{"ProgramArguments": ["/bin/knoll", "serve"], "EnvironmentVariables": {"KNOLL_HOME": "/srv/a"}}`, "/srv/a"},
		{"the flag wins", `{"ProgramArguments": ["/bin/knoll", "serve", "--home", "/srv/b"], "EnvironmentVariables": {"KNOLL_HOME": "/srv/a"}}`, "/srv/b"},
		{"the flag with =", `{"Program": "/bin/knoll", "ProgramArguments": ["knoll", "serve", "--home=/srv/c", "--plans=off"]}`, "/srv/c"},
	} {
		u := userWith(t, c.plist)
		if c.home == "" {
			c.home = u.KnollHome()
		}
		s, err := u.Read(context.Background(), u.Plist())
		if err != nil || s.Program != "/bin/knoll" || s.Args[0] != "serve" || s.Home != c.home {
			t.Errorf("%s: %+v, %v, want the home %s", c.name, s, err, c.home)
			continue
		}
		if st := u.Look(context.Background(), c.home); !st.Installed || st.Loaded || st.Service == nil {
			t.Errorf("%s: for its home %+v", c.name, st)
		}
		if st := u.Look(context.Background(), filepath.Join(u.Home, "other")); st.Installed {
			t.Errorf("%s: for another home %+v", c.name, st)
		}
	}
}

func TestServiceNotInstalled(t *testing.T) {
	u := userWith(t, "")
	if st := u.Look(context.Background(), u.KnollHome()); !st.Installed || st.Service != nil {
		t.Errorf("a plist that plutil cannot read = %+v", st)
	}
	if err := os.Rename(u.Plist(), u.OffPlist()); err != nil {
		t.Fatal(err)
	}
	if st := u.Look(context.Background(), u.KnollHome()); st.Installed {
		t.Errorf("a service that is off = %+v", st)
	}
	// The environment can have a key: no error shows a value.
	u = userWith(t, `{"EnvironmentVariables": "sk_secret"}`)
	if _, err := u.Read(context.Background(), u.Plist()); err == nil || strings.Contains(err.Error(), "sk_secret") {
		t.Errorf("error %v", err)
	}
}

func TestJob(t *testing.T) {
	for _, c := range []struct {
		out    string
		err    error
		loaded bool
		pid    int
	}{
		{"gui/501/x = {\n\tactive count = 1\n\tstate = running\n\n\tpid = 4711\n\timmediate reason = speculative\n}\n", nil, true, 4711},
		{"gui/501/x = {\n\tstate = spawn scheduled\n\tlast exit code = 1\n}\n", nil, true, 0},
		{"", errors.New("exit status 113"), false, 0},
	} {
		u := User{UID: 501, Run: func(context.Context, string, ...string) (string, error) { return c.out, c.err }}
		if loaded, pid := u.Job(t.Context()); loaded != c.loaded || pid != c.pid || u.Loaded(t.Context()) != c.loaded {
			t.Errorf("%q: %v, %d", c.out, loaded, pid)
		}
	}
}

// The options that are only flags or variables of the service are missing in the config.json of the app. No text has a value.
func TestOptionsDiffFile(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"relay_host": true, "public_url": "https://relay.example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Service{Args: []string{"serve", "--relay-host", "--public-url=https://relay.example.com", "--owner-email", "ops@example.com"},
		Env: map[string]string{"PATH": "/bin", "LC_ALL": "C", "KNOLL_BUILTIN_ENGINE": "off", "KNOLL_SMTP_URL": "smtp://hunter2", "DOCKER_HOST": "tcp://hunter2"}}
	o, err := s.Options(home)
	if err != nil {
		t.Fatal(err)
	}
	names, err := o.DiffFile(home)
	if want := []string{"--builtin-engine", "--owner-email", "--smtp-url", "DOCKER_HOST"}; err != nil || !slices.Equal(names, want) {
		t.Errorf("the options %q, %v, want %q", names, err, want)
	}
	for _, args := range [][]string{{"serve", "--public-url=hunter2"}, {"serve", "--hunter2"}, {"hunter2"}} {
		if _, err := (&Service{Args: args}).Options(home); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: error %v", args, err)
		}
	}
}
