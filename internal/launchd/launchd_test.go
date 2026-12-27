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
	u := User{Home: t.TempDir()}
	u.Run = func(_ context.Context, program string, args ...string) (string, error) {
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
		if ok, err := u.InstalledFor(context.Background(), c.home); err != nil || !ok {
			t.Errorf("%s: installed for its home = %v, %v", c.name, ok, err)
		}
		if ok, err := u.InstalledFor(context.Background(), filepath.Join(u.Home, "other")); err != nil || ok {
			t.Errorf("%s: installed for another home = %v, %v", c.name, ok, err)
		}
	}
}

func TestServiceNotInstalled(t *testing.T) {
	u := userWith(t, "")
	if ok, err := u.InstalledFor(context.Background(), u.KnollHome()); err == nil || ok {
		t.Errorf("a plist that plutil cannot read = %v, %v", ok, err)
	}
	if err := os.Rename(u.Plist(), u.OffPlist()); err != nil {
		t.Fatal(err)
	}
	if ok, err := u.InstalledFor(context.Background(), u.KnollHome()); err != nil || ok {
		t.Errorf("a service that is off = %v, %v", ok, err)
	}
	// The environment can have a key: no error shows a value.
	u = userWith(t, `{"EnvironmentVariables": "sk_secret"}`)
	if _, err := u.Read(context.Background(), u.Plist()); err == nil || strings.Contains(err.Error(), "sk_secret") {
		t.Errorf("error %v", err)
	}
}
