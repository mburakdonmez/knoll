package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
)

// signOutBackend is a hub backend that keeps links and dens in memory and
// deletes the links of a profile with their dens, as internal/server does.
type signOutBackend struct {
	hubBackend
	links     []model.NodeLink
	dens      []model.Den
	runnerOff bool
}

func (b *signOutBackend) Links() []model.NodeLink { return b.links }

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
}

const signOutRelay = "https://relay.example.com"

func newSignOut(t *testing.T) *signOutCase {
	t.Helper()
	s := &signOutCase{t: t, home: tempDir(t), relay: relay(t)}
	for _, l := range [][3]string{{"a", "ann@example.com", "password1"}, {"c", "ann@example.com", "password1"}, {"b", "bob@example.com", "password2"}} {
		must(t, runCLI(t, s.home, l[2]+"\n", "login", "--relay", s.relay.URL(), "--email", l[1], "--name", l[0]))
	}
	link := func(id, team, profile, relay string) model.NodeLink {
		return model.NodeLink{ID: id, RelayURL: relay, TeamName: team, NodeID: "n1", Profile: profile}
	}
	s.b = &signOutBackend{links: []model.NodeLink{
		link("la1", "Ops", "a", signOutRelay),
		link("la2", "Build", "a", signOutRelay),
		link("la3", "Empty", "a", signOutRelay),
		link("lb1", "Bob", "b", signOutRelay),
		link("lm1", "Moved", "", "https://new.example.com"), // `knoll link set-url` took it from profile c
	}}
	for link, n := range map[string]int{"la1": 2, "la2": 1, "lb1": 1, "lm1": 4, "": 1} {
		for range n {
			d := model.Den{NodeID: "n1"}
			if link != "" {
				d.Labels = map[string]string{backend.LabelLink: link}
			}
			s.b.dens = append(s.b.dens, d)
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
		if s.noLinks {
			http.Error(w, `{"error":{"code":"internal","message":"config.json is broken"}}`, 500)
			return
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
	return runCLIAt(s.t, s.home, s.listen, stdin, args...)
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
	densLa1 = "There are 2 dens of link la1 (team Ops on " + signOutRelay + ", profile a) on this machine."
	densLa2 = "There is 1 den of link la2 (team Build on " + signOutRelay + ", profile a) on this machine."
	densLb1 = "There is 1 den of link lb1 (team Bob on " + signOutRelay + ", profile b) on this machine."
)

// Each command names the links that have dens, and the total. Without a yes it changes nothing.
func TestSignOutAsksBeforeItDeletesDens(t *testing.T) {
	for _, c := range []struct {
		args      []string
		want, not []string
	}{
		{[]string{"profile", "rm", "a"}, []string{densLa1, densLa2, "DELETES these 3 dens, with all files in them", "profile a and remove it?"}, []string{"la3", "lb1", "lm1"}},
		{[]string{"profile", "rm", "a", "nope", "a"}, []string{densLa1, densLa2, "DELETES these 3 dens"}, []string{"lb1"}},
		{[]string{"profile", "rm", "a", "b"}, []string{densLa1, densLa2, densLb1, "DELETES these 4 dens", "2 profiles (a, b) and remove them?"}, []string{"la3", "lm1"}},
		{[]string{"profile", "rm", "a", "--json"}, []string{densLa1, densLa2}, nil},
		{[]string{"logout"}, []string{densLb1, "DELETES it, with all files in it", "profile b and remove it?"}, []string{"la1", "lm1"}},
		{[]string{"logout", "--json"}, []string{densLb1}, nil},
		{[]string{"--profile", "a", "logout"}, []string{densLa1, densLa2}, []string{"lb1"}},
		{[]string{"logout", "--all"}, []string{densLa1, densLa2, densLb1, "DELETES these 4 dens", "3 profiles (a, c, b)"}, []string{"lm1"}},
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
	s.want("a", "la1 la2 la3 lm1", 8)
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
	s.b.links[1].NodeID = "n9" // only the dens of la2 are not known
	refused(densLa1, "The number of dens of link la2 (team Build on "+signOutRelay+", profile a) is not known.", "DELETES all dens of these links (at least 2), with all files in them")
	s.b.links[1].NodeID = "n1"
	s.b.runnerOff = true
	refused("The number of dens of link la1 ", "The number of dens of link la2 ", "The number of dens of link la3 ", "DELETES all dens of these links, with")
	s.noLinks = true
	refused("Knoll cannot read the node links of this machine", "config.json is broken", "DELETES all dens of the links of the profile, with")
	must(t, s.run("", "profile", "rm", "a", "--yes"))
	s.b.runnerOff = false
	s.want("c b", "lb1 lm1", 6)
}

// A team name comes from the relay: it must not change what the terminal shows.
func TestSignOutShowsTheTeamNameAsText(t *testing.T) {
	s := newSignOut(t)
	s.b.links[0].TeamName = "Ops\r\x1b[2KNo dens" + strings.Repeat("x", 100)
	r := s.run("", "profile", "rm", "a")
	if r.err == nil || strings.ContainsAny(r.err.Error(), "\r\x1b") {
		t.Fatalf("refusal = %v", r.err)
	}
	wantText(t, r.err.Error(), []string{`(team Ops\r\x1b[2KNo dens`, "… on " + signOutRelay}, nil)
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
	if err := server.UpdateFileConfig(s.home, func(fc *server.FileConfig) error {
		for _, l := range s.b.links {
			fc.Links = append(fc.Links, server.StoredLink{ID: l.ID, RelayURL: l.RelayURL, TeamName: l.TeamName, NodeID: l.NodeID, Profile: l.Profile})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r := must(t, s.run("", "profile", "rm", "c")); r.stdout != "Removed profile c.\n" || r.stderr != "" {
		t.Fatalf("profile without links = %q %q", r.stdout, r.stderr)
	}
	r := must(t, s.run("", "profile", "rm", "a", "--json"))
	if r.stdout != "" {
		t.Fatalf("stdout = %q", r.stdout)
	}
	wantText(t, r.stderr, []string{"link la1 (team Ops on " + signOutRelay + ", profile a)", "link la2 ", "link la3 ", "and their dens stay", "knoll link rm <link id>"}, []string{"lb1", "lm1", "[y/N]"})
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
