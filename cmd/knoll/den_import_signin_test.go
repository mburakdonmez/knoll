package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

// The next commands keep the options of the caller, and a shell reads them back as they were.
func TestImportSignInCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	h := newImportHub(t, false, "ops")
	file := filepath.Join(filepath.Dir(h.archive), "my $(id) den.tar.zst")
	if err := os.Rename(h.archive, file); err != nil {
		t.Fatal(err)
	}
	r := h.run(t, true, "2\n", file, "--name", "dev-2", "--runtime", "builtin")
	h.wantNothing(t, r)
	_, line, _ := strings.Cut(r.err.Error(), "\n  knoll den import ")
	line, _, _ = strings.Cut(line, "\n")
	out, err := exec.Command("sh", "-c", `printf '%s\n' knoll den import `+line).Output()
	want := []string{"knoll", "den", "import", file, "--url", h.url, "--team", "t-ops", "--name", "dev-2", "--runtime", "builtin"}
	if err != nil || string(out) != strings.Join(want, "\n")+"\n" {
		t.Fatalf("next import %q %v\nwant %q", out, err, want)
	}
}

// The relay does not accept the node: a sign-in alone does not help.
func TestImportSignInOfflineLink(t *testing.T) {
	h := newImportHub(t, false, "ops")
	h.links[0].Connected = false
	r := h.run(t, true, "2\n", h.archive)
	h.wantNothing(t, r, `no signed-in profile is in team "ops" on relay.example.com`, "knoll login --relay", "This node is offline in that team now", "knoll link ls")
	if !strings.Contains(r.stderr, `2) "laptop"  team "ops" on relay.example.com · not usable now: sign in first, and this node is offline there`) {
		t.Fatalf("question: %q", r.stderr)
	}
}

func TestImportLinkNotConnected(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.relay.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", TeamID: h.acme, Allowed: []string{"view", "create"}})
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), titled("acme", h.relay), "is offline there")
}

func TestImportTeamNotUsable(t *testing.T) {
	h := newImportHub(t, false, "ops")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "OPS"), `no signed-in profile is in team "ops" on relay.example.com`,
		"knoll login --relay https://relay.example.com", "--team t-ops")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "nope"), `team "nope"`, "knoll link ls")

	h = newImportHub(t, true, "ops")
	h.share(h.acme, "view")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "nope"), `team "nope"`)
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), titled("acme", h.relay), "create permission")
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme", "--node", "n1-other"), `node "n1-other" not found`)
}

// A profile that gave no teams can be in the team of a slug or a name: outside the current profile only an id is clear.
func TestImportTeamWithSilentProfile(t *testing.T) {
	setup := func(t *testing.T) (h *importHub, a, b *apiclienttest.Hub, idA, idB string) {
		h = newImportHub(t, true)
		h.share(h.acme, "view", "create")
		a, idA = h.addRelay(t, "a", "gamma")
		b, idB = h.addRelay(t, "b", "gamma")
		h.links = []model.NodeLink{{ID: "l", RelayURL: a.URL(), TeamID: idA, TeamName: "gamma", NodeID: "n1", Connected: true}}
		return h, a, b, idA, idB
	}
	h, a, b, idA, idB := setup(t)
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "gamma"), "several teams", idA, idB)
	h.links = nil
	a.Server.Close()
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "gamma"), "not clear", "profile a", "did not answer", "\n  Run the same import again, with "+nodeRefWords+".")
	h.wantNothing(t, h.runLocal(t, false, "", "", "--team", "gamma"), "\n  knoll den import "+h.archive+" --team "+idB+" --profile b")
	if r := h.run(t, false, "", h.archive, "--team", idB); r.err != nil || len(b.Imports()) != 1 {
		t.Fatalf("the id is clear: %+v", r)
	}
	h, a, _, _, _ = setup(t)
	a.Server.Close()
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", "acme"), h.acme, "n1") // in the current profile

	// The current profile is silent: its team can have the slug.
	h, _, _, _, idB = setup(t)
	h.relay.Server.Close()
	h.links = nil
	h.others[0].Server.Close()
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "gamma"), "not clear", "profile p", nodeRefWords)
}

// A saved profile whose relay does not answer is not a missing profile.
func TestImportRelayDown(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "beta")
		h.share(h.beta, "view", "create")
		h.relay.Server.Close()
		return h
	}
	steps := []string{"profile p", "did not answer", "session", "knoll link ls", "knoll profile ls --check", "only if the session ended"}
	h := setup(t)
	r := h.run(t, true, "2\n", h.archive)
	h.wantNothing(t, r, append(steps, "it is not known if a profile is in "+titled("Beta Labs", h.relay), "\n  knoll login --relay "+h.relay.URL()+" --profile p\n", " --team "+h.beta)...)
	if !strings.Contains(r.stderr, "2) \"laptop\"  "+titled("Beta Labs", h.relay)+" · not usable now: the relay did not answer, or the session ended") {
		t.Fatalf("question: %q", r.stderr)
	}
	for _, team := range []string{h.beta, "beta labs", "beta"} { // beta is the slug: a link does not have it
		h = setup(t)
		r = h.run(t, false, "", h.archive, "--team", team)
		h.wantNothing(t, r, append(steps, "Beta Labs", "--team "+h.beta)...)
		for _, no := range []string{"no signed-in profile", "no link"} {
			if strings.Contains(r.err.Error(), no) {
				t.Fatalf("--team %s: a false %q: %v", team, no, r.err)
			}
		}
	}
	h = setup(t)
	h.wantNothing(t, h.runLocal(t, false, "", "p", "--team", h.beta), steps...)
}

// The message is about the selected profile, and names another one that can create in the team.
func TestImportSelectedProfileMayNotCreate(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.relay.AddUser("bob@example.com", "pw")
	h.relay.AddMember(h.acme, "bob@example.com", model.RoleMember)
	h.signIn(t, "q", h.relay, h.relay.Session("bob@example.com"))
	h.share(h.acme, "view", "create")
	h.relay.SetAllowed("bob@example.com", "n1", "view")
	h.wantNothing(t, h.runLocal(t, false, "", "q", "--team", "acme"), "profile q is in "+titled("acme", h.relay), "Profile p can", "--profile p")
}

// The relay did not list this machine in the team: nobody knows if a permission is missing.
func TestImportNodeNotListed(t *testing.T) {
	for name, setup := range map[string]func(h *importHub){
		"the list of nodes fails": func(h *importHub) {
			next := h.relay.Server.Config.Handler
			h.relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/nodes" {
					http.Error(w, "no", http.StatusServiceUnavailable)
					return
				}
				next.ServeHTTP(w, r)
			})
		},
		"only another node is in the list": func(h *importHub) { addNode(h.relay, h.acme, true, "view") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true, "acme")
			setup(h)
			script := h.run(t, false, "", h.archive, "--team", "acme")
			tty := h.run(t, true, "2\n", h.archive)
			for _, r := range []result{script, tty} {
				h.wantNothing(t, r, "did not list this node in "+titled("acme", h.relay)+" for profile p", "Try again", "knoll link ls", "team manager")
				if strings.Contains(r.err.Error(), "may not create") {
					t.Fatalf("a false reason: %v", r.err)
				}
			}
			if !strings.Contains(tty.stderr, "2) \"laptop\"  "+titled("acme", h.relay)+" · not usable now: the relay did not list this node") {
				t.Fatalf("question: %q", tty.stderr)
			}
		})
	}
}

// With a selected profile, the steps are not about another profile that is silent.
func TestImportStepsOfSelectedProfile(t *testing.T) {
	h := newImportHub(t, true)
	far, _ := h.addRelay(t, "q", "gamma")
	far.Server.Close()
	r := h.runLocal(t, false, "", "p", "--team", "typo")
	h.wantNothing(t, r, `team "typo" is not known`)
	if strings.Contains(r.err.Error(), "profile q") {
		t.Fatalf("steps for a profile that the import does not use: %v", r.err)
	}
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "typo"), `team "typo" is not known`, "profile q did not answer")
}

// --team never gives a local den, also when the hub does not say what it is.
func TestImportTeamMeDown(t *testing.T) {
	for _, team := range []string{"nope", "acme"} {
		h := newImportHub(t, true, "acme")
		h.share(h.acme, "view", "create")
		h.meDown = true
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", team), "check the hub at --url")
	}
	h := newImportHub(t, false)
	h.meDown = true
	h.wantLocal(t, h.run(t, false, "", h.archive))
}

// The steps are for the profiles that can be in the team, and the import line has the options of the caller.
func TestImportSilentProfileSteps(t *testing.T) {
	for name, silence := range map[string]func(t *testing.T, h *importHub){
		"relay down":    func(_ *testing.T, h *importHub) { h.relay.Server.Close() },
		"session ended": func(t *testing.T, h *importHub) { h.signIn(t, "p", h.relay, "ended") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true, "beta")
			far, _ := h.addRelay(t, "q", "gamma")
			far.Server.Close()
			silence(t, h)
			opts := []string{"--name", "dev-2", "--runtime", "builtin"}
			h.wantNothing(t, h.runLocal(t, false, "", "", append([]string{"--team", h.beta}, opts...)...),
				"\n  knoll den import "+h.archive+" --team "+h.beta+" --profile p --name dev-2 --runtime builtin")
			for _, r := range []result{
				h.run(t, true, "2\n", append([]string{h.archive}, opts...)...),
				h.run(t, false, "", append([]string{h.archive, "--team", h.beta}, opts...)...),
			} {
				h.wantNothing(t, r, "it is not known if a profile is in "+titled("Beta Labs", h.relay), "\n  knoll login --relay "+h.relay.URL()+" --profile p\n",
					"\n  Run the same import again, with "+nodeRefWords+": sign in")
				if strings.Contains(r.err.Error(), "profile q") || strings.Contains(r.err.Error(), "no signed-in profile") {
					t.Fatalf("a false text: %v", r.err)
				}
			}
		})
	}
}

// "No signed-in profile is in the team" needs an answer of each profile.
func TestImportNotKnownIfInTeam(t *testing.T) {
	wantUnknown := func(t *testing.T, h *importHub, r result, want ...string) {
		t.Helper()
		h.wantNothing(t, r, append(want, "not known if ")...)
		if strings.Contains(r.err.Error(), "no signed-in profile") {
			t.Fatalf("a false text: %v", r.err)
		}
	}
	t.Run("the link has another URL of the relay", func(t *testing.T) {
		h := newImportHub(t, true, "acme")
		h.links[0].RelayURL = strings.Replace(h.relay.URL(), "127.0.0.1", "localhost", 1)
		h.relay.Server.Close()
		wantUnknown(t, h, h.run(t, false, "", h.archive, "--team", h.acme), "\n  knoll login --relay "+h.links[0].RelayURL+"\n", "profile p is in the team")
	})
	t.Run("a profile that is not selected", func(t *testing.T) {
		h := newImportHub(t, true)
		far, id := h.addRelay(t, "q", "gamma")
		h.links = []model.NodeLink{{ID: "l", RelayURL: far.URL(), TeamID: id, TeamName: "gamma", NodeID: "n1", Connected: true}}
		far.Server.Close()
		for _, team := range []string{"gamma", id} {
			wantUnknown(t, h, h.runLocal(t, false, "", "p", "--team", team), "a profile is in "+titled("gamma", far), "profile q did not answer", " --profile q\n", " --team "+id)
		}
	})
	t.Run("the selected profile", func(t *testing.T) {
		h := newImportHub(t, true)
		h.addRelay(t, "q", "gamma")
		h.relay.Server.Close()
		h.wantNothing(t, h.runLocal(t, false, "", "p", "--team", "gamma"), "not known if profile p is in "+titled("gamma", h.others[0]), "profile p did not answer", "Use --profile q")
	})
	t.Run("several teams", func(t *testing.T) {
		h := newImportHub(t, true, "acme", "ops")
		h.links[1].TeamName = "acme"
		h.relay.Server.Close()
		wantUnknown(t, h, h.run(t, false, "", h.archive, "--team", "acme"), "several teams", h.acme, "t-ops", "a profile is in it", "profile p did not answer")
		h = newImportHub(t, true, "ops", "qa") // no profile is on their relay
		h.links[0].TeamName, h.links[1].TeamName = "acme-2", "acme-2"
		h.relay.Server.Close()
		wantUnknown(t, h, h.run(t, false, "", h.archive, "--team", "acme-2"), "several teams", "a profile is in it", "profile p did not answer", "profile p is in one of these teams")
	})
}

// A profile that lists a node of a team is in the team, also when its list of teams fails.
func TestImportTeamListFails(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme")
		h.share(h.acme, "view", "create")
		next := h.relay.Server.Config.Handler
		h.relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/teams" {
				http.Error(w, "no", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
		return h
	}
	h := setup(t)
	r := h.run(t, true, "2\n", h.archive)
	h.wantTeam(t, r, h.acme, "n1")
	if strings.Contains(r.stderr, "3)") {
		t.Fatalf("the team is in the question two times: %q", r.stderr)
	}
	for _, id := range []bool{true, false} {
		h = setup(t)
		team := "acme"
		if id {
			team = h.acme
		}
		h.wantTeam(t, h.run(t, false, "", h.archive, "--team", team), h.acme, "n1")
	}
}

// A silent profile on another relay does not hide the sign-in on the relay of the team.
func TestImportSignInWithSilentProfileElsewhere(t *testing.T) {
	for name, silence := range map[string]func(t *testing.T, h *importHub){
		"relay down":    func(_ *testing.T, h *importHub) { h.relay.Server.Close() },
		"session ended": func(t *testing.T, h *importHub) { h.signIn(t, "p", h.relay, "ended") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true, "ops")
			silence(t, h)
			tty := h.run(t, true, "2\n", h.archive)
			for _, r := range []result{tty, h.run(t, false, "", h.archive, "--team", "t-ops"), h.run(t, false, "", h.archive, "--team", "ops")} {
				h.wantNothing(t, r, "sign in first", `team "ops" on relay.example.com`, "The relay of profile p did not answer", "not known if profile p is in the team",
					"\n  knoll login --relay https://relay.example.com\n", "\n  Run the same import again, with "+nodeRefWords+": sign in")
				for _, no := range []string{h.relay.URL(), "--profile p", "no signed-in profile"} {
					if strings.Contains(r.err.Error(), no) {
						t.Fatalf("a false %q: %v", no, r.err)
					}
				}
			}
			if !strings.Contains(tty.stderr, `team "ops" on relay.example.com · not usable now: sign in first`) {
				t.Fatalf("question: %q", tty.stderr)
			}
		})
	}
}

// onTeams runs f when the relay gets a request for its teams. The relay answers when f returns false.
func onTeams(relay *apiclienttest.Hub, f func(w http.ResponseWriter, r *http.Request) bool) {
	next := relay.Server.Config.Handler
	relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/teams" || !f(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

// A relay that answers with an error did answer: show its error, and no sign-in.
func TestImportRelayRefusesTeams(t *testing.T) {
	h := newImportHub(t, true, "beta")
	onTeams(h.relay, func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"email_unverified","message":"confirm your email address\u001b[2K first"}}`))
		return true
	})
	tty := h.run(t, true, "2\n", h.archive)
	for _, r := range []result{tty, h.run(t, false, "", h.archive, "--team", h.beta)} {
		h.wantNothing(t, r, "profile p", `confirm your email address\x1b[2K first`, "\n  knoll den import "+h.archive+" --url "+h.url+" --team "+h.beta)
		for _, no := range []string{"did not answer", "session", "knoll login"} {
			if strings.Contains(r.err.Error(), no) {
				t.Fatalf("a false %q: %v", no, r.err)
			}
		}
	}
	if !strings.Contains(tty.stderr, titled("Beta Labs", h.relay)+" · not usable now: the relay refused the team list\n") {
		t.Fatalf("question: %q", tty.stderr)
	}
}

// A link can hold a user name and a password: the sign-in line does not show them.
func TestImportSignInHidesUser(t *testing.T) {
	for url, want := range map[string]string{
		"https://ann:hunter2@relay.example.com":     "\n  knoll login --relay https://relay.example.com\n",
		"https://ann:hunter2@relay.example.com:bad": "Sign in to the relay of the team",
	} {
		h := newImportHub(t, false, "ops")
		h.links[0].RelayURL = url
		r := h.run(t, false, "", h.archive, "--team", "t-ops")
		h.wantNothing(t, r, want)
		if strings.Contains(r.err.Error(), "hunter2") || strings.Contains(r.err.Error(), "ann:") {
			t.Fatalf("the password of the relay URL: %v", r.err)
		}
	}
}
