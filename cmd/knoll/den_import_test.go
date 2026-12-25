package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

type linkedBackend struct {
	hubBackend
	h *importHub
}

func (b linkedBackend) Links() []model.NodeLink {
	return slices.DeleteFunc(slices.Clone(b.h.links), func(l model.NodeLink) bool { return l.ID == b.h.goneLink })
}

// LinkOn has a proof for the URL of a link, and for localhost and 127.0.0.1 as two URLs of one relay.
func (b linkedBackend) HostLink(context.Context, profiles.Entry) (string, string) { return "", "" }
func (b linkedBackend) LinkOn(_ context.Context, p profiles.Entry, team string) (string, hub.LinkProof) {
	for _, l := range b.h.links {
		if l.TeamID == team && l.NodeID == "n1" && l.Connected && strings.Replace(l.RelayURL, "localhost", "127.0.0.1", 1) == p.RelayURL {
			return l.ID, hub.ProofLinkURL
		}
	}
	if b.h.host != "" && !b.h.noProof && team == b.h.host && p.RelayURL == b.h.relay.URL() {
		return "host", hub.ProofLinkURL
	}
	return "", hub.NoProof
}

// importHub is a real local hub: node n1 (laptop) of this machine, its links, and the profiles of a fake relay.
type importHub struct {
	url         string
	home        string
	node, relay *apiclienttest.Hub
	others      []*apiclienttest.Hub // more relays (addRelay)
	links       []model.NodeLink
	goneLink    string // its relay removed this link after the hub made the node list
	acme, beta  string // team ids on the relay
	session     string
	archive     string
	linksDown   bool
	host        string // the relay runs in the process of the hub, and its team with this id has the node
	hostName    string // "": acme
	hostURL     string // "": the URL of relay
	noProof     bool   // the hub cannot make sure that a node of the relay is this machine
	oldLinks    bool   // the hub does not know ?host=true
	meDown      bool
	noProfiles  bool // the request for the profiles fails
	oldNodes    bool // the node list of a hub 0.3.1: it does not say what is missing
}

const archiveBody = "the archive"

// newImportHub links the node to the teams that links names: acme and beta are teams of ann on the
// relay, any other name is a team that ann is not in. profile p signs ann in when signedIn is set.
func newImportHub(t *testing.T, signedIn bool, links ...string) *importHub {
	t.Helper()
	h := &importHub{home: tempDir(t), node: newHub(t), relay: apiclienttest.New(t, "tok")}
	h.relay.AddUser("ann@example.com", "pw")
	h.session = h.relay.Session("ann@example.com")
	h.acme = h.relay.AddTeam("acme", "ann@example.com")
	beta, err := apiclient.New(h.relay.URL(), h.session).CreateTeam(t.Context(), model.CreateTeamRequest{Name: "Beta Labs", Slug: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	h.beta = beta.ID
	if signedIn {
		h.signIn(t, "p", h.relay, h.session)
	}
	for _, name := range links {
		l := model.NodeLink{ID: "l-" + name, RelayURL: "https://relay.example.com", TeamID: "t-" + name, TeamName: name, NodeID: "n1", Connected: true}
		switch name {
		case "acme":
			l.TeamID, l.RelayURL = h.acme, h.relay.URL()
		case "beta":
			l.TeamID, l.RelayURL, l.TeamName = h.beta, h.relay.URL(), "Beta Labs"
		}
		h.links = append(h.links, l)
	}
	lh, err := hub.New(hub.Config{Backend: linkedBackend{hubBackend{h.node}, h}, Home: h.home})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
		case r.URL.Path == "/api/v1/links" && h.linksDown:
			http.Error(w, "no", http.StatusInternalServerError)
		case r.URL.Path == "/api/v1/links" && h.host != "" && !h.oldLinks && r.URL.Query().Get("host") == "true":
			_ = json.NewEncoder(w).Encode(map[string]any{"links": slices.Concat([]model.NodeLink{}, h.links),
				"host": map[string]string{"relay_url": cmp.Or(h.hostURL, h.relay.URL()), "team_id": h.host, "team_name": cmp.Or(h.hostName, "acme"), "node_id": "n1"}})
		case r.URL.Path == "/api/v1/links" && h.oldLinks:
			r.URL.RawQuery = ""
			lh.ServeHTTP(w, r)
		case r.URL.Path == "/api/v1/profiles" && h.noProfiles:
			http.Error(w, "no", http.StatusInternalServerError)
		case r.URL.Path == "/api/v1/nodes" && h.oldNodes:
			r.URL.RawQuery = ""
			lh.ServeHTTP(w, r)
		case r.URL.Path == "/api/v1/me" && h.meDown:
			http.Error(w, "no", http.StatusServiceUnavailable)
		default:
			lh.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(func() {
		srv.Close()
		lh.Close()
	})
	h.url = srv.URL
	h.archive = filepath.Join(tempDir(t), "dev.den.tar.zst")
	if err := os.WriteFile(h.archive, []byte(archiveBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *importHub) signIn(t *testing.T, name string, relay *apiclienttest.Hub, session string) {
	t.Helper()
	h.signInAt(t, name, relay.URL(), session)
}

func (h *importHub) signInAt(t *testing.T, name, relayURL, session string) {
	t.Helper()
	ps, err := profiles.Open(h.home)
	if err != nil {
		t.Fatal(err)
	}
	if err := ps.Put(profiles.Entry{Profile: model.Profile{Name: name, RelayURL: relayURL}, Session: session}); err != nil {
		t.Fatal(err)
	}
}

// share adds this machine to a relay team; actions are what ann may do there.
func (h *importHub) share(team string, actions ...string) {
	h.relay.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Online: true, TeamID: team, Allowed: actions})
}

// addRelay starts another relay, where profile is in a team with this slug and the node far can create.
func (h *importHub) addRelay(t *testing.T, profile, slug string) (relay *apiclienttest.Hub, team string) {
	t.Helper()
	relay = apiclienttest.New(t, "tok")
	relay.AddUser("ann@example.com", "pw")
	h.signIn(t, profile, relay, relay.Session("ann@example.com"))
	h.others = append(h.others, relay)
	team = relay.AddTeam(slug, "ann@example.com")
	relay.AddNode(model.NodeSummary{ID: "x1", Name: "far", Online: true, TeamID: team, Allowed: []string{"view", "create"}})
	return relay, team
}

// renameTeam gives a team another name.
func renameTeam(t *testing.T, relay *apiclienttest.Hub, team, name string) {
	t.Helper()
	if _, err := apiclient.New(relay.URL(), relay.Session("ann@example.com")).UpdateTeam(t.Context(), team, model.UpdateTeamRequest{Name: &name}); err != nil {
		t.Fatal(err)
	}
}

// sentElsewhere counts the archives that the relays of addRelay got.
func (h *importHub) sentElsewhere() int {
	n := 0
	for _, r := range h.others {
		n += len(r.Imports())
	}
	return n
}

// host is the address of a relay.
func host(relay *apiclienttest.Hub) string { return strings.TrimPrefix(relay.URL(), "http://") }

// titled is how a text names a team of a relay.
func titled(name string, relay *apiclienttest.Hub) string {
	return fmt.Sprintf("team %q on %s", name, host(relay))
}

// addNode adds the node gpu to a relay team.
func addNode(relay *apiclienttest.Hub, team string, online bool, actions ...string) {
	relay.AddNode(model.NodeSummary{ID: "g1", Name: "gpu", Online: online, TeamID: team, Allowed: actions})
}

// setTTY sets if stdin and stderr are terminals, and returns the function that undoes it.
func setTTY(in, question bool) func() {
	oldIn, oldQuestion := inputTTY, questionTTY
	inputTTY = func(*cobra.Command) bool { return in }
	questionTTY = func(*cobra.Command) bool { return question }
	return func() { inputTTY, questionTTY = oldIn, oldQuestion }
}

// runLocal is run without --url: the command finds the running local hub through KNOLL_HOME.
func (h *importHub) runLocal(t *testing.T, tty bool, stdin, profile string, args ...string) result {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.home, "local-token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer setTTY(tty, tty)()
	return runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), profile, stdin, append([]string{"den", "import", h.archive}, args...)...)
}

// run runs knoll den import on the hub. tty: answers come from a terminal.
func (h *importHub) run(t *testing.T, tty bool, stdin string, args ...string) result {
	t.Helper()
	defer setTTY(tty, tty)()
	return runCLI(t, h.home, stdin, append([]string{"den", "import", "--url", h.url}, args...)...)
}

// wantLocal checks that the last command made one den, on this machine without a team.
func (h *importHub) wantLocal(t *testing.T, r result) {
	t.Helper()
	got := h.node.Imports()
	if r.err != nil || len(got) != 1 || got[0].Body != archiveBody || len(h.relay.Imports())+h.sentElsewhere() != 0 {
		t.Fatalf("want one local den: %+v\nlocal %+v, relay %+v", r, got, h.relay.Imports())
	}
}

// wantTeam checks that the last command made one den, through the relay in team.
func (h *importHub) wantTeam(t *testing.T, r result, team, node string) {
	t.Helper()
	got := h.relay.Imports()
	if r.err != nil || len(got) != 1 || got[0].Team != team || got[0].Node != node || got[0].Body != archiveBody || len(h.node.Imports())+h.sentElsewhere() != 0 {
		t.Fatalf("want one den in team %s on %s: %+v\nrelay %+v, local %+v", team, node, r, got, h.node.Imports())
	}
}

// wantNothing checks that the command failed with every text of want, and sent no archive.
func (h *importHub) wantNothing(t *testing.T, r result, want ...string) {
	t.Helper()
	if r.err == nil || len(h.node.Imports())+len(h.relay.Imports())+h.sentElsewhere() != 0 {
		t.Fatalf("want an error and no den: %+v\nlocal %+v, relay %+v", r, h.node.Imports(), h.relay.Imports())
	}
	for _, w := range want {
		if !strings.Contains(r.err.Error(), w) {
			t.Fatalf("error %q\nhas no %q", r.err, w)
		}
	}
	if strings.Contains(r.stderr, "Importing") {
		t.Fatalf("the import started: %q", r.stderr)
	}
}

func TestImportNoLinks(t *testing.T) {
	for _, tty := range []bool{true, false} {
		h := newImportHub(t, false)
		r := h.run(t, tty, "", h.archive, "--name", "dev-2", "--runtime", "docker")
		h.wantLocal(t, r)
		if got := h.node.Imports()[0]; got.Name != "dev-2" || got.Runtime != "docker" {
			t.Fatalf("options: %+v", got)
		}
		if strings.Contains(r.stderr, "warning") || strings.Contains(r.stderr, "which node") {
			t.Fatalf("no links, tty %v: %q", tty, r.stderr)
		}
	}
	// Several nodes and no link: the node question of a terminal, the error without one.
	h := newImportHub(t, true)
	h.share(h.acme, "view", "create")
	h.wantNothing(t, h.run(t, false, "", h.archive), "several nodes can create dens, choose one with --node: n1 (\"laptop\"), p:"+h.acme+":n1 (\"laptop\")")
	h.wantTeam(t, h.run(t, true, "2\n", h.archive), h.acme, "n1")
}

func TestImportLinkedNoTerminalWarns(t *testing.T) {
	for name, links := range map[string][]string{"one link": {"ops"}, "several links": {"ops", "qa"}} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, false, links...)
			r := h.run(t, false, "", h.archive)
			h.wantLocal(t, r)
			want := []string{"warning:", "team secrets cannot attach", "--local"}
			for _, l := range links {
				want = append(want, `team "`+l+`" on relay.example.com (--team t-`+l+")")
			}
			for _, w := range want {
				if !strings.Contains(r.stderr, w) {
					t.Fatalf("stderr %q has no %q", r.stderr, w)
				}
			}
			if strings.Index(r.stderr, "warning:") > strings.Index(r.stderr, "Importing") {
				t.Fatalf("the warning comes after the upload: %q", r.stderr)
			}
		})
	}
}

// --json and an archive on stdin never ask, also on a terminal.
func TestImportNeverAsksWithJSONOrStdin(t *testing.T) {
	h := newImportHub(t, false, "ops")
	r := h.run(t, true, "2\n", h.archive, "--json")
	h.wantLocal(t, r)
	var b model.Den
	if err := json.Unmarshal([]byte(r.stdout), &b); err != nil || b.ID == "" {
		t.Fatalf("stdout is not one den: %v %q", err, r.stdout)
	}
	if !strings.Contains(r.stderr, "warning:") {
		t.Fatalf("--json: %q", r.stderr)
	}

	for _, tty := range []bool{true, false} {
		h = newImportHub(t, false, "ops")
		r = h.run(t, tty, archiveBody, "-")
		h.wantLocal(t, r) // the whole stream is in the den
		if !strings.Contains(r.stderr, "warning:") {
			t.Fatalf("stdin: %q", r.stderr)
		}
	}
	h = newImportHub(t, true)
	h.share(h.acme, "view", "create")
	h.wantNothing(t, h.run(t, true, archiveBody, "-"), "several nodes can create dens")
}

func TestImportAsksOnTerminal(t *testing.T) {
	h := newImportHub(t, true, "acme", "beta", "ops")
	h.share(h.acme, "view", "create")
	h.share(h.beta, "view")
	r := h.run(t, true, "1\n", h.archive)
	h.wantLocal(t, r)
	for _, w := range []string{
		"1) \"laptop\"  this machine", "team secrets cannot attach",
		`2) "laptop"  team "acme" (p) · this machine`,
		"3) \"laptop\"  " + titled("Beta Labs", h.relay) + " · not usable now: you may not create dens there",
		`4) "laptop"  team "ops" on relay.example.com · not usable now: sign in first`,
		"Node [1-4]: ",
	} {
		if !strings.Contains(r.stderr, w) {
			t.Fatalf("question %q\nhas no %q", r.stderr, w)
		}
	}
	if strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "5)") {
		t.Fatalf("a chosen local den needs no warning: %q", r.stderr)
	}
}

func TestImportTerminalAnswers(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme", "beta", "ops")
		h.share(h.acme, "view", "create")
		h.share(h.beta, "view")
		return h
	}
	h := setup(t)
	h.wantTeam(t, h.run(t, true, "2\n", h.archive), h.acme, "n1")

	h = setup(t)
	r := h.run(t, true, "3\n", h.archive)
	h.wantNothing(t, r, "profile p is in "+titled("Beta Labs", h.relay), "create permission")
	if strings.Contains(r.err.Error(), "knoll login") {
		t.Fatalf("a member needs no sign-in: %v", r.err)
	}

	h = setup(t)
	h.wantNothing(t, h.run(t, true, "4\n", h.archive), `no signed-in profile is in team "ops" on relay.example.com`,
		"\n  knoll login --relay https://relay.example.com\n", "\n  Run the same import again, with "+nodeRefWords+": sign in")
	h.wantNothing(t, h.run(t, true, "5\n", h.archive), "not a node number from 1 to 4")
	h.wantNothing(t, h.run(t, true, "", h.archive), "no input on stdin")
}

func TestImportLocal(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.share(h.acme, "view", "create")
	r := h.run(t, true, "", h.archive, "--local")
	h.wantLocal(t, r)
	if strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "which node") {
		t.Fatalf("--local: %q", r.stderr)
	}
	for _, flag := range []string{"--team", "--profile", "--node"} {
		h = newImportHub(t, true, "acme")
		h.wantNothing(t, h.run(t, false, "", h.archive, "--local", flag, "p"), "--local", flag)
	}
	// A relay has no local node.
	h = newImportHub(t, true)
	h.share(h.acme, "view", "create")
	r = runCLI(t, tempDir(t), "", "den", "import", h.archive, "--local", "--url", h.relay.URL(), "--token", h.session)
	h.wantNothing(t, r, "--local", "knoll serve")
}

func TestImportLinksNotReadable(t *testing.T) {
	h := newImportHub(t, false, "ops")
	h.linksDown = true
	h.wantLocal(t, h.run(t, false, "", h.archive))
}

// The running local hub, found through KNOLL_HOME, acts as --url does.
func TestImportThroughLocalHub(t *testing.T) {
	h := newImportHub(t, true, "acme", "ops")
	h.share(h.acme, "view", "create")
	h.wantTeam(t, h.runLocal(t, false, "", "", "--team", "acme"), h.acme, "n1")
	h = newImportHub(t, true, "acme", "ops")
	h.wantNothing(t, h.runLocal(t, false, "", "p", "--team", "ops"), "\n  KNOLL_PROFILE= knoll login --relay", "\n  Run the same import again, with a --profile that is in the team, and --team t-ops.")
}
