package main

import (
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

const nodeRefWords = "a node ref in --node and no --team"

// holdRelay makes a relay refuse each request until open is called.
func holdRelay(relay *apiclienttest.Hub) (open func()) {
	next := relay.Server.Config.Handler
	var answers atomic.Bool
	relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !answers.Load() {
			http.Error(w, "later", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
	return func() { answers.Store(true) }
}

// sameTeamID gives the team of far the id of acme, the node far-2 and a den dev.
func (h *importHub) sameTeamID(far *apiclienttest.Hub, team string) {
	far.SetTeamID(team, h.acme)
	far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
	far.AddDen("x2", shellDen(webID, "dev"))
}

var givenToUse = regexp.MustCompile(`give (.*?) to use team`)

// copyProposal runs the command args again with what its refusal says. base are the flags that stay. ref is the node
// that a user takes from `knoll node ls` when the text asks for a node ref.
func (h *importHub) copyProposal(t *testing.T, r result, base, args []string, ref string) result {
	t.Helper()
	if r.err == nil {
		t.Fatalf("no refusal: %+v", r)
	}
	text := r.err.Error()
	if strings.Contains(text, nodeRefWords) {
		if strings.Contains(text, "--team "+h.acme) {
			t.Errorf("a node ref, and also --team: %s", text)
		}
		return h.command(t, append(append(append([]string{}, base...), "--node", ref), args...)...)
	}
	if args[1] == "import" || args[1] == "create" {
		again, env := proposedImport(t, r, "")
		return runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", again...)
	}
	m := givenToUse.FindStringSubmatch(text)
	if m == nil {
		t.Fatalf("no proposal: %s", text)
	}
	return h.command(t, append(append(append([]string{}, base...), strings.Fields(m[1])...), args...)...)
}

// What a refusal proposes goes to the team that its text names, with profiles on two relays.
func TestProposalWithTwoRelays(t *testing.T) {
	for _, withURL := range []bool{false, true} {
		for i, name := range []string{"exec", "cp", "create", "import", "rm"} {
			t.Run(map[bool]string{false: "local hub ", true: "--url "}[withURL]+name, func(t *testing.T) {
				h := newImportHub(t, true)
				addNode(h.relay, h.acme, true, "view", "create")
				h.relay.AddDen("g1", shellDen(devID, "dev"))
				far, team := h.addRelay(t, "q", "zzz")
				h.sameTeamID(far, team)
				h.useProfile(t, "q")
				open := holdRelay(far)
				args := h.teamCommands(t)[i]
				var base []string
				if withURL {
					base = []string{"--url", h.url}
				}
				r := h.command(t, append(append([]string{"--team", "acme"}, base...), args...)...)
				open()
				again := must(t, h.copyProposal(t, r, base, args, "p:"+h.acme+":g1"))
				right, other := gotCalls(h.relay), gotCalls(far)
				if name == "create" { // the fake relay does not count it
					right, other = strings.Count(again.stderr, ` on node "gpu" of `), strings.Count(again.stderr, ` on node "far-2" of `)
				}
				if right == 0 || other != 0 {
					t.Errorf("%d calls to the right relay, %d to the other one\nafter %v", right, other, r.err)
				}
			})
		}
	}
}

// The same when several teams have the slug: the text does not say that the id is sufficient.
func TestProposalForSeveralTeams(t *testing.T) {
	h := newImportHub(t, true)
	addNode(h.relay, h.acme, true, "view", "create")
	h.relay.AddDen("g1", shellDen(devID, "dev"))
	h.addRelay(t, "r", "acme")
	far, team := h.addRelay(t, "q", "zzz")
	h.sameTeamID(far, team)
	h.useProfile(t, "q")
	open := holdRelay(far)
	rm := []string{"den", "rm", "dev", "--yes"}
	r := h.command(t, append([]string{"--team", "acme"}, rm...)...)
	wantFail(t, r, `use --profile with the id of the team, because --team "acme" matches several teams`, "id "+h.acme+", slug acme, profile p")
	wantFail(t, h.command(t, append([]string{"--team", "acme", "--url", h.url}, rm...)...), "use "+nodeRefWords+", because")
	h.wantNothing(t, h.runLocal(t, false, "", "", "--team", "acme"), "Use --profile with the id of the team:")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), "Use "+nodeRefWords+":")
	open()
	must(t, h.command(t, append([]string{"--team", h.acme, "--profile", "p"}, rm...)...))
	if n := gotCalls(far); n != 0 {
		t.Errorf("%d calls to the other relay", n)
	}
	wantCalls(t, h.relay, "delete "+devID)
}

// The sign-in and then the import. With no other relay, the id is sufficient. With another one, the text asks for the
// profile first.
func TestImportAfterTheSignIn(t *testing.T) {
	for _, other := range []bool{false, true} {
		h := newImportHub(t, false, "acme")
		h.share(h.acme, "view", "create")
		var far *apiclienttest.Hub
		var team string
		if other {
			far, team = h.addRelay(t, "q", "zzz")
		}
		r := h.runLocal(t, false, "", "", "--team", h.acme)
		h.wantNothing(t, r, "\n  knoll login --relay "+h.relay.URL())
		text := r.err.Error()
		h.signIn(t, "new", h.relay, h.session)
		if other {
			h.sameTeamID(far, team)
		}
		if !strings.Contains(text, "\n  knoll den import ") {
			if want := "\n  Run the same import again, with a --profile that is in the team, and --team " + h.acme + "."; !other || !strings.Contains(text, want) {
				t.Fatalf("other relay %v: error %q\nhas no %q", other, text, want)
			}
			h.wantTeam(t, h.runLocal(t, false, "", "", "--profile", "new", "--team", h.acme), h.acme, "n1")
			continue
		}
		args, env := proposedImport(t, r, "")
		h.wantTeam(t, runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", args...), h.acme, "n1")
	}
	// With --url, no profile helps: the text says where the node ref comes from.
	h := newImportHub(t, false, "acme")
	h.addRelay(t, "q", "zzz")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.acme), "\n  knoll login --relay "+h.relay.URL(),
		"\n  Run the same import again, with "+nodeRefWords+": sign in to the relay of the team, then take the ref from `knoll node ls`.")
}

// Two accounts at the relay of the team, and both sessions ended. Only the current one is in the team.
func TestProposalWithTwoSilentAccounts(t *testing.T) {
	for _, other := range []bool{false, true} {
		h := newImportHub(t, false, "acme")
		h.share(h.acme, "view", "create")
		h.relay.AddUser("bob@example.com", "pw")
		h.signIn(t, "b", h.relay, "ended")
		h.signIn(t, "p2", h.relay, "ended")
		if other {
			h.addRelay(t, "q", "gamma")
		}
		h.useProfile(t, "p2")
		r := h.runLocal(t, false, "", "", "--team", h.acme)
		h.wantNothing(t, r)
		h.signIn(t, "b", h.relay, h.relay.Session("bob@example.com"))
		h.signIn(t, "p2", h.relay, h.session)
		args, env := proposedImport(t, r, "")
		h.wantTeam(t, runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", args...), h.acme, "n1")
	}
}

// Two accounts at the relay of the team: p is in the team, and the session of the current one ended. The proposal has
// the profile that works now.
func TestProposalWithAGoodAccount(t *testing.T) {
	for i, name := range []string{"exec", "cp", "create", "import", "rm"} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true)
			addNode(h.relay, h.acme, true, "view", "create")
			h.relay.AddDen("g1", shellDen(devID, "dev"))
			h.addRelay(t, "q", "gamma")
			h.signIn(t, "b", h.relay, "ended")
			h.useProfile(t, "b")
			args := h.teamCommands(t)[i]
			r := h.command(t, append([]string{"--team", "acme"}, args...)...)
			wantFail(t, r, "--profile p")
			again := must(t, h.copyProposal(t, r, nil, args, ""))
			calls := gotCalls(h.relay)
			if name == "create" { // the fake relay does not count it
				calls = strings.Count(again.stderr, ` on node "gpu" of `)
			}
			if calls == 0 {
				t.Errorf("no call to the relay\nafter %v", r.err)
			}
		})
	}
	// A given profile stays, also when it is silent and another one is in the team.
	h := newImportHub(t, true, "acme")
	h.share(h.acme, "view", "create")
	h.addRelay(t, "q", "gamma")
	h.signIn(t, "b", h.relay, "ended")
	r := h.runLocal(t, false, "", "b", "--team", h.acme)
	h.wantNothing(t, r, "--profile b")
	h.signIn(t, "b", h.relay, h.session)
	args, env := proposedImport(t, r, "")
	h.wantTeam(t, runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", args...), h.acme, "n1")
}

// warnedFlags is what the warning about a local den gives for the team acme.
func warnedFlags(t *testing.T, h *importHub, r result) string {
	t.Helper()
	h.wantLocal(t, r)
	_, text, ok := strings.Cut(r.stderr, "add its flag: "+titled("acme", h.relay)+" (")
	text, _, ok2 := strings.Cut(text, ")")
	if !ok || !ok2 {
		t.Fatalf("no team in the warning: %q", r.stderr)
	}
	return text
}

// With profiles on two relays, what the warning gives selects the linked team or nothing.
func TestImportWarningAndAnotherRelay(t *testing.T) {
	setup := func(t *testing.T) (h *importHub, far *apiclienttest.Hub) {
		h = newImportHub(t, true, "acme")
		h.share(h.acme, "view", "create")
		far, team := h.addRelay(t, "q", "zzz")
		h.sameTeamID(far, team)
		far.SetAllowed("ann@example.com", "x2", "view") // this machine is the only node that can create
		h.useProfile(t, "q")
		h.signIn(t, "p", h.relay, "ended")
		return h, far
	}
	for _, oldHub := range []bool{false, true} {
		for _, later := range []string{"the session is still ended", "both relays work"} {
			h, far := setup(t)
			h.oldNodes = oldHub
			given := warnedFlags(t, h, h.runLocal(t, false, "", ""))
			far.SetAllowed("ann@example.com", "x2", "view", "create")
			if later == "both relays work" {
				h.signIn(t, "p", h.relay, h.session)
			}
			r := h.runLocal(t, false, "", "", strings.Fields(given)...)
			if n := len(far.Imports()); n != 0 {
				t.Errorf("old hub %v, %s: %s sent the archive to the other relay", oldHub, later, given)
			}
			if works := r.err == nil && len(h.relay.Imports()) == 1; works != (later == "both relays work") {
				t.Errorf("old hub %v, %s: %s gives %+v", oldHub, later, given, r)
			}
			if want := "--team " + h.acme + " --profile p"; given != want {
				t.Errorf("old hub %v: the warning gives %q, want %q", oldHub, given, want)
			}
		}
		h, _ := setup(t)
		h.oldNodes = oldHub
		if given := warnedFlags(t, h, h.run(t, false, "", h.archive)); !strings.HasPrefix(given, nodeRefWords) {
			t.Errorf("old hub %v, --url: the warning gives %q", oldHub, given)
		}
	}
	// The question, when the hub does not give its profiles.
	h, _ := setup(t)
	h.noProfiles = true
	h.wantNothing(t, h.runLocal(t, true, "2\n", ""), " --team "+h.acme+" --profile p")
}

// The warning lists a linked team also when a profile is in it.
func TestImportWarningForAMember(t *testing.T) {
	for _, withURL := range []bool{false, true} {
		for _, other := range []bool{false, true} {
			h := newImportHub(t, true, "acme")
			h.share(h.acme, "view") // the member may not create on this machine
			if other {
				far, _ := h.addRelay(t, "q", "gamma")
				far.SetAllowed("ann@example.com", "x1", "view")
			}
			want := "--team " + h.acme
			var r result
			if withURL {
				r = h.run(t, false, "", h.archive)
				if other {
					want = nodeRefWords
				}
			} else {
				r = h.runLocal(t, false, "", "")
				if other {
					want += " --profile p"
				}
			}
			if given := warnedFlags(t, h, r); given != want {
				t.Errorf("--url %v, other relay %v: the warning gives %q, want %q", withURL, other, given, want)
			}
		}
	}
}
