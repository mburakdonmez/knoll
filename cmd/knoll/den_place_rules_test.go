package main

import (
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

const lanRelay = "http://relay.example.com" // plain HTTP, not loopback: a hub without --insecure-relay does not use it

// checkText checks a text for what it must have and must not have.
func checkText(t *testing.T, text string, want, not []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("%q\nhas no %q", text, w)
		}
	}
	for _, n := range not {
		if strings.Contains(text, n) {
			t.Errorf("%q\nhas %q", text, n)
		}
	}
}

// The hub does not use a profile with plain HTTP: the relay did answer, and a new sign-in does not help.
func TestPlainHTTPRelay(t *testing.T) {
	const serve = "--insecure-relay or KNOLL_INSECURE_RELAY=1"
	setups := map[string]func(t *testing.T) *importHub{
		"relay host": func(t *testing.T) *importHub {
			h := newRelayHost(t, false)
			h.hostURL = lanRelay
			return h
		},
		"linked node": func(t *testing.T) *importHub {
			h := newImportHub(t, false, "acme")
			h.links[0].RelayURL = lanRelay
			return h
		},
	}
	for name, setup := range setups {
		t.Run(name, func(t *testing.T) {
			both(t, func(t *testing.T, name string, run func(*importHub, bool, string, ...string) result) {
				h := setup(t)
				r := run(h, false, "", "--team", h.acme)
				if r.err == nil {
					t.Fatalf("no profile: %+v", r)
				}
				checkText(t, r.err.Error(), []string{"\n  knoll login --relay " + lanRelay + " --insecure-relay\n", "`knoll serve`", serve}, nil)

				h.signInAt(t, "p", lanRelay, h.session)
				script, tty := run(h, false, "", "--team", h.acme), run(h, true, "2\n")
				for _, r := range []result{script, tty} {
					if local, team := h.newDens(); r.err == nil || local+team != 0 {
						t.Fatalf("want an error and no den: %+v", r)
					}
					checkText(t, r.err.Error()+r.stderr, []string{"does not use profile p", "plain HTTP", serve, "knoll den " + name + " "},
						[]string{"did not answer", "session", "knoll login"})
				}
			})
		})
	}
}

// A profile shows a node with the ids of the host team, but the hub has no proof that it is this node.
func TestRelayHostWithoutProof(t *testing.T) {
	untrue := []string{"no signed-in profile", "sign in first", "did not list"}
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		setup := func(t *testing.T, sameURL bool, actions ...string) *importHub {
			h := newImportHub(t, true)
			h.host, h.noProof = h.acme, true
			if !sameURL {
				h.hostURL = strings.Replace(h.relay.URL(), "127.0.0.1", "localhost", 1)
			}
			h.share(h.acme, actions...)
			return h
		}
		h := setup(t, false, "view", "create")
		r := run(h, true, "3\n")
		if local, team := h.newDens(); r.err == nil || local+team != 0 {
			t.Fatalf("want an error and no den: %+v", r)
		}
		checkText(t, r.err.Error()+r.stderr, []string{`2) "laptop"  team "acme" (p) · `, `3) "laptop"  team "acme" on localhost`, "profile p", "no proof",
			"--node p:" + h.acme + ":n1"}, append(untrue, "create permission"))
		for _, sameURL := range []bool{true, false} {
			h = setup(t, sameURL, "view")
			r = run(h, true, "2\n")
			if r.err == nil {
				t.Fatalf("a viewer made a den: %+v", r)
			}
			checkText(t, r.err.Error()+r.stderr, []string{"profile p", "no proof", "create permission"}, untrue)
		}
		h = setup(t, false, "view", "create")
		must(t, run(h, false, "", "--team", h.acme)) // the team of the profile, as before
	})
}

// `knoll link ls` does not list the relay of a relay host: only a user of a link looks there when a session ended.
func TestRelayHostSessionEnded(t *testing.T) {
	const profiles, links = "Check the relay with `knoll profile ls --check`. Sign in again", "Check the relay with `knoll link ls` or `knoll profile ls --check`. Sign in again"
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		text := func(h *importHub, team string) string {
			t.Helper()
			r := run(h, false, "", "--team", team)
			if local, inTeam := h.newDens(); r.err == nil || local+inTeam != 0 {
				t.Fatalf("want an error and no den: %+v", r)
			}
			return r.err.Error()
		}
		h := newRelayHost(t, false)
		h.signIn(t, "p", h.relay, "ended")
		checkText(t, text(h, h.acme), []string{profiles}, []string{"knoll link ls"})
		h.links = []model.NodeLink{{ID: "l-ops", RelayURL: "https://relay.example.com", TeamID: "t-ops", TeamName: "ops", NodeID: "n1", Connected: true}}
		checkText(t, text(h, h.acme), []string{profiles}, []string{"knoll link ls"})

		h = newImportHub(t, false, "acme")
		h.host, h.hostURL = "0123456789abcdef", "http://127.0.0.1:1"
		h.signIn(t, "p", h.relay, "ended")
		checkText(t, text(h, h.acme), []string{links}, nil)
	})
}

// Without the links, --team can mean another team than the user knows of: no den.
func TestTeamNeedsTheLinks(t *testing.T) {
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		h := newImportHub(t, true, "gamma")
		far, _ := h.addRelay(t, "q", "gamma")
		h.linksDown = true
		r := run(h, false, "", "--team", "gamma")
		local, team := h.newDens()
		if r.err == nil || local+team+len(far.Creates())+len(far.Imports()) != 0 {
			t.Fatalf("want an error and no den: %+v", r)
		}
		checkText(t, r.err.Error(), []string{"links of this node", "(internal"}, nil)
	})
}

// den create names the place on stderr, as den import does.
func TestCreateNamesThePlace(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true)
		h.share(h.acme, "view", "create")
		return h
	}
	for _, args := range [][]string{{"--team", "acme"}, {"--team", "acme", "--no-wait"}} {
		h := setup(t)
		checkText(t, must(t, h.create(t, false, "", args...)).stderr, []string{` on node "laptop" of ` + titled("acme", h.relay) + "..."}, nil)
	}
	h := setup(t)
	if r := must(t, h.create(t, false, "", "--team", "acme", "--json")); r.stderr != "" {
		t.Errorf("--json: %q", r.stderr)
	}
	h = setup(t)
	checkText(t, must(t, h.create(t, false, "", "--local")).stderr, []string{` on node "laptop"...` + "\n"}, []string{"team"})
	h = setup(t)
	if r := must(t, h.create(t, false, "", "--local", "--no-wait")); r.stderr != "" {
		t.Errorf("--local --no-wait: %q", r.stderr)
	}
}

// An id that the current profile shows needs no answer of another relay.
func TestTeamIDStopsEarly(t *testing.T) {
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		h := newImportHub(t, true, "acme")
		addNode(h.relay, h.acme, true, "view", "create")
		h.share(h.acme, "view", "create")
		far, _ := h.addRelay(t, "q", "gamma")
		h.useProfile(t, "p")
		var asked atomic.Int32
		onTeams(far, func(http.ResponseWriter, *http.Request) bool { asked.Add(1); return false })
		r := must(t, run(h, false, "", "--team", h.acme))
		checkText(t, r.stderr, []string{`node "laptop" of ` + titled("acme", h.relay)}, nil) // the link still selects this machine
		if n := asked.Load(); n != 0 {
			t.Errorf("%d requests to the other relay", n)
		}
	})
}

// The hub asks each relay for the nodes and for the profiles: both at the same time, for --team and for the question.
func TestNodesAndProfilesTogether(t *testing.T) {
	for name, c := range map[string]struct {
		tty  bool
		args []string
	}{"--team": {false, []string{"--team", "acme"}}, "question": {true, nil}} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true, "acme")
			h.share(h.acme, "view", "create")
			var calls atomic.Int32
			var alone atomic.Bool
			together := make(chan struct{})
			next := h.relay.Server.Config.Handler
			h.relay.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/me" {
					if calls.Add(1) == 2 {
						close(together)
					}
					select {
					case <-together:
					case <-time.After(5 * time.Second):
						alone.Store(true)
					}
				}
				next.ServeHTTP(w, r)
			})
			must(t, h.create(t, c.tty, "1\n", c.args...))
			if alone.Load() {
				t.Error("one list had to end before the other one started")
			}
		})
	}
}

// The errors of --team have the code of the API, and it is in no line to copy.
func TestTeamErrorCodes(t *testing.T) {
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		for name, c := range map[string]struct {
			setup func(t *testing.T) (*importHub, []string)
			code  string
		}{
			"unknown": {func(t *testing.T) (*importHub, []string) { return newImportHub(t, true), []string{"--team", "nope"} }, model.ErrNotFound},
			"no profile": {func(t *testing.T) (*importHub, []string) {
				return newImportHub(t, false, "ops"), []string{"--team", "ops"}
			}, model.ErrNotFound},
			"no permission": {func(t *testing.T) (*importHub, []string) {
				h := newImportHub(t, true, "acme")
				h.share(h.acme, "view")
				return h, []string{"--team", "acme"}
			}, model.ErrNotFound},
			"several": {func(t *testing.T) (*importHub, []string) {
				h := newImportHub(t, true)
				renameTeam(t, h.relay, h.beta, "acme")
				return h, []string{"--team", "acme"}
			}, model.ErrBadRequest},
			"another profile": {func(t *testing.T) (*importHub, []string) {
				h := newImportHub(t, true)
				h.addRelay(t, "q", "gamma")
				return h, []string{"--profile", "p", "--team", "gamma"}
			}, model.ErrBadRequest},
			"not clear": {func(t *testing.T) (*importHub, []string) {
				h := newImportHub(t, true, "ops")
				far, id := h.addRelay(t, "q", "acme-corp")
				renameTeam(t, far, id, "Other")
				return h, []string{"--team", "acme-corp"}
			}, model.ErrConflict},
		} {
			h, args := c.setup(t)
			r := run(h, false, "", args...)
			if r.err == nil || apiclient.ErrorCode(r.err) != c.code || strings.Count(r.err.Error(), "("+c.code+")") != 1 {
				t.Errorf("%s: want the code %s: %v", name, c.code, r.err)
				continue
			}
			for line := range strings.Lines(r.err.Error()) {
				if strings.HasPrefix(line, "  knoll ") && strings.Contains(line, "("+c.code+")") {
					t.Errorf("%s: the code is in a command: %q", name, line)
				}
			}
		}
	})
}

// A team name cannot copy the words of a local den, and the texts list at most five teams.
func TestTeamNamesInTexts(t *testing.T) {
	both(t, func(t *testing.T, _ string, run func(*importHub, bool, string, ...string) result) {
		h := newImportHub(t, true, "acme")
		renameTeam(t, h.relay, h.acme, "none · local den in no team")
		h.share(h.acme, "view", "create")
		checkText(t, must(t, run(h, true, "2\n")).stderr, []string{`2) "laptop"  team "none · local den in no team" (p)`}, nil)

		many := []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"}
		h = newImportHub(t, false, many...)
		r := must(t, run(h, false, ""))
		checkText(t, r.stderr, []string{`team "t5"`, "and 2 more", "knoll link ls"}, []string{`team "t6"`})
		// The team of the relay host is in no list of links, so it is always in the text.
		h = newImportHub(t, false, many...)
		h.host = h.acme
		checkText(t, must(t, run(h, false, "")).stderr, []string{titled("acme", h.relay), "and 3 more"}, nil)

		h = newRelayHost(t, false)
		r = run(h, false, "", "--team", "nope")
		if r.err == nil {
			t.Fatalf("a den in no team: %+v", r)
		}
		checkText(t, r.err.Error(), []string{titled("acme", h.relay)}, []string{"Linked teams"})
	})
}

// The sign-in has the saved URL: a decoded one can be another URL, and can have shell code.
func TestSignInKeepsTheURL(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the line has a placeholder")
	}
	h := newImportHub(t, false, "ops")
	h.links[0].RelayURL = "https://relay.example.com/%24%28id%29%20a"
	r := h.create(t, false, "", "--team", "t-ops")
	h.wantNoDen(t, r, "\n  knoll login --relay 'https://relay.example.com/%24%28id%29%20a'\n")
}
