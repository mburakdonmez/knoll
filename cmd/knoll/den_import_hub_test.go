package main

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
)

// Each relay gets one request for its teams, and never the value of --team.
func TestImportReadsTeamsOnce(t *testing.T) {
	spy := func(relay *apiclienttest.Hub) *[]string {
		var got []string
		next := relay.Server.Config.Handler
		relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/teams" {
				got = append(got, r.Header.Get("X-Knoll-Team"))
			}
			next.ServeHTTP(w, r)
		})
		return &got
	}
	for _, local := range []bool{false, true} {
		h := newImportHub(t, true, "acme")
		h.share(h.acme, "view", "create")
		far, _ := h.addRelay(t, "q", "gamma")
		near, other := spy(h.relay), spy(far)
		var r result
		if local {
			r = h.runLocal(t, false, "", "", "--team", "acme")
		} else {
			r = h.run(t, false, "", h.archive, "--team", "acme")
		}
		h.wantTeam(t, r, h.acme, "n1")
		if !slices.Equal(*near, []string{""}) || !slices.Equal(*other, []string{""}) {
			t.Fatalf("local %v: X-Knoll-Team of the calls: %q and %q", local, *near, *other)
		}
	}
}

// Ctrl-C at the node question ends the command at once, for den import and den create.
func TestNodeQuestionCtrlC(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.share(h.acme, "view", "create")
	defer setTTY(true, true)()
	for _, args := range [][]string{{"import", h.archive}, {"create", "--kind", "shell"}} {
		in := &interruptedInput{}
		r := runCLIInput(t, h.home, "127.0.0.1:1", "", in, append([]string{"den", "--url", h.url}, args...)...)
		if in.answered.Load() {
			t.Fatalf("%v waited for an answer: %+v", args, r)
		}
		h.wantNothing(t, r, "canceled")
		if !strings.Contains(r.stderr, "Node [1-2]: \n") || strings.Contains(r.stderr, "Creating") {
			t.Fatalf("%v: %q", args, r.stderr)
		}
	}
}

// An old link can have no team until its relay answers: it is no choice.
func TestImportLinkWithoutTeam(t *testing.T) {
	h := newImportHub(t, false, "ops")
	h.links[0].TeamID, h.links[0].TeamName = "", ""
	r := h.run(t, true, "", h.archive)
	h.wantLocal(t, r)
	if strings.Contains(r.stderr, "warning") || strings.Contains(r.stderr, "which node") {
		t.Fatalf("a link without a team: %q", r.stderr)
	}
}

// Two links to one team: the one that works counts, in each order.
func TestImportTwoLinksToOneTeam(t *testing.T) {
	for _, stoppedLast := range []bool{true, false} {
		setup := func(t *testing.T, signedIn bool, team string) *importHub {
			h := newImportHub(t, signedIn, team)
			stopped := h.links[0]
			stopped.ID, stopped.RelayURL, stopped.Connected = "l-old", "https://old.example.com", false
			h.links = append(h.links, stopped)
			if !stoppedLast {
				slices.Reverse(h.links)
			}
			return h
		}
		h := setup(t, true, "acme")
		h.share(h.acme, "view")
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.acme), "it may not create dens on this node there")
		h = setup(t, false, "ops")
		r := h.run(t, true, "2\n", h.archive)
		h.wantNothing(t, r, "\n  knoll login --relay https://relay.example.com\n")
		if !strings.Contains(r.stderr, "not usable now: sign in first\n") || strings.Contains(r.err.Error(), "offline") {
			t.Fatalf("stopped link last %v: a text about the stopped link: %q %v", stoppedLast, r.stderr, r.err)
		}
	}
}

// A question that goes to a file is no question: the import acts as without a terminal. den create does not change.
func TestImportQuestionNeedsTerminal(t *testing.T) {
	defer setTTY(true, false)()
	run := func(h *importHub, answer string, args ...string) result {
		return runCLI(t, h.home, answer, append([]string{"den", "--url", h.url}, args...)...)
	}
	h := newImportHub(t, false, "ops")
	r := run(h, "2\n", "import", h.archive)
	h.wantLocal(t, r)
	if !strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "which node") {
		t.Fatalf("stderr is a file: %q", r.stderr)
	}
	h = newImportHub(t, true, "acme")
	addNode(h.relay, h.acme, true, "view", "create")
	h.share(h.acme, "view", "create")
	h.wantNothing(t, run(h, "1\n", "import", h.archive), "several nodes can create dens")
	h.wantNothing(t, run(h, "x\n", "create", "--kind", "shell"), "not a node number")
	h.wantTeam(t, run(h, "1\n", "import", h.archive, "--team", "acme"), h.acme, "n1")
}

// --local without a local hub is an error that does not need the relay.
func TestImportLocalWithoutHub(t *testing.T) {
	const want = "--local needs a node on this machine"
	h := newImportHub(t, true)
	var calls []string
	next := h.relay.Server.Config.Handler
	h.relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		next.ServeHTTP(w, r)
	})
	h.wantNothing(t, runCLI(t, h.home, "", "den", "import", h.archive, "--local"), want)
	if len(calls) != 0 {
		t.Fatalf("calls to the relay of the profile: %q", calls)
	}
	h.wantNothing(t, runCLI(t, tempDir(t), "", "den", "import", h.archive, "--local", "--url", h.relay.URL(), "--token", h.session), want)
	if !slices.Equal(calls, []string{"/api/v1/me"}) { // it says if the URL is a local hub
		t.Fatalf("calls to the relay at --url: %q", calls)
	}
	h.relay.Server.Close()
	h.wantNothing(t, runCLI(t, h.home, "", "den", "import", h.archive, "--local"), want)
	h.wantNothing(t, runCLI(t, tempDir(t), "", "den", "import", h.archive, "--local"), want) // no profile
}

// A relay that holds the request for its teams does not stop the import.
func TestImportRelayHoldsTeams(t *testing.T) {
	old := apiclient.TeamsTimeout
	apiclient.TeamsTimeout = time.Second
	defer func() { apiclient.TeamsTimeout = old }()
	var released atomic.Bool
	hold := func(_ http.ResponseWriter, r *http.Request) bool {
		select {
		case <-r.Context().Done():
		case <-time.After(8 * time.Second):
			released.Store(true)
		}
		return true
	}
	setup := func(t *testing.T) (h *importHub, far *apiclienttest.Hub) {
		h = newImportHub(t, true, "acme", "beta")
		h.share(h.acme, "view", "create")
		far, _ = h.addRelay(t, "q", "gamma")
		return h, far
	}
	h, far := setup(t)
	onTeams(far, hold)
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", h.acme), h.acme, "n1")
	h, far = setup(t)
	onTeams(far, hold)
	h.wantTeam(t, h.run(t, true, "2\n", h.archive), h.acme, "n1")
	h, _ = setup(t)
	onTeams(h.relay, hold)
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", h.acme), h.acme, "n1") // its node shows the team
	h, _ = setup(t)
	onTeams(h.relay, hold)
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.beta), "The relay of profile p did not answer", "knoll login --relay "+h.relay.URL()+" --profile p")
	if released.Load() {
		t.Fatal("the import waited for the relay")
	}
}

// The relays get the request for their teams at the same time: each one here waits for the other.
func TestImportAsksRelaysTogether(t *testing.T) {
	h := newImportHub(t, true)
	far, _ := h.addRelay(t, "q", "gamma")
	near, other := make(chan struct{}), make(chan struct{})
	var alone atomic.Bool
	meet := func(mine, theirs chan struct{}) func(http.ResponseWriter, *http.Request) bool {
		return func(http.ResponseWriter, *http.Request) bool {
			close(mine)
			select {
			case <-theirs:
			case <-time.After(8 * time.Second):
				alone.Store(true)
			}
			return false
		}
	}
	onTeams(h.relay, meet(near, other))
	onTeams(far, meet(other, near))
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "typo"), `team "typo" is not known`)
	if alone.Load() {
		t.Fatal("one relay had to answer before the other got its request")
	}
}
