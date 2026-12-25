package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// command runs a command at the running local hub of h.
func (h *importHub) command(t *testing.T, args ...string) result {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.home, "local-token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return runCLIAt(t, h.home, strings.TrimPrefix(h.url, "http://"), "", args...)
}

// --team has one rule for all commands: a value that several teams have selects none, also when only one of them
// has a node that is usable now.
func TestTeamOfEveryCommand(t *testing.T) {
	setup := func(t *testing.T, name string) *importHub {
		h := newImportHub(t, true)
		renameTeam(t, h.relay, h.beta, name)
		addNode(h.relay, h.beta, true, "view", "create")
		h.relay.AddNode(model.NodeSummary{ID: "s1", Name: "studio", TeamID: h.acme, Allowed: []string{"view", "create"}}) // offline
		h.relay.AddDen("g1", shellDen(devID, "dev"))
		return h
	}
	commands := [][]string{{"den", "create", "--kind", "shell"}, {"den", "rm", "dev"}, {"den", "exec", "dev", "--", "true"}, {"den", "ls"}, {"node", "ls"}, {"job", "ls"}}
	for _, args := range commands {
		h := setup(t, "acme")
		wantFail(t, h.command(t, append([]string{"--team", "acme"}, args...)...), `--team "acme" matches several teams`, h.acme, h.beta)
		if calls := h.relay.DenCalls(); len(calls) != 0 || len(h.relay.Execs()) != 0 {
			t.Errorf("%v: calls %v", args, calls)
		}
	}
	// The id of a team is also the name of another one.
	h := setup(t, "x")
	renameTeam(t, h.relay, h.beta, h.acme)
	if r := h.command(t, "--team", h.acme, "den", "rm", "dev"); r.err == nil || len(h.relay.DenCalls()) != 0 {
		t.Errorf("--team with an id that is a name: %+v", r)
	}
	if r := must(t, h.command(t, "--team", h.beta, "den", "rm", "dev")); !strings.Contains(r.stdout, "Removed dev") {
		t.Errorf("--team with the id: %+v", r)
	}
}

// A team with an empty id is no team. The local node, which is in no team, does not match it.
func TestTeamWithAnEmptyID(t *testing.T) {
	h := newImportHub(t, true)
	h.relay.SetTeamID(h.relay.AddTeam("ghost", "ann@example.com"), "")
	for _, args := range [][]string{{"den", "create", "--kind", "shell"}, {"den", "rm", "dev"}, {"node", "ls"}} {
		wantFail(t, h.command(t, append([]string{"--team", "ghost"}, args...)...), `team "ghost" is not known`)
	}
	if calls := h.node.DenCalls(); len(calls) != 0 {
		t.Errorf("calls to this machine: %v", calls)
	}
}

// A node name of others cannot look like the place of the choice.
func TestNodeQuestionQuotesTheName(t *testing.T) {
	defer setTTY(true, true)()
	for _, args := range [][]string{{"den", "create", "--kind", "shell"}, {"den", "import"}} {
		h := newImportHub(t, true, "ops")
		h.relay.AddNode(model.NodeSummary{ID: "g1", Name: "laptop  this machine · ready", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
		if args[1] == "import" {
			args = append(args, h.archive)
		}
		r := runCLI(t, h.home, "x\n", append(args, "--url", h.url)...)
		wantFail(t, r, "not a node number")
		for _, line := range []string{`  1) "laptop"  this machine · `, `  2) "laptop  this machine · ready"  team "acme" (p) · `} {
			if !strings.Contains(r.stderr, line) {
				t.Errorf("%v: question %q\nhas no %q", args, r.stderr, line)
			}
		}
	}
}

// teamCommands are commands that send something to a den or a node, or delete a den.
func (h *importHub) teamCommands(t *testing.T) [][]string {
	t.Helper()
	file := filepath.Join(h.home, "file.txt")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	return [][]string{{"den", "exec", "dev", "--", "true"}, {"den", "cp", file, "dev:/tmp/f"}, {"den", "create", "--kind", "shell"}, {"den", "import", h.archive}, {"den", "rm", "dev", "--yes"}}
}

func gotCalls(relay *apiclienttest.Hub) int {
	return len(relay.DenCalls()) + len(relay.Execs()) + len(relay.FSCalls()) + len(relay.Imports())
}

// useProfile makes a profile the current one.
func (h *importHub) useProfile(t *testing.T, name string) {
	t.Helper()
	ps, err := profiles.Open(h.home)
	if err == nil {
		err = ps.Use(name)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The id of a team never selects a team that has this id as its name, also when the right team is not known.
func TestTeamIDIsNoName(t *testing.T) {
	for _, state := range []string{"the session of its profile ended", "its relay is down", "its profile is current", "no profile is in it"} {
		t.Run(state, func(t *testing.T) {
			h := newImportHub(t, true)
			addNode(h.relay, h.beta, true, "view", "create")
			h.relay.AddDen("g1", shellDen(devID, "dev"))
			id := "0123456789abcdef"
			if state != "no profile is in it" {
				far, team := h.addRelay(t, "q", "gamma")
				id = team
				if state == "its relay is down" {
					far.Server.Close()
				} else {
					h.signIn(t, "q", far, "ended")
				}
				if state == "its profile is current" {
					h.useProfile(t, "q")
				}
			}
			renameTeam(t, h.relay, h.beta, id)
			for _, args := range h.teamCommands(t) {
				want := []string{`team "` + id + `" is not known`}
				if state != "no profile is in it" {
					want = append(want, "did not answer")
				}
				r := h.command(t, append([]string{"--team", id}, args...)...)
				wantFail(t, r, want...)
				if r.err != nil && strings.Contains(r.err.Error(), "--team "+h.beta) {
					t.Errorf("%v proposes the other team: %v", args, r.err)
				}
			}
			if n := gotCalls(h.relay); n != 0 {
				t.Errorf("the other team got %d calls", n)
			}
		})
	}
}

// This machine has a link to the right relay and a link to another relay that sends the same team id. While the session
// at the right relay is not valid, no command goes to the other one: in no order of the links, and also when the other
// relay lists this machine (via "self").
func TestTeamIDWithTwoLinks(t *testing.T) {
	for _, rightFirst := range []bool{true, false} {
		for _, self := range []string{"no", "yes", "yes, and its link is gone"} {
			for _, state := range []string{"ended", "ended, and the current profile is on a third relay", "valid"} {
				t.Run(fmt.Sprintf("right link first %v, self %v, %s", rightFirst, self, state), func(t *testing.T) {
					h := newImportHub(t, true, "acme")
					addNode(h.relay, h.acme, true, "view", "create")
					h.relay.AddDen("g1", shellDen(devID, "dev"))
					far, team := h.addRelay(t, "q", "zzz")
					far.SetTeamID(team, h.acme)
					far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
					far.AddDen("x2", shellDen(webID, "dev"))
					if self != "no" {
						far.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
					}
					h.links = append(h.links, model.NodeLink{ID: "l-far", RelayURL: far.URL(), TeamID: h.acme, TeamName: "zzz", NodeID: "n1", Connected: true})
					if !rightFirst {
						slices.Reverse(h.links)
					}
					if strings.HasSuffix(self, "gone") {
						h.goneLink = "l-far"
					}
					h.useProfile(t, "p")
					if state == "valid" {
						must(t, h.command(t, "--team", h.acme, "den", "exec", "dev", "--", "true"))
						if len(h.relay.Execs()) != 1 || gotCalls(far) != 0 {
							t.Errorf("%d calls to the right relay, %d to the other one", len(h.relay.Execs()), gotCalls(far))
						}
						return
					}
					h.signIn(t, "p", h.relay, "ended")
					third := state != "ended"
					if third {
						h.addRelay(t, "r", "gamma")
						h.useProfile(t, "r")
					}
					for _, args := range h.teamCommands(t) {
						r := h.command(t, append([]string{"--team", h.acme}, args...)...)
						if third {
							wantFail(t, r, "several relay URLs have a team with the id "+h.acme, host(h.relay), host(far))
						} else {
							wantFail(t, r)
						}
						r = h.command(t, append([]string{"--team", h.acme, "--profile", "p"}, args...)...)
						wantFail(t, r, host(h.relay))
						if r.err != nil && strings.Contains(r.err.Error(), host(far)) {
							t.Errorf("--profile p %v names the other relay: %v", args, r.err)
						}
					}
					if n := gotCalls(far) + len(h.node.Imports()) + len(h.node.DenCalls()); n != 0 {
						t.Errorf("%d calls to the other relay or to this machine", n)
					}
				})
			}
		}
	}
}

// Another relay cannot change which team a slug means, in no order of the profiles.
func TestTeamSlugOfAnotherRelay(t *testing.T) {
	for _, first := range []bool{true, false} { // the profile p is the first one in the file
		for _, swap := range []bool{true, false} {
			h := newImportHub(t, first)
			h.relay.AddNode(model.NodeSummary{ID: "a1", Name: "studio", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
			h.relay.AddDen("a1", shellDen(devID, "dev"))
			addNode(h.relay, h.beta, true, "view", "create")
			h.relay.AddDen("g1", shellDen(webID, "dev"))
			// The relay of q gives the id of acme another slug. The slug acme has a team of its own, or the id of beta.
			far, one := h.addRelay(t, "q", "zzz")
			two := far.AddTeam("acme", "ann@example.com")
			far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: two, Allowed: []string{"view", "create"}})
			far.AddDen("x2", shellDen("cccccccccccc", "dev"))
			far.SetTeamID(one, h.acme)
			if swap {
				far.SetTeamID(two, h.beta)
				two = h.beta
			}
			if !first {
				h.signIn(t, "p", h.relay, h.session)
			}
			h.useProfile(t, "p")
			for _, args := range h.teamCommands(t) {
				wantFail(t, h.command(t, append([]string{"--team", "acme"}, args...)...), "several teams", "id "+h.acme+", slug acme, profile p", "id "+two+", slug acme, profile q")
			}
			if n := gotCalls(h.relay) + gotCalls(far); n != 0 {
				t.Errorf("first %v, swap %v: %d calls", first, swap, n)
			}
			// The id means the team on the relay of the current profile. --profile limits the slug to one relay.
			must(t, h.command(t, "--team", h.acme, "den", "exec", "dev", "--", "true"))
			must(t, h.command(t, "--team", "acme", "--profile", "p", "den", "rm", "dev", "--yes"))
			if n := gotCalls(far); n != 0 || len(h.relay.Execs()) != 1 {
				t.Errorf("first %v, swap %v: %d calls to the other relay, %d to the right one", first, swap, n, len(h.relay.Execs()))
			}
			wantCalls(t, h.relay, "delete "+devID)
		}
	}
}

// Two accounts are in one team of one relay. The session of the one that can see more ended.
func TestTeamWithASecondAccount(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true)
		addNode(h.relay, h.acme, true, "view", "create")
		h.relay.AddDen("g1", shellDen(devID, "dev"))
		h.signIn(t, "admin", h.relay, "ended")
		return h
	}
	const what = `profile "admin": its relay did not answer, or its session is not valid`
	for _, slug := range []bool{true, false} {
		h := setup(t)
		team := h.acme
		if slug {
			team = "acme"
		}
		for _, args := range h.teamCommands(t) {
			wantFail(t, h.command(t, append([]string{"--team", team}, args...)...), what)
		}
		if n := gotCalls(h.relay); n != 0 {
			t.Errorf("--team %s: %d calls", team, n)
		}
		if r := must(t, h.command(t, "--team", team, "den", "ports", "dev")); !strings.Contains(r.stderr, what) {
			t.Errorf("--team %s den ports: stderr %q", team, r.stderr)
		}
		must(t, h.command(t, "--team", team, "den", "rm", devID, "--yes"))
		wantCalls(t, h.relay, "delete "+devID)
	}
}

// waitCounter is a relay that does not work. It counts the times that somebody waits for it: requests at the same time are one wait.
type waitCounter struct {
	mu            sync.Mutex
	active, waits int
}

func (c *waitCounter) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	if c.active == 0 {
		c.waits++
	}
	c.active++
	c.mu.Unlock()
	time.Sleep(500 * time.Millisecond)
	c.mu.Lock()
	c.active--
	c.mu.Unlock()
	w.WriteHeader(http.StatusServiceUnavailable)
}

// While one relay hangs, --team adds no wait to a command.
func TestTeamWaits(t *testing.T) {
	h := newImportHub(t, true)
	addNode(h.relay, h.acme, true, "view", "create")
	h.relay.AddDen("g1", shellDen(devID, "dev"))
	far, gamma := h.addRelay(t, "q", "gamma")
	far.AddDen("x1", shellDen(webID, "web"))
	slow := &waitCounter{}
	srv := httptest.NewServer(slow)
	t.Cleanup(srv.Close)
	ps, err := profiles.Open(h.home)
	if err == nil {
		err = ps.Put(profiles.Entry{Profile: model.Profile{Name: "vpn", RelayURL: srv.URL}, Session: "s"})
	}
	if err != nil {
		t.Fatal(err)
	}
	h.useProfile(t, "p")
	for _, tc := range []struct {
		team, args string
		max        int
	}{
		{"", "node ls", 1},
		{h.acme, "node ls", 1}, {gamma, "node ls", 1}, {"acme", "node ls", 1},
		{h.acme, "den ls", 2}, {gamma, "den ls", 2}, {"acme", "den ls", 2},
		{h.acme, "den exec " + devID + " -- true", 2}, {gamma, "den exec " + webID + " -- true", 2}, {"acme", "den exec " + devID + " -- true", 2},
	} {
		args := strings.Fields(tc.args)
		if tc.team != "" {
			args = append([]string{"--team", tc.team}, args...)
		}
		slow.waits = 0
		must(t, h.command(t, args...))
		if slow.waits > tc.max {
			t.Errorf("--team %q %s: %d waits, want at most %d", tc.team, tc.args, slow.waits, tc.max)
		}
	}
}

// A hub 0.3.1 takes the first team that has the value as id, slug or name. So `link add` finds the team before it asks the hub.
func TestLinkAddWithAnOldHub(t *testing.T) {
	const right, byName, byID = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"
	teams := []model.Team{{ID: byName, Slug: "ops-two", Name: "ops"}, {ID: "", Slug: "ghost", Name: "Ghost"}, {ID: right, Slug: "ops", Name: "Zeta"}, {ID: byID, Slug: "lab", Name: "Lab"}}
	for _, tc := range []struct {
		team   string
		rename bool // the team byID has the id of the right team as its name
		old    bool
		want   string // the team in the request, "" for none
		msg    string
	}{
		{"ops", false, true, "", "several teams"},
		{"zeta", false, true, right, ""},
		{right, false, true, right, ""},
		{right, true, false, right, ""},
		{right, true, true, "", "knoll update"},
		{"zeta", true, true, "", "knoll update"},
		{"dddddddddddddddd", false, true, "", "no team"},
		{"ghost", false, true, "", "no team"},
	} {
		home := tempDir(t)
		ps, err := profiles.Open(home)
		if err == nil {
			err = ps.Put(profiles.Entry{Profile: model.Profile{Name: "p", RelayURL: "https://relay.example.com"}, Session: "s"})
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(home, "local-token"), []byte("tok"), 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		list := slices.Clone(teams)
		if tc.rename {
			list[3].Name = right
		}
		me := model.Me{Context: "local", Version: "0.3.2", APIFeatures: model.HubFeatures()}
		if tc.old {
			me = model.Me{Context: "local", Version: "0.3.1", APIFeatures: []string{model.HubFeatureEntrances}}
		}
		var sent []string
		mux := http.NewServeMux()
		answer := func(v any) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
		}
		mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
		mux.HandleFunc("GET /api/v1/me", answer(me))
		mux.HandleFunc("GET /api/v1/profiles/p/relay/api/v1/teams", answer(list))
		mux.HandleFunc("POST /api/v1/links", func(w http.ResponseWriter, r *http.Request) {
			var req model.LinkRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			sent = append(sent, req.Team)
			answer(model.NodeLink{ID: "l1", TeamID: req.Team})(w, r)
		})
		srv := httptest.NewServer(mux)
		r := runCLIAt(t, home, strings.TrimPrefix(srv.URL, "http://"), "", "link", "add", "--team", tc.team)
		srv.Close()
		if tc.want == "" {
			wantFail(t, r, tc.msg)
		} else if r.err != nil {
			t.Errorf("--team %s, old %v: %v", tc.team, tc.old, r.err)
		}
		if got := strings.Join(sent, " "); got != tc.want {
			t.Errorf("--team %s, rename %v, old %v: the request has the team %q, want %q", tc.team, tc.rename, tc.old, got, tc.want)
		}
	}
}

// Two relays send one team id. Only the nodes of one relay count, and the archive never goes to the other one.
func TestImportTeamIDOnTwoRelays(t *testing.T) {
	setup := func(t *testing.T, current string) (h *importHub, far *apiclienttest.Hub) {
		h = newImportHub(t, true)
		addNode(h.relay, h.acme, true, "view", "create")
		far, id := h.addRelay(t, "q", "zzz")
		far.SetTeamID(id, h.acme)
		far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
		h.addRelay(t, "r", "gamma")
		h.useProfile(t, current)
		return h, far
	}
	wantFar := func(t *testing.T, h *importHub, far *apiclienttest.Hub, r result) {
		t.Helper()
		if got := far.Imports(); r.err != nil || len(got) != 1 || got[0].Node != "x2" || len(h.relay.Imports()) != 0 {
			t.Fatalf("want one den on the other relay: %+v\n%+v", r, got)
		}
	}
	h, _ := setup(t, "p")
	h.wantTeam(t, h.runLocal(t, false, "", "", "--team", h.acme), h.acme, "g1")
	h, far := setup(t, "q")
	wantFar(t, h, far, h.runLocal(t, false, "", "", "--team", h.acme))
	h, far = setup(t, "r")
	h.wantNothing(t, h.runLocal(t, false, "", "", "--team", h.acme), "several relay URLs have a team with the id "+h.acme, "Use --profile:",
		titled("acme", h.relay)+": id "+h.acme+", slug acme, profile p\n", titled("zzz", far)+": id "+h.acme+", slug zzz, profile q")
	wantFar(t, h, far, h.runLocal(t, false, "", "q", "--team", h.acme))
}

// proposedImport returns the arguments and the KNOLL_PROFILE of the import or create that an error proposes. env is the value of
// the terminal: a prefix in the line replaces it.
func proposedImport(t *testing.T, r result, env string) (args []string, profile string) {
	t.Helper()
	_, line, ok := strings.Cut(strings.Replace(r.err.Error(), "\nTo create the den in ", "\nTo import into ", 1), "\nTo import into ")
	_, line, ok2 := strings.Cut(line, ":\n  ")
	line, _, _ = strings.Cut(line, "\n")
	line, prefix := strings.CutPrefix(line, "KNOLL_PROFILE= ")
	line, ok3 := strings.CutPrefix(line, "knoll ")
	if !ok || !ok2 || !ok3 {
		t.Fatalf("no import in %v", r.err)
	}
	if prefix {
		env = ""
	}
	for _, w := range strings.Fields(line) {
		args = append(args, strings.Trim(w, "'"))
	}
	return args, env
}

// The line that a refused import proposes goes to the team that the text names, when the user copies it.
func TestProposedImportGoesToItsTeam(t *testing.T) {
	// The right relay has a link of this machine, and the relay of q sends the same team id.
	setup := func(t *testing.T) (h *importHub, far *apiclienttest.Hub) {
		h = newImportHub(t, true, "acme")
		addNode(h.relay, h.acme, true, "view", "create")
		far, id := h.addRelay(t, "q", "zzz")
		far.SetTeamID(id, h.acme)
		far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
		h.addRelay(t, "r", "gamma")
		return h, far
	}
	again := func(t *testing.T, h *importHub, r result, env string) result {
		args, env := proposedImport(t, r, env)
		return runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", args...)
	}
	for _, current := range []string{"p", "q", "r"} {
		for _, env := range []string{"", "p"} {
			h, _ := setup(t)
			h.signIn(t, "p", h.relay, "ended")
			h.useProfile(t, current)
			args := []string{"--team", h.acme}
			if env == "" {
				args = append(args, "--profile", "p")
			}
			r := h.runLocal(t, false, "", env, args...)
			h.wantNothing(t, r, "To import into "+titled("acme", h.relay)+":\n")
			h.signIn(t, "p", h.relay, h.session)
			h.useProfile(t, current)
			h.wantTeam(t, again(t, h, r, env), h.acme, "g1")
		}
	}
	// The slug is not clear, because the profile of the right relay is silent. The text names the team of q.
	h, far := setup(t)
	h.links = append(h.links, model.NodeLink{ID: "l-far", RelayURL: far.URL(), TeamID: h.acme, TeamName: "zzz", NodeID: "n1", Connected: true})
	h.signIn(t, "p", h.relay, "ended")
	h.useProfile(t, "r")
	r := h.runLocal(t, false, "", "", "--team", "zzz")
	h.wantNothing(t, r, "To import into "+titled("zzz", far)+":\n", titled("acme", h.relay)+" (--team "+h.acme+" --profile p)")
	if r = again(t, h, r, ""); r.err != nil || len(far.Imports()) != 1 || len(h.relay.Imports()) != 0 {
		t.Errorf("the proposed line: %+v", r)
	}
	// One relay with two URLs, and the link does not work now.
	h = newImportHub(t, true, "acme")
	addNode(h.relay, h.acme, true, "view", "create")
	h.links[0].RelayURL, h.links[0].TeamName, h.links[0].Connected = strings.Replace(h.relay.URL(), "127.0.0.1", "localhost", 1), "Old name", false
	h.addRelay(t, "r", "gamma")
	h.useProfile(t, "r")
	r = h.runLocal(t, false, "", "", "--team", "acme")
	h.wantNothing(t, r, "it is not clear which team")
	h.wantTeam(t, again(t, h, r, ""), h.acme, "g1")
	// No known profile is in the team: no line, but what to add.
	for _, env := range []string{"", "r"} {
		h = newImportHub(t, false, "acme")
		h.addRelay(t, "r", "gamma")
		args := []string{"--team", h.acme}
		if env == "" {
			args = append(args, "--profile", "r")
		}
		r = h.runLocal(t, false, "", env, args...)
		h.wantNothing(t, r, "knoll login --relay "+h.relay.URL(), "\n  Run the same import again, with a --profile that is in the team, and --team "+h.acme+".")
		if strings.Contains(r.err.Error(), "knoll den import") {
			t.Errorf("proposes an import: %v", r.err)
		}
	}
}
