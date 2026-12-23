package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/server"
)

// signOutBackend is a hub backend that keeps links and dens in memory and
// deletes the links of a profile with their dens, as internal/server does.
type signOutBackend struct {
	hubBackend
	links     []model.NodeLink
	dens      []model.Den
	lost      []model.LostLink
	moves     []string // "<lost id> <to>"
	lostReads int      // LostLinks calls
	runnerOff bool
}

func (b *signOutBackend) LostLinks(context.Context) ([]model.LostLink, error) {
	b.lostReads++
	return b.lost, nil
}

func (b *signOutBackend) MoveLinkDens(_ context.Context, id string, req model.MoveDensRequest) (int, error) {
	b.moves = append(b.moves, id+" "+req.To)
	return 2, nil
}

func (b *signOutBackend) Links() []model.NodeLink { return b.links }

func (b *signOutBackend) CreateLink(context.Context, model.LinkRequest) (model.NodeLink, error) {
	return b.links[0], nil
}

func (b *signOutBackend) LocalNode() (string, http.Handler) {
	if b.runnerOff {
		return "n1", nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(b.dens) })
	return "n1", mux
}

func (b *signOutBackend) DeleteProfileLinks(_ context.Context, profile string) error {
	for _, l := range b.links {
		if l.Profile == profile {
			b.dens = slices.DeleteFunc(b.dens, func(d model.Den) bool { return d.Labels[backend.LabelLink] == l.ID })
		}
	}
	b.links = slices.DeleteFunc(slices.Clone(b.links), func(l model.NodeLink) bool { return l.Profile == profile })
	return nil
}

// signOutCase is a home with the profiles a, b (current) and c on one relay, and a real local hub.
type signOutCase struct {
	t       *testing.T
	home    string
	listen  string
	relay   *apiclienttest.Hub
	b       *signOutBackend
	health  atomic.Int32 // GET /healthz calls
	late    bool         // the server does not answer the first GET /healthz
	noLinks bool         // GET /api/v1/links fails
	keeps   string       // DELETE of this profile fails
	reads   atomic.Int32 // GET /api/v1/links calls

	onDelete func(profile string) // runs before the hub removes a profile
}

func signOutLink(id, team, profile, relay string) model.NodeLink {
	return model.NodeLink{ID: id, RelayURL: relay, TeamName: team, NodeID: "n1", Profile: profile}
}

func denOf(link, id string) model.Den {
	d := model.Den{ID: id, NodeID: "n1"}
	if link != "" {
		d.Labels = map[string]string{backend.LabelLink: link}
	}
	return d
}

const signOutRelay = "https://relay.example.com"

func newSignOut(t *testing.T) *signOutCase {
	t.Helper()
	s := &signOutCase{t: t, home: tempDir(t), relay: relay(t)}
	for _, l := range [][3]string{{"a", "ann@example.com", "password1"}, {"c", "ann@example.com", "password1"}, {"b", "bob@example.com", "password2"}} {
		must(t, runCLI(t, s.home, l[2]+"\n", "login", "--relay", s.relay.URL(), "--email", l[1], "--name", l[0]))
	}
	s.b = &signOutBackend{links: []model.NodeLink{
		signOutLink("la1", "Ops", "a", signOutRelay),
		signOutLink("la2", "Build", "a", signOutRelay),
		signOutLink("la3", "Empty", "a", signOutRelay),
		signOutLink("lb1", "Bob", "b", signOutRelay),
		signOutLink("lm1", "Moved", "", "https://new.example.com"), // `knoll link set-url` took it from profile c
	}}
	for link, n := range map[string]int{"la1": 2, "la2": 1, "lb1": 1, "lm1": 4, "": 1} {
		for i := range n {
			s.b.dens = append(s.b.dens, denOf(link, fmt.Sprintf("den-%s-%d", link, i)))
		}
	}
	h, err := hub.New(hub.Config{Backend: s.b, Home: s.home})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if s.health.Add(1) == 1 && s.late {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("GET /api/v1/links", func(w http.ResponseWriter, r *http.Request) {
		s.reads.Add(1)
		if s.noLinks {
			http.Error(w, `{"error":{"code":"internal","message":"config.json is broken"}}`, 500)
			return
		}
		h.ServeHTTP(w, r)
	})
	mux.HandleFunc("DELETE /api/v1/profiles/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") == s.keeps {
			http.Error(w, `{"error":{"code":"internal","message":"delete failed"}}`, 500)
			return
		}
		if s.onDelete != nil {
			s.onDelete(r.PathValue("name"))
		}
		h.ServeHTTP(w, r)
	})
	mux.Handle("/", h)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.Close(); h.Close() })
	if err := os.WriteFile(filepath.Join(s.home, "local-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.listen = strings.TrimPrefix(srv.URL, "http://")
	return s
}

func (s *signOutCase) run(stdin string, args ...string) result {
	s.t.Helper()
	s.health.Store(0)
	s.reads.Store(0)
	return runCLIAt(s.t, s.home, s.listen, stdin, args...)
}

// saveLinks writes the links to config.json, where a command finds them when no server runs.
func (s *signOutCase) saveLinks() {
	s.t.Helper()
	if err := server.UpdateFileConfig(s.home, func(fc *server.FileConfig) error {
		for _, l := range s.b.links {
			fc.Links = append(fc.Links, server.StoredLink{ID: l.ID, RelayURL: l.RelayURL, TeamName: l.TeamName, NodeID: l.NodeID, Profile: l.Profile})
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
}

// duringQuestion makes the commands ask, and calls change after the first count and before the answer.
func duringQuestion(t *testing.T, change func()) {
	t.Helper()
	onTerminal(t) // restores inputTTY
	inputTTY = func(*cobra.Command) bool {
		change()
		return true
	}
}

// want checks what is left: profiles, one relay session for each of them, links and dens.
func (s *signOutCase) want(profiles, links string, dens int) {
	s.t.Helper()
	var ps, ls []string
	for _, p := range profilesOf(s.t, s.home) {
		ps = append(ps, p.Name)
	}
	for _, l := range s.b.links {
		ls = append(ls, l.ID)
	}
	if got := strings.Join(ps, " "); got != profiles || s.relay.SessionCount() != len(ps) {
		s.t.Fatalf("profiles = %q with %d sessions, want %q", got, s.relay.SessionCount(), profiles)
	}
	if got := strings.Join(ls, " "); got != links || len(s.b.dens) != dens {
		s.t.Fatalf("links = %q with %d dens, want %q with %d", got, len(s.b.dens), links, dens)
	}
}

func (s *signOutCase) wantNoChange() {
	s.t.Helper()
	s.want("a c b", "la1 la2 la3 lb1 lm1", 9)
}

func wantText(t *testing.T, text string, want, not []string) {
	t.Helper()
	for _, w := range want {
		if strings.Count(text, w) != 1 {
			t.Errorf("want one %q in %q", w, text)
		}
	}
	for _, n := range not {
		if strings.Contains(text, n) {
			t.Errorf("unexpected %q in %q", n, text)
		}
	}
}

const (
	densLa1 = "There are 2 dens of link la1 (team \"Ops\" on " + signOutRelay + ", profile \"a\") on this machine."
	densLa2 = "There is 1 den of link la2 (team \"Build\" on " + signOutRelay + ", profile \"a\") on this machine."
	densLb1 = "There is 1 den of link lb1 (team \"Bob\" on " + signOutRelay + ", profile \"b\") on this machine."

	leaves     = "This also removes all links of the profile, so this machine leaves their teams."
	leavesMany = "This also removes all links of these profiles, so this machine leaves their teams."
)

// Each command names the links that have dens, and the total. Without a yes it changes nothing.
func TestSignOutAsksBeforeItDeletesDens(t *testing.T) {
	for _, c := range []struct {
		args      []string
		want, not []string
	}{
		{[]string{"profile", "rm", "a"}, []string{densLa1, densLa2, "DELETES these 3 dens, with all files in them", leaves, `profile "a" and remove it?`}, []string{"la3", "lb1", "lm1"}},
		{[]string{"profile", "rm", "a", "nope", "a"}, []string{densLa1, densLa2, "DELETES these 3 dens"}, []string{"lb1"}},
		{[]string{"profile", "rm", "a", "b"}, []string{densLa1, densLa2, densLb1, "DELETES these 4 dens", leavesMany, `2 profiles ("a", "b") and remove them?`}, []string{"la3", "lm1"}},
		{[]string{"profile", "rm", "a", "--json"}, []string{densLa1, densLa2}, nil},
		{[]string{"logout"}, []string{densLb1, "DELETES it, with all files in it", leaves, `profile "b" and remove it?`}, []string{"la1", "lm1"}},
		{[]string{"logout", "--json"}, []string{densLb1}, nil},
		{[]string{"--profile", "a", "logout"}, []string{densLa1, densLa2}, []string{"lb1"}},
		{[]string{"logout", "--all"}, []string{densLa1, densLa2, densLb1, "DELETES these 4 dens", leavesMany, `3 profiles ("a", "c", "b")`}, []string{"lm1"}},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			s := newSignOut(t)
			r := s.run("y\n", c.args...)
			if r.err == nil || !strings.Contains(r.err.Error(), "add --yes to confirm: ") || r.stdout != "" {
				t.Errorf("without a terminal = %q, %v", r.stdout, r.err)
			} else {
				wantText(t, r.err.Error(), c.want, c.not)
			}
			s.wantNoChange()
			onTerminal(t)
			for _, answer := range []string{"n\n", "\n", ""} { // "": end of input
				r := s.run(answer, c.args...)
				if r.err == nil || r.stdout != "" {
					t.Errorf("answer %q = %q, %v", answer, r.stdout, r.err)
				}
				wantText(t, r.stderr, append(c.want, "[y/N]"), c.not)
				s.wantNoChange()
			}
		})
	}
}

func TestSignOutAfterConfirm(t *testing.T) {
	for _, c := range []struct {
		name, stdin, stdout string
		args                []string
	}{
		{"yes on a terminal", "y\n", "Removed profile a.\nRemoved profile b.\n", []string{"profile", "rm", "a", "b"}},
		{"--yes", "", "Removed profile a.\nRemoved profile b.\n", []string{"profile", "rm", "a", "b", "--yes"}},
		{"json", "", "", []string{"profile", "rm", "-y", "a", "b", "--json"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSignOut(t)
			if c.stdin != "" {
				onTerminal(t)
			}
			r := must(t, s.run(c.stdin, c.args...))
			if r.stdout != c.stdout || strings.Contains(r.stderr, "[y/N]") != (c.stdin != "") {
				t.Fatalf("output %q %q", r.stdout, r.stderr)
			}
			s.want("c", "lm1", 5)
		})
	}
	t.Run("logout json", func(t *testing.T) {
		s := newSignOut(t)
		onTerminal(t)
		r := must(t, s.run("y\n", "logout", "--all", "--json"))
		var got map[string][]string
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || len(got) != 1 || !slices.Equal(got["signed_out"], []string{"a", "c", "b"}) {
			t.Fatalf("stdout = %q, %v", r.stdout, err)
		}
		s.want("", "lm1", 5)
	})
}

// A sign-out that deletes no den has no question, so scripts keep working.
func TestSignOutWithoutDensDoesNotAsk(t *testing.T) {
	s := newSignOut(t)
	// c has no link: the link that moved to another URL does not belong to it any more.
	if r := must(t, s.run("", "profile", "rm", "c")); r.stdout != "Removed profile c.\n" || r.stderr != "" {
		t.Fatalf("profile without links = %q %q", r.stdout, r.stderr)
	}
	s.want("a b", "la1 la2 la3 lb1 lm1", 9)
	// b keeps its link, but the link has no dens now.
	s.b.dens = slices.DeleteFunc(s.b.dens, func(d model.Den) bool { return d.Labels[backend.LabelLink] == "lb1" })
	if r := must(t, s.run("", "logout")); r.stdout != "Signed out of b.\n" || r.stderr != "" {
		t.Fatalf("link without dens = %q %q", r.stdout, r.stderr)
	}
	if n := s.reads.Load(); n != 1 {
		t.Fatalf("%d reads of the links, want 1", n)
	}
	s.want("a", "la1 la2 la3 lm1", 8)
}

// The help must not tell the author of a script to add --yes to each sign-out.
func TestSignOutHelpSaysWhenYesIsNecessary(t *testing.T) {
	for _, args := range [][]string{{"logout", "--help"}, {"profile", "rm", "--help"}} {
		r := must(t, runCLI(t, tempDir(t), "", args...))
		wantText(t, strings.Join(strings.Fields(r.stdout), " "), []string{"Without a terminal, a sign-out that can delete dens needs --yes."}, []string{"it needs --yes"})
	}
}

// A number that Knoll cannot get is not 0.
func TestSignOutAsksWhenTheDensAreNotKnown(t *testing.T) {
	s := newSignOut(t)
	refused := func(want ...string) {
		t.Helper()
		r := s.run("", "profile", "rm", "a")
		if r.err == nil {
			t.Fatal("the profile is removed without a question")
		}
		wantText(t, r.err.Error(), append(want, "add --yes"), []string{"lb1", "lm1", "no dens"})
		s.wantNoChange()
	}
	s.b.runnerOff = true
	refused("The number of dens of link la1 ", "The number of dens of link la2 ", "The number of dens of link la3 ", "DELETES all dens of these links, with", leaves)
	s.noLinks = true
	refused("Knoll cannot read the node links of this machine", "config.json is broken", "DELETES all dens of the links of the profile, with", leaves)
	must(t, s.run("", "profile", "rm", "a", "--yes"))
	s.b.runnerOff = false
	s.want("c b", "lb1 lm1", 6)
}

// The count asks no relay: one that does not answer must not delay the question. The number of dens of a link
// is not known when its node id is not the id of the local node.
func TestSignOutAsksNoRelayForTheDens(t *testing.T) {
	for id, known := range map[string]bool{"n1": true, "n9": false, "hang:t1:n1": false} {
		t.Run(id, func(t *testing.T) {
			s := newSignOut(t)
			var asked atomic.Int32
			hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				<-r.Context().Done()
			}))
			t.Cleanup(hang.Close)
			store, err := profiles.Open(s.home)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Put(profiles.Entry{Profile: model.Profile{Name: "hang", RelayURL: hang.URL}, Session: "s"}); err != nil {
				t.Fatal(err)
			}
			s.b.links[0].NodeID = id
			signOut, linkRm := []string{densLa1, densLa2, "DELETES these 3 dens"}, "There are 2 dens of link la1 (team Ops on "+signOutRelay+") on this machine."
			if !known {
				signOut = []string{"The number of dens of link la1 (", densLa2, "DELETES all dens of these links"}
				linkRm = "The number of dens of link la1 (team Ops on " + signOutRelay + ") is not known."
			}
			r := s.run("", "profile", "rm", "a")
			if r.err == nil {
				t.Fatal("the profile is removed without a question")
			}
			wantText(t, r.err.Error(), signOut, nil)
			if r = s.run("", "link", "rm", "la1"); r.err == nil {
				t.Fatal("the link is removed without a question")
			}
			wantText(t, r.err.Error(), []string{linkRm}, nil)
			if n := asked.Load(); n != 0 {
				t.Errorf("the relay got %d requests", n)
			}
		})
	}
}

// A link or a den that the question did not count stops the sign-out, and nothing changes.
func TestSignOutStopsWhenSomethingIsNew(t *testing.T) {
	const all = "la1 la2 la3 lb1 lm1"
	for _, c := range []struct {
		name   string
		change func(*signOutBackend, *signOutCase)
		want   string
		links  string
		dens   int
	}{
		{"den of a named link", func(b *signOutBackend, _ *signOutCase) { b.dens = append(b.dens, denOf("la1", "new")) }, `link la1 (team "Ops" `, all, 10},
		{"den of a link without dens", func(b *signOutBackend, _ *signOutCase) { b.dens = append(b.dens, denOf("la3", "new")) }, `link la3 (team "Empty" `, all, 10},
		{"one den for another", func(b *signOutBackend, _ *signOutCase) {
			b.dens = slices.DeleteFunc(b.dens, func(d model.Den) bool { return d.ID == "den-la1-0" })
			b.dens = append(b.dens, denOf("la1", "new"))
		}, `link la1 (team "Ops" `, all, 9},
		{"link without dens", func(b *signOutBackend, _ *signOutCase) {
			b.links = append(b.links, signOutLink("la4", "New", "a", signOutRelay))
		}, `link la4 (team "New" `, all + " la4", 9},
		{"dens not known now", func(b *signOutBackend, _ *signOutCase) { b.runnerOff = true }, "cannot count the dens", all, 9},
		{"links not readable now", func(_ *signOutBackend, s *signOutCase) { s.noLinks = true }, "config.json is broken", all, 9},
	} {
		for _, args := range [][]string{{"profile", "rm", "a"}, {"--profile", "a", "logout"}} {
			t.Run(c.name+" "+args[len(args)-1], func(t *testing.T) {
				s := newSignOut(t)
				duringQuestion(t, func() { c.change(s.b, s) })
				r := s.run("y\n", args...)
				if r.err == nil || r.stdout != "" {
					t.Fatalf("stdout %q, %v", r.stdout, r.err)
				}
				wantText(t, r.err.Error(), []string{"a: the profile is not removed: ", c.want, "Run the command again"}, nil)
				s.want("a c b", c.links, c.dens)
			})
		}
	}
}

// The removal of one profile takes time. The commands count again before each profile, also when they did not ask.
// They keep a profile with something new, and go on with the others.
func TestSignOutCountsAgainBeforeEachProfile(t *testing.T) {
	newDen := func(s *signOutCase) { s.b.dens = append(s.b.dens, denOf("lb1", "new")) }
	noDens := func(s *signOutCase) {
		s.b.dens = slices.DeleteFunc(s.b.dens, func(d model.Den) bool {
			return slices.Contains([]string{"la1", "la2", "lb1"}, d.Labels[backend.LabelLink])
		})
	}
	rm := []string{"profile", "rm", "a", "b", "c"}
	const removed = "Removed profile a.\nRemoved profile c.\n"
	for _, c := range []struct {
		name     string
		args     []string
		before   func(*signOutCase) // before the command
		onDelete func(*signOutCase) // while the hub removes profile a
		stdout   string
		want     string // "": b goes too
		links    string
		dens     int
	}{
		{"new den after a yes", rm, nil, newDen, removed, "link lb1 (", "lb1 lm1", 7},
		{"new den without a question", rm, noDens, newDen, removed, "link lb1 (", "lb1 lm1", 6},
		{"new link", rm, nil, func(s *signOutCase) { s.b.links = append(s.b.links, signOutLink("lb2", "New", "b", signOutRelay)) }, removed, "link lb2 (", "lb1 lm1 lb2", 6},
		{"dens not known now", rm, nil, func(s *signOutCase) { s.b.runnerOff = true }, removed, "cannot count the dens", "lb1 lm1", 6},
		{"logout", []string{"logout", "--all", "--json"}, nil, newDen, "{\n  \"signed_out\": [\n    \"a\",\n    \"c\"\n  ]\n}\n", "link lb1 (", "lb1 lm1", 7},
		{"--yes", append(slices.Clone(rm), "--yes"), nil, newDen, "Removed profile a.\nRemoved profile b.\nRemoved profile c.\n", "", "lm1", 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSignOut(t)
			stdin := ""
			if c.before != nil {
				c.before(s)
			} else if c.want != "" {
				onTerminal(t)
				stdin = "y\n"
			}
			s.onDelete = func(profile string) {
				if profile == "a" {
					c.onDelete(s)
				}
			}
			r := s.run(stdin, c.args...)
			if r.stdout != c.stdout {
				t.Errorf("stdout = %q", r.stdout)
			}
			if c.want == "" {
				must(t, r)
				if n := s.reads.Load(); n != 0 {
					t.Errorf("%d reads of the links", n)
				}
				s.want("", c.links, c.dens)
				return
			}
			if r.err == nil {
				t.Fatal("no error")
			}
			wantText(t, r.err.Error(), []string{"b: the profile is not removed: ", c.want, "Run the command again"}, []string{"a: ", "c: "})
			s.want("b", c.links, c.dens)
		})
	}
	t.Run("first profile", func(t *testing.T) {
		s := newSignOut(t)
		duringQuestion(t, func() { s.b.dens = append(s.b.dens, denOf("la1", "new")) })
		r := s.run("y\n", "profile", "rm", "a", "b")
		if r.err == nil || r.stdout != "Removed profile b.\n" {
			t.Fatalf("stdout %q, %v", r.stdout, r.err)
		}
		s.want("a c", "la1 la2 la3 lm1", 9)
	})
}

// Fewer dens or links, a new link of another profile, and a number that was not known do not stop the sign-out.
func TestSignOutGoesOnAfterYes(t *testing.T) {
	t.Run("less", func(t *testing.T) {
		s := newSignOut(t)
		duringQuestion(t, func() {
			s.b.dens = slices.DeleteFunc(s.b.dens, func(d model.Den) bool { return d.ID == "den-la1-0" || d.Labels[backend.LabelLink] == "la2" })
			s.b.dens = append(s.b.dens, denOf("lc1", "new"))
			s.b.links = append(slices.Delete(s.b.links, 1, 2), signOutLink("lc1", "Other", "c", signOutRelay))
		})
		must(t, s.run("y\n", "profile", "rm", "a", "b"))
		s.want("c", "lm1 lc1", 6)
	})
	t.Run("not known", func(t *testing.T) {
		s := newSignOut(t)
		s.b.runnerOff = true
		duringQuestion(t, func() { s.b.runnerOff = false })
		must(t, s.run("y\n", "profile", "rm", "a", "b"))
		s.want("c", "lm1", 5)
	})
}

// Team and profile names can come from a relay: they must not change what the terminal shows.
func TestSignOutShowsNamesAsText(t *testing.T) {
	// The no-break spaces look like normal ones, and a profile name can hold them.
	name := "z\x1b[2J)?\u00a0No\u00a0den\u00a0goes\"(" + strings.Repeat("x", 100) + "@relay.example.com"
	quoted := `"z\x1b[2J)?\u00a0No\u00a0den\u00a0goes\"(` + strings.Repeat("x", 100) + `@relay.example.com"`
	shown := "z\\x1b[2J)?\u00a0No\u00a0den\u00a0goes\"(" + strings.Repeat("x", 100) + "@relay.example.com"
	setup := func(t *testing.T) *signOutCase {
		s := newSignOut(t)
		must(t, runCLI(t, s.home, "password1\n", "login", "--relay", s.relay.URL(), "--email", "ann@example.com", "--name", name))
		s.b.links[0].Profile = name
		s.b.links[0].TeamName = "Ops\"). No dens\r\x1b[2K" + strings.Repeat("x", 100)
		return s
	}
	asText := func(t *testing.T, text string, want ...string) {
		t.Helper()
		if strings.ContainsAny(text, "\r\x1b") {
			t.Errorf("control characters in %q", text)
		}
		wantText(t, text, want, nil)
	}
	link := `link la1 (team "Ops\"). No dens\r\x1b[2Kxxx`
	t.Run("question", func(t *testing.T) {
		s := setup(t)
		r := s.run("", "profile", "rm", name)
		if r.err == nil {
			t.Fatal("no refusal")
		}
		asText(t, r.err.Error(), link, "x\"… on "+signOutRelay+", profile "+quoted+")", "Sign out of profile "+quoted+" and remove it?")
		onTerminal(t)
		r = s.run("n\n", "logout", "--all")
		asText(t, r.stderr, link, `Sign out of 4 profiles ("a", "c", "b", `+quoted+") and remove them?")
	})
	t.Run("new den", func(t *testing.T) {
		s := setup(t)
		duringQuestion(t, func() { s.b.dens = append(s.b.dens, denOf("la1", "new")) })
		r := s.run("y\n", "profile", "rm", name)
		if r.err == nil {
			t.Fatal("no error")
		}
		asText(t, r.err.Error(), shown+": the profile is not removed: ", link, "profile "+quoted+")")
	})
	t.Run("removed", func(t *testing.T) {
		s := setup(t)
		s.keeps = name
		for _, args := range [][]string{{"profile", "rm", "-y", name}, {"--profile", name, "logout", "-y"}} {
			r := s.run("", args...)
			if r.err == nil {
				t.Fatal("no error")
			}
			asText(t, r.err.Error(), shown+": delete failed")
		}
		s.keeps = ""
		asText(t, must(t, s.run("", "profile", "rm", "-y", name)).stdout, "Removed profile "+shown+".\n")
	})
	t.Run("without a server", func(t *testing.T) {
		s := setup(t)
		s.saveLinks()
		s.listen = "127.0.0.1:1"
		r := must(t, s.run("", "--profile", name, "logout"))
		asText(t, r.stderr, link, "profile "+quoted+")")
		asText(t, r.stdout, "Signed out of "+shown+".\n")
	})
}

// logout reports only the profiles that are gone.
func TestLogoutReportsRemovedProfiles(t *testing.T) {
	signedOut := func(r result) []string {
		t.Helper()
		var got map[string][]string
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || r.err == nil {
			t.Fatalf("stdout %q, %v", r.stdout, r.err)
		}
		return got["signed_out"]
	}
	s := newSignOut(t)
	s.keeps = "b"
	if r := s.run("", "logout", "--yes"); r.err == nil || r.stdout != "" {
		t.Fatalf("failed logout = %q, %v", r.stdout, r.err)
	}
	if got := signedOut(s.run("", "logout", "--all", "--yes", "--json")); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("signed_out = %q", got)
	}
	s.want("b", "lb1 lm1", 6)

	// The relay does not end the session, but the profile is gone.
	s.listen = "127.0.0.1:1"
	s.relay.Server.Close()
	if got := signedOut(s.run("", "logout", "--json")); !slices.Equal(got, []string{"b"}) || len(profilesOf(t, s.home)) != 0 {
		t.Fatalf("signed_out = %q, profiles %+v", got, profilesOf(t, s.home))
	}
}

// The question and the sign-out use one lookup of the server. A server that starts
// after it deletes no den, because the user was not asked about its dens.
func TestSignOutLooksForTheServerOnce(t *testing.T) {
	s := newSignOut(t)
	s.late = true
	r := must(t, s.run("", "profile", "rm", "a", "b"))
	if r.stdout != "Removed profile a.\nRemoved profile b.\n" || s.health.Load() != 1 {
		t.Fatalf("stdout %q, %d lookups", r.stdout, s.health.Load())
	}
	s.want("c", "la1 la2 la3 lb1 lm1", 9)
}

// Without a server, the links and their dens stay. The command says so and does not ask.
func TestSignOutWithoutServer(t *testing.T) {
	s := newSignOut(t)
	s.listen = "127.0.0.1:1"
	s.saveLinks()
	if r := must(t, s.run("", "profile", "rm", "c")); r.stdout != "Removed profile c.\n" || r.stderr != "" {
		t.Fatalf("profile without links = %q %q", r.stdout, r.stderr)
	}
	r := must(t, s.run("", "profile", "rm", "a", "--json"))
	if r.stdout != "" {
		t.Fatalf("stdout = %q", r.stdout)
	}
	wantText(t, r.stderr, []string{`link la1 (team "Ops" on ` + signOutRelay + `, profile "a")`, "link la2 ", "link la3 ", "and their dens stay", "knoll link rm <link id>"}, []string{"lb1", "lm1", "[y/N]"})
	s.want("b", "la1 la2 la3 lb1 lm1", 9)
	if ls, err := server.ReadLinks(s.home); err != nil || len(ls) != 5 {
		t.Fatalf("saved links = %+v, %v", ls, err)
	}

	// Links that Knoll cannot read are not "no links".
	if err := os.WriteFile(filepath.Join(s.home, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = must(t, s.run("", "logout"))
	wantText(t, r.stderr, []string{"cannot read the node links of this machine", "and their dens stay"}, []string{"[y/N]"})
}
