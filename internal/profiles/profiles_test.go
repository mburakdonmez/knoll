package profiles

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func entry(name string) Entry {
	return Entry{Profile: model.Profile{Name: name, RelayURL: "https://r.example", User: model.User{ID: "u-" + name, Email: name + "@x"}}, Session: "ws_" + name}
}

func TestPutGetUseRemove(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Current(); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("Current on empty store = %v", err)
	}
	if l, err := s.List(); err != nil || len(l) != 0 {
		t.Fatalf("List empty = %v %v", l, err)
	}
	for _, n := range []string{"a", "b", "c"} {
		if err := s.Put(entry(n)); err != nil {
			t.Fatal(err)
		}
	}
	cur, err := s.Current()
	if err != nil || cur.Name != "a" || !cur.Current || cur.Session != "ws_a" {
		t.Fatalf("first profile is not current: %+v %v", cur, err)
	}
	if err := s.Use("c"); err != nil {
		t.Fatal(err)
	}
	if err := s.Use("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Use missing = %v", err)
	}
	e := entry("c")
	e.Team = "t1"
	if err := s.Put(e); err != nil {
		t.Fatal(err)
	}
	l, _ := s.List()
	if len(l) != 3 || l[2].Team != "t1" || !l[2].Current || l[0].Current {
		t.Fatalf("replace by name: %+v", l)
	}
	if _, err := s.Get("zz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing = %v", err)
	}
	if err := s.Rename("c", "d"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Current(); cur.Name != "d" {
		t.Fatalf("rename lost current: %s", cur.Name)
	}
	if err := s.Rename("a", "b"); err == nil {
		t.Fatal("rename onto an existing name")
	}
	if err := s.Remove("d"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := s.Current(); cur.Name != "a" {
		t.Fatalf("after removing current: %s", cur.Name)
	}
	if err := s.Remove("d"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove missing = %v", err)
	}
	for _, n := range []string{"a", "b"} {
		if err := s.Remove(n); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Current(); !errors.Is(err, ErrNoProfile) {
		t.Fatalf("Current after removing all = %v", err)
	}
	fi, err := os.Stat(s.Path())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", fi, err)
	}
}

func TestBadNames(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, n := range []string{"", " ", "a/b", "a b", "a\\b"} {
		if err := s.Put(entry(n)); err == nil {
			t.Errorf("Put(%q) accepted", n)
		}
	}
}

func TestKeepsUnknownKeys(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, FileName), []byte(`{"later":{"x":1}}`), 0o600)
	s, _ := Open(home)
	if err := s.Put(entry("a")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(s.Path())
	if !strings.Contains(string(b), `"later"`) {
		t.Fatalf("unknown key dropped: %s", b)
	}
}

func TestConcurrentPutsInProcess(t *testing.T) {
	s, _ := Open(t.TempDir())
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if err := s.Put(entry("p" + strconv.Itoa(i))); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l, err := s.List()
	if err != nil || len(l) != 40 {
		t.Fatalf("lost writes: %d %v", len(l), err)
	}
}

// TestConcurrentPutsAcrossProcesses checks the file lock: several processes
// add profiles to one file at the same time and none is lost.
func TestConcurrentPutsAcrossProcesses(t *testing.T) {
	if os.Getenv("PROFILES_HELPER_HOME") != "" {
		s, _ := Open(os.Getenv("PROFILES_HELPER_HOME"))
		for i := range 15 {
			if err := s.Put(entry(fmt.Sprintf("%s-%d", os.Getenv("PROFILES_HELPER_ID"), i))); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
		os.Exit(0)
	}
	home := t.TempDir()
	var cmds []*exec.Cmd
	for i := range 4 {
		c := exec.Command(os.Args[0], "-test.run=^TestConcurrentPutsAcrossProcesses$")
		c.Env = append(os.Environ(), "PROFILES_HELPER_HOME="+home, "PROFILES_HELPER_ID=w"+strconv.Itoa(i))
		c.Stderr = os.Stderr
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := Open(home)
	l, err := s.List()
	if err != nil || len(l) != 60 {
		t.Fatalf("profiles = %d, want 60 (%v)", len(l), err)
	}
}

func TestDefaultNameIsValid(t *testing.T) {
	s, _ := Open(t.TempDir())
	e := entry(DefaultName("a@b.c", "http://127.0.0.1:17080"))
	if err := s.Put(e); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultName(t *testing.T) {
	cases := map[[2]string]string{
		{"a@b.c", "https://relay.example.com"}:        "a@b.c@relay.example.com",
		{"a@b.c", "http://127.0.0.1:17001/"}:          "a@b.c@127.0.0.1:17001",
		{"a@b.c", "https://relay.example.com:8443/x"}: "a@b.c@relay.example.com:8443",
	}
	for in, want := range cases {
		if got := DefaultName(in[0], in[1]); got != want {
			t.Errorf("DefaultName(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}
