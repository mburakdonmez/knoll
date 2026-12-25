package main

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// create runs knoll den create --kind shell on the hub. tty: answers come from a terminal.
func (h *importHub) create(t *testing.T, tty bool, stdin string, args ...string) result {
	t.Helper()
	defer setTTY(tty, tty)()
	return runCLI(t, h.home, stdin, append([]string{"den", "create", "--url", h.url, "--kind", "shell"}, args...)...)
}

// createLocal is create without --url: the command finds the running local hub through KNOLL_HOME.
func (h *importHub) createLocal(t *testing.T, tty bool, stdin, profile string, args ...string) result {
	t.Helper()
	h.command(t, "den", "ls") // writes the token of the hub
	defer setTTY(tty, tty)()
	return runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), profile, stdin, append([]string{"den", "create", "--kind", "shell"}, args...)...)
}

// wantLocalDen checks that the last command made one den, on this machine without a team.
func (h *importHub) wantLocalDen(t *testing.T, r result) {
	t.Helper()
	if got := h.node.Creates(); r.err != nil || len(got) != 1 || len(h.relay.Creates()) != 0 {
		t.Fatalf("want one local den: %+v\nlocal %+v, relay %+v", r, got, h.relay.Creates())
	}
}

// wantTeamDen checks that the last command made one den, through the relay in team.
func (h *importHub) wantTeamDen(t *testing.T, r result, team, node string) {
	t.Helper()
	if got := h.relay.Creates(); r.err != nil || len(got) != 1 || got[0].Team != team || got[0].Node != node || len(h.node.Creates()) != 0 {
		t.Fatalf("want one den in team %s on %s: %+v\nrelay %+v, local %+v", team, node, r, got, h.node.Creates())
	}
}

// wantNoDen checks that den create failed with every text of want, in its own words, and made no den.
func (h *importHub) wantNoDen(t *testing.T, r result, want ...string) {
	t.Helper()
	if r.err == nil || len(h.node.Creates())+len(h.relay.Creates()) != 0 || r.stdout != "" {
		t.Fatalf("want an error and no den: %+v\nlocal %+v, relay %+v", r, h.node.Creates(), h.relay.Creates())
	}
	for _, w := range want {
		if !strings.Contains(r.err.Error(), w) {
			t.Errorf("error %q\nhas no %q", r.err, w)
		}
	}
	for _, no := range []string{"import", "sent no data"} {
		if strings.Contains(r.err.Error(), no) {
			t.Errorf("den create says %q: %v", no, r.err)
		}
	}
}

func quiet(t *testing.T, r result) {
	t.Helper()
	if strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "which node") {
		t.Errorf("a warning or a question: %q", r.stderr)
	}
}

func TestCreateAsksOnTerminal(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme", "ops")
		h.share(h.acme, "view", "create")
		return h
	}
	h := setup(t)
	r := h.create(t, true, "1\n")
	h.wantLocalDen(t, r)
	for _, w := range []string{
		"Create the den on which node?", "1) \"laptop\"  this machine", "local den in no team: team secrets cannot attach", `2) "laptop"  team "acme" (p) · this machine`,
		`3) "laptop"  team "ops" on relay.example.com · not usable now: sign in first`, "Node [1-3]: ",
	} {
		if !strings.Contains(r.stderr, w) {
			t.Errorf("question %q\nhas no %q", r.stderr, w)
		}
	}
	if strings.Contains(r.stderr, "warning:") {
		t.Errorf("a chosen local den needs no warning: %q", r.stderr)
	}
	h = setup(t)
	h.wantTeamDen(t, h.create(t, true, "2\n"), h.acme, "n1")
	h = setup(t)
	h.wantNoDen(t, h.create(t, true, "3\n"), `no signed-in profile is in team "ops" on relay.example.com, but this node is linked to it (not_found). Knoll made no den.`,
		"\n  knoll login --relay https://relay.example.com\n", "\nTo create the den in team \"ops\" on relay.example.com:\n  Run the same command again, with "+nodeRefWords)
	h.wantNoDen(t, h.create(t, true, "4\n"), "not a node number from 1 to 3")

	// The node of issue #14: a link from a pairing code, and no profile.
	h = newImportHub(t, false, "ops")
	h.wantNoDen(t, h.create(t, true, "2\n"), "\n  knoll login --relay https://relay.example.com\n", "\n  knoll den create --url "+h.url+" --team t-ops --kind shell")
}

// Without a terminal the den goes to the same node as before, with a warning before it. stdout does not change.
func TestCreateLinkedNoTerminalWarns(t *testing.T) {
	want := newImportHub(t, false).create(t, false, "", "--name", "new").stdout
	h := newImportHub(t, false, "ops", "qa")
	r := h.create(t, false, "", "--name", "new")
	h.wantLocalDen(t, r)
	if r.stdout != want || want == "" {
		t.Errorf("stdout %q, want %q", r.stdout, want)
	}
	for _, w := range []string{"warning: this makes a local den", "team secrets cannot attach", `team "ops" on relay.example.com (--team t-ops)`, "(--team t-qa)", "--local"} {
		if !strings.Contains(r.stderr, w) {
			t.Errorf("stderr %q has no %q", r.stderr, w)
		}
	}
	if strings.Index(r.stderr, "warning:") > strings.Index(r.stderr, "Creating den") {
		t.Errorf("the warning comes after the den: %q", r.stderr)
	}

	for _, tty := range []bool{true, false} { // --json never asks
		h = newImportHub(t, false, "ops")
		r = h.create(t, tty, "2\n", "--json")
		h.wantLocalDen(t, r)
		var b model.Den
		if err := json.Unmarshal([]byte(r.stdout), &b); err != nil || b.ID == "" || !strings.Contains(r.stderr, "warning:") {
			t.Errorf("--json, tty %v: %v %+v", tty, err, r)
		}
	}

	// A question that goes to a file is no question.
	h = newImportHub(t, false, "ops")
	defer setTTY(true, false)()
	r = runCLI(t, h.home, "2\n", "den", "create", "--url", h.url, "--kind", "shell")
	h.wantLocalDen(t, r)
	if !strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "which node") {
		t.Errorf("stderr is a file: %q", r.stderr)
	}
}

func TestCreateLocal(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.share(h.acme, "view", "create")
	r := h.create(t, true, "", "--local")
	h.wantLocalDen(t, r)
	quiet(t, r)
	h = newImportHub(t, true, "acme")
	h.share(h.acme, "view", "create")
	h.wantLocalDen(t, h.createLocal(t, false, "", "p", "--local")) // KNOLL_PROFILE has no effect
	for _, flag := range []string{"--team", "--profile", "--node"} {
		h = newImportHub(t, true, "acme")
		h.wantNoDen(t, h.create(t, false, "", "--local", flag, "p"), "--local", flag)
	}
	h.wantNoDen(t, runCLI(t, tempDir(t), "", "den", "create", "--local", "--url", h.relay.URL(), "--token", h.session), "--local needs a node on this machine")
}

func TestCreateTeam(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme", "beta", "ops")
		addNode(h.relay, h.acme, true, "view", "create")
		h.share(h.acme, "view", "create")
		h.share(h.beta, "view", "create")
		return h
	}
	// Several nodes of the team can create and nobody can answer: this machine through the team, as for den import.
	for _, args := range [][]string{{"--team", "acme"}, {"--team", "ACME", "--json"}} {
		h := setup(t)
		r := h.create(t, false, "", args...)
		h.wantTeamDen(t, r, h.acme, "n1")
		quiet(t, r)
	}
	h := setup(t)
	h.wantTeamDen(t, h.create(t, false, "", "--team", h.beta), h.beta, "n1")
	h = setup(t)
	h.wantTeamDen(t, h.create(t, false, "", "--team", "acme", "--node", "gpu"), h.acme, "g1")
	h = setup(t)
	r := h.create(t, true, "1\n", "--team", "acme")
	h.wantTeamDen(t, r, h.acme, "g1")
	if !strings.Contains(r.stderr, "which node") || !strings.Contains(r.stderr, `2) "laptop"  team "acme" (p) · this machine · `) || strings.Count(r.stderr, "this machine") != 1 {
		t.Errorf("node question: %q", r.stderr)
	}
	h = setup(t)
	h.wantNoDen(t, h.createLocal(t, false, "", "", "--team", "ops"), `no signed-in profile is in team "ops" on relay.example.com`, "knoll login --relay https://relay.example.com")
	h.wantNoDen(t, h.create(t, false, "", "--team", "nope"), `team "nope" is not known (not_found). Knoll made no den. See`)
}

// An explicit choice, and a node in no team: no question, no warning, and no request for teams to a relay.
func TestCreateStaysQuiet(t *testing.T) {
	teams := 0
	setup := func(t *testing.T, links ...string) *importHub {
		h := newImportHub(t, true, links...)
		teams = 0
		onTeams(h.relay, func(http.ResponseWriter, *http.Request) bool { teams++; return false })
		return h
	}
	for _, tty := range []bool{true, false} {
		h := setup(t)
		h.share(h.acme, "view") // only this machine can create
		r := h.create(t, tty, "", "--no-wait")
		h.wantLocalDen(t, r)
		quiet(t, r)

		h = setup(t, "acme", "ops")
		h.share(h.acme, "view", "create")
		r = h.create(t, tty, "", "--node", "n1", "--no-wait")
		h.wantLocalDen(t, r)
		quiet(t, r)

		for _, env := range []string{"", "p"} {
			h = setup(t, "acme", "ops")
			h.share(h.acme, "view", "create")
			args := []string{"--no-wait"}
			if env == "" {
				args = append(args, "--profile", "p")
			}
			r = h.createLocal(t, tty, "", env, args...)
			h.wantTeamDen(t, r, h.acme, "n1")
			quiet(t, r)
		}
		if teams != 0 {
			t.Errorf("tty %v: %d requests for teams", tty, teams)
		}
		// The links cannot be read: the den is made as before.
		h = setup(t, "ops")
		h.linksDown = true
		r = h.create(t, tty, "", "--no-wait")
		h.wantLocalDen(t, r)
		quiet(t, r)
	}
}

// The command to run again has the flags of the user, for each kind of value, and never a value of --env.
func TestCreateProposesTheSameCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	flags := []string{"--cpus", "1.5", "--image", "example.com/a:1", "--label", "a=b c", "--label", "d=$(id)", "--memory", "1g", "--name", "new",
		"--no-wait", "--rm", "--runtime", "docker", "--secret-env", "DB=db-password", "--secret-file", "tls:server.key"}
	h := newImportHub(t, false, "acme")
	h.share(h.acme, "view", "create")
	r := h.createLocal(t, true, "2\n", "", flags...)
	h.wantNoDen(t, r, "\nTo create the den in "+titled("acme", h.relay)+":\n  knoll den create ")
	_, line, _ := strings.Cut(r.err.Error(), "\n  knoll den create ")
	line, _, _ = strings.Cut(line, "\n")
	out, err := exec.Command("sh", "-c", `printf '%s\n' `+line).Output()
	args := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	want := slices.Concat([]string{"--team", h.acme}, flags[:4], []string{"--kind", "shell"}, flags[4:])
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("next create %q %v\nwant %q", args, err, want)
	}
	h.signIn(t, "p", h.relay, h.session)
	h.wantTeamDen(t, runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), "", "", append([]string{"den", "create"}, args...)...), h.acme, "n1")

	h = newImportHub(t, false, "ops")
	r = h.create(t, true, "2\n", "--name", "new", "-e", "TOKEN=hunter2", "--token", "s3cret")
	h.wantNoDen(t, r, "\n  Run the same command again, with --team t-ops.\nAdd your --token to the command.")
	if all := r.err.Error() + r.stderr; strings.Contains(all, "hunter2") || strings.Contains(all, "s3cret") || strings.Contains(all, "TOKEN") {
		t.Errorf("a secret value: %q", all)
	}
}
