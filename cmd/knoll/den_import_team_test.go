package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestImportTeam(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme", "beta")
		h.relay.AddNode(model.NodeSummary{ID: "g1", Name: "gpu", Online: true, TeamID: h.acme, Allowed: []string{"view", "create"}})
		h.share(h.acme, "view", "create")
		h.share(h.beta, "view", "create")
		return h
	}
	// A script: several nodes of the team can create, this machine wins. --url gives the same result as the local hub.
	for _, team := range []string{"acme", "ACME"} {
		h := setup(t)
		r := h.run(t, false, "", h.archive, "--team", team)
		h.wantTeam(t, r, h.acme, "n1")
		if strings.Contains(r.stderr, "warning:") {
			t.Fatalf("--team: %q", r.stderr)
		}
	}
	h := setup(t)
	h.wantTeam(t, h.run(t, false, archiveBody, "-", "--team", h.beta, "--json"), h.beta, "n1")
	h = setup(t)
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", "beta"), h.beta, "n1") // the slug of Beta Labs
	h = setup(t)
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", "acme", "--node", "gpu"), h.acme, "g1")

	// On a terminal the node question stays.
	h = setup(t)
	r := h.run(t, true, "1\n", h.archive, "--team", "acme")
	h.wantTeam(t, r, h.acme, "g1")
	if !strings.Contains(r.stderr, "Create the den on which node?") || !strings.Contains(r.stderr, `2) "laptop"  team "acme" (p) · this machine · `) || strings.Count(r.stderr, "this machine") != 1 {
		t.Fatalf("node question: %q", r.stderr)
	}
}

// Two profiles in one team show this machine two times: it is still one node.
func TestImportTeamThroughTwoProfiles(t *testing.T) {
	h := newImportHub(t, true, "acme")
	h.signIn(t, "q", h.relay, h.session)
	h.share(h.acme, "view", "create")
	h.wantTeam(t, h.run(t, false, "", h.archive, "--team", "acme"), h.acme, "n1")
}

// A profile is an explicit target of the local hub.
func TestImportProfile(t *testing.T) {
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true, "acme", "ops")
		h.share(h.acme, "view", "create")
		return h
	}
	h := setup(t)
	r := h.runLocal(t, true, "", "", "--profile", "p")
	h.wantTeam(t, r, h.acme, "n1")
	if strings.Contains(r.stderr, "which node") || !strings.Contains(r.stderr, `into node "laptop" of `+titled("acme", h.relay)+"...") {
		t.Fatalf("--profile: %q", r.stderr)
	}
	h = setup(t)
	h.wantTeam(t, h.runLocal(t, true, "", "p"), h.acme, "n1")
	h = setup(t)
	h.wantLocal(t, h.runLocal(t, true, "", "p", "--local"))
}

// With --url a profile has no effect: the hub has its own profiles.
func TestImportURLIgnoresProfile(t *testing.T) {
	for _, args := range [][]string{nil, {"--profile", "other"}} {
		h := newImportHub(t, true)
		r := runCLIEnv(t, h.home, "127.0.0.1:1", "other", "", append([]string{"den", "import", "--url", h.url, h.archive}, args...)...)
		h.wantLocal(t, r)
	}
}

func TestImportNodeIsExplicit(t *testing.T) {
	h := newImportHub(t, false, "ops")
	r := h.run(t, true, "", h.archive, "--node", "laptop")
	h.wantLocal(t, r)
	if strings.Contains(r.stderr, "warning:") || strings.Contains(r.stderr, "which node") {
		t.Fatalf("--node: %q", r.stderr)
	}
}

// --team finds the team before it looks at the nodes. A team that is not usable is an error, never another team.
func TestImportTeamIsTheNamedTeam(t *testing.T) {
	// The second team has this name, and a node with the id of this machine.
	setup := func(t *testing.T, gpuOnline bool, name func(h *importHub) string) *importHub {
		h := newImportHub(t, true)
		renameTeam(t, h.relay, h.beta, name(h))
		addNode(h.relay, h.acme, gpuOnline, "view", "create")
		h.share(h.beta, "view", "create")
		return h
	}
	t.Run("the slug of one team is the name of another", func(t *testing.T) {
		for _, tty := range []bool{true, false} {
			for _, online := range []bool{true, false} {
				h := setup(t, online, func(*importHub) string { return "acme" })
				h.wantNothing(t, h.run(t, tty, "1\n", h.archive, "--team", "acme"), "several teams", h.acme, h.beta)
			}
		}
	})
	t.Run("the id of a team wins over a name", func(t *testing.T) {
		name := func(h *importHub) string { return h.acme }
		h := setup(t, true, name)
		r := h.run(t, false, "", h.archive, "--team", h.acme)
		h.wantTeam(t, r, h.acme, "g1")
		if !strings.Contains(r.stderr, `into node "gpu" of `+titled("acme", h.relay)+"...") {
			t.Fatalf("the line has no team: %q", r.stderr)
		}
		for _, tty := range []bool{true, false} {
			h := setup(t, false, name)
			h.wantNothing(t, h.run(t, tty, "1\n", h.archive, "--team", h.acme), "no node of "+titled("acme", h.relay))
		}
	})
	t.Run("two teams of one name", func(t *testing.T) {
		h := setup(t, true, func(*importHub) string { return "ACME" })
		h.signIn(t, "p2", h.relay, h.session)
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "Acme"), "several teams", h.acme, h.beta, host(h.relay), "profile p, p2")
	})
}

// Two relays have the team that --team can mean. The archive goes only to a team that the rules make clear.
func TestImportTeamOnTwoRelays(t *testing.T) {
	// p is the current profile. Its team Beta Labs gets the name lab.
	setup := func(t *testing.T) *importHub {
		h := newImportHub(t, true)
		renameTeam(t, h.relay, h.beta, "lab")
		h.share(h.beta, "view", "create")
		h.share(h.acme, "view", "create")
		return h
	}
	wantFar := func(t *testing.T, h *importHub, r result) {
		t.Helper()
		relay := h.others[0]
		if r.err != nil || h.sentElsewhere() != 1 || len(h.relay.Imports()) != 0 || !strings.Contains(r.stderr, " on "+host(relay)+"...") {
			t.Fatalf("want one den on the other relay: %+v", r)
		}
	}
	t.Run("a slug elsewhere is the name in the current profile", func(t *testing.T) {
		for _, name := range []string{"lab", "Far Co"} {
			h := setup(t)
			far, id := h.addRelay(t, "q", "lab")
			renameTeam(t, far, id, name)
			h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "lab"), "several teams", h.beta, id)
			h.wantTeam(t, h.runLocal(t, false, "", "", "--profile", "p", "--team", "lab"), h.beta, "n1")
		}
	})
	t.Run("an id elsewhere is the slug in the current profile", func(t *testing.T) {
		h := setup(t)
		far, id := h.addRelay(t, "q", "evil")
		far.SetTeamID(id, "acme")
		far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: "acme", Allowed: []string{"view", "create"}})
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), "several teams", h.acme, titled("evil", far))
		h.wantNothing(t, h.runLocal(t, false, "", "", "--team", "acme"), "several teams", h.acme, titled("evil", far))
		h.wantTeam(t, h.runLocal(t, false, "", "p", "--team", "acme"), h.acme, "n1") // a selected profile is clear
	})
	t.Run("a team that is offline still counts", func(t *testing.T) {
		h := newImportHub(t, true, "acme")
		h.addRelay(t, "q", "acme")
		h.relay.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", TeamID: h.acme, Allowed: []string{"view", "create"}})
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), "several teams", h.acme)
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.acme), titled("acme", h.relay), "is offline there")
	})
	t.Run("only elsewhere", func(t *testing.T) {
		h := setup(t)
		h.addRelay(t, "q", "gamma")
		wantFar(t, h, h.run(t, false, "", h.archive, "--team", "gamma"))
		h = setup(t)
		_, id := h.addRelay(t, "q", "gamma")
		wantFar(t, h, h.runLocal(t, false, "", "q", "--team", id))
	})
	t.Run("a selected profile looks only at its teams", func(t *testing.T) {
		h := setup(t)
		far, id := h.addRelay(t, "q", "gamma")
		for _, team := range []string{"gamma", id} {
			h.wantNothing(t, h.runLocal(t, false, "", "p", "--team", team), "profile p is not in "+titled("gamma", far)+". Use --profile q")
		}
		h.links = []model.NodeLink{{ID: "l", RelayURL: far.URL(), TeamID: id, TeamName: "gamma", NodeID: "n1", Connected: true}}
		for _, team := range []string{"gamma", id} {
			h.wantNothing(t, h.runLocal(t, false, "", "p", "--team", team), "profile p is not in "+titled("gamma", far)+". Use --profile q")
		}
	})
}

// The link and the profile can have different URLs of one relay: it is still one team.
func TestImportOneRelayTwoURLs(t *testing.T) {
	for _, oldLink := range []string{"", "first", "last"} { // a link at the URL of the profile, which a pairing code replaced
		setup := func(t *testing.T, actions ...string) *importHub {
			h := newImportHub(t, true, "acme")
			old := h.links[0]
			old.ID, old.Connected = "l-old", false
			h.links[0].RelayURL = strings.Replace(h.relay.URL(), "127.0.0.1", "localhost", 1)
			switch oldLink {
			case "first":
				h.links = append([]model.NodeLink{old}, h.links...)
			case "last":
				h.links = append(h.links, old)
			}
			h.share(h.acme, actions...)
			return h
		}
		h := setup(t, "view", "create")
		r := h.run(t, true, "2\n", h.archive)
		h.wantTeam(t, r, h.acme, "n1")
		if strings.Count(r.stderr, `team "acme" (p)`) != 1 || strings.Contains(r.stderr, `laptop"  team "acme" on`) || strings.Contains(r.stderr, "not usable now") {
			t.Fatalf("old link %q: question: %q", oldLink, r.stderr)
		}
		for _, slug := range []bool{true, false} {
			for _, args := range [][]string{nil, {"--profile", "p"}} {
				h = setup(t, "view", "create")
				addNode(h.relay, h.acme, true, "view", "create")
				h.addRelay(t, "r", "gamma")
				h.useProfile(t, "r")
				team := h.acme
				if slug {
					team = "acme"
				}
				h.wantTeam(t, h.runLocal(t, false, "", "", append([]string{"--team", team}, args...)...), h.acme, "n1")
			}
		}
		h = setup(t, "view")
		h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.acme), "it may not create dens on this node there")
	}
}

// A node with the id of this machine is this machine only when this node has a link to that team.
func TestImportThisMachineNeedsItsLink(t *testing.T) {
	for name, change := range map[string]func(h *importHub){
		"no link":       func(h *importHub) { h.links = nil },
		"other node id": func(h *importHub) { h.links[0].NodeID = "n7" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newImportHub(t, true, "acme")
			change(h)
			addNode(h.relay, h.acme, true, "view", "create")
			h.share(h.acme, "view", "create")
			h.wantNothing(t, h.run(t, false, "", h.archive, "--team", h.acme), "several nodes can create dens")
		})
	}
}

// A link has no slug: list the linked teams, and do not say that there is no link.
func TestImportSlugOfLinkedTeam(t *testing.T) {
	h := newImportHub(t, false, "beta", "ops")
	r := h.run(t, false, "", h.archive, "--team", "beta")
	h.wantNothing(t, r, `team "beta" is not known`, titled("Beta Labs", h.relay)+" (--team "+h.beta+")", `team "ops" on relay.example.com (--team t-ops)`)
	if strings.Contains(r.err.Error(), "no link") {
		t.Fatalf("a false text: %v", r.err)
	}
}

// A team gets the name that this node uses for its linked team: --team with that name is not clear, wherever the teams are.
func TestImportTeamOfOneName(t *testing.T) {
	for name, c := range map[string]struct{ slug, own, linked string }{
		"two names":       {slug: "gamma", own: "Gamma", linked: "gamma"},
		"a slug, a name":  {slug: "far-co", own: "acme", linked: "acme"},
		"a name, a slug ": {slug: "gamma", own: "GAMMA", linked: "Far Co"},
	} {
		t.Run(name, func(t *testing.T) {
			// p is the current profile, in acme with the node gpu. This machine is linked to a team of q.
			setup := func(t *testing.T, online bool) (h *importHub, far *apiclienttest.Hub, id string) {
				h = newImportHub(t, true)
				addNode(h.relay, h.acme, true, "view", "create")
				renameTeam(t, h.relay, h.acme, c.own)
				far, id = h.addRelay(t, "q", c.slug)
				renameTeam(t, far, id, c.linked)
				far.AddNode(model.NodeSummary{ID: "n1", Name: "laptop", Online: online, TeamID: id, Allowed: []string{"view", "create"}})
				h.links = []model.NodeLink{{ID: "l", RelayURL: far.URL(), TeamID: id, TeamName: c.linked, NodeID: "n1", Connected: online}}
				return h, far, id
			}
			for _, tty := range []bool{true, false} {
				for _, online := range []bool{true, false} {
					h, far, id := setup(t, online)
					h.wantNothing(t, h.run(t, tty, "1\n", h.archive, "--team", c.own), "several teams", "Use "+nodeRefWords,
						titled(c.own, h.relay)+": id "+h.acme+", slug acme, profile p", titled(c.linked, far)+": id "+id+", slug "+c.slug+", profile q")
					h.wantNothing(t, h.runLocal(t, tty, "1\n", "", "--team", c.own), "several teams", "Use --profile with the id of the team:")
				}
			}
			wantLinked := func(h *importHub, far *apiclienttest.Hub, id, node string, r result) {
				t.Helper()
				got := far.Imports()
				if r.err != nil || len(got) != 1 || got[0].Node != node || got[0].Team != id || len(h.relay.Imports())+len(h.node.Imports()) != 0 {
					t.Fatalf("want one den in the linked team: %+v\n%+v", r, got)
				}
			}
			h, far, id := setup(t, true)
			wantLinked(h, far, id, "n1", h.run(t, false, "", h.archive, "--team", id))
			h, far, id = setup(t, true)
			wantLinked(h, far, id, "n1", h.runLocal(t, false, "", "q", "--team", c.own))
			h, far, id = setup(t, false) // the other node of the same team can create, but this machine can be meant
			h.wantNothing(t, h.run(t, false, "", h.archive, "--team", id), "give --node, because only one node can create dens now")
			wantLinked(h, far, id, "x1", h.run(t, false, "", h.archive, "--team", id, "--node", "x1"))
		})
	}
}

// A slug or name outside the current profile is not clear when another team can have it as its slug.
func TestImportTeamCanBeALinkedTeam(t *testing.T) {
	// This node is linked to Acme Corp. No profile is in it, so nobody knows its slug. q is in Other with the slug acme-corp.
	setup := func(t *testing.T, signedIn bool) (h *importHub, far *apiclienttest.Hub, id string) {
		h = newImportHub(t, signedIn, "ops")
		h.links[0].TeamName = "Acme Corp"
		far, id = h.addRelay(t, "q", "acme-corp")
		renameTeam(t, far, id, "Other")
		return h, far, id
	}
	wantFar := func(t *testing.T, h *importHub, far *apiclienttest.Hub, r result) {
		t.Helper()
		if r.err != nil || len(far.Imports()) != 1 || len(h.relay.Imports())+len(h.node.Imports()) != 0 {
			t.Fatalf("want one den in the team of q: %+v", r)
		}
	}
	for _, tty := range []bool{true, false} {
		for _, team := range []string{"acme-corp", "other"} {
			h, _, id := setup(t, true)
			r := h.run(t, tty, "1\n", h.archive, "--team", team)
			h.wantNothing(t, r, fmt.Sprintf("it is not clear which team %q is", team), `team "Acme Corp" on relay.example.com (`+nodeRefWords+": sign in",
				"\n  Run the same import again, with "+nodeRefWords+".")
			h.wantNothing(t, h.runLocal(t, tty, "1\n", "", "--team", team), `team "Acme Corp" on relay.example.com (a --profile that is in the team, and --team t-ops)`,
				"\n  knoll den import "+h.archive+" --team "+id+" --profile q")
			if strings.Contains(r.err.Error(), "did not answer") {
				t.Fatalf("each relay did answer: %v", r.err)
			}
		}
	}
	h, far, id := setup(t, true)
	wantFar(t, h, far, h.run(t, false, "", h.archive, "--team", id))
	h, far, _ = setup(t, true)
	wantFar(t, h, far, h.runLocal(t, false, "", "q", "--team", "acme-corp"))
	h, far, _ = setup(t, false) // q is the current profile
	wantFar(t, h, far, h.run(t, false, "", h.archive, "--team", "acme-corp"))
	h = newImportHub(t, true, "acme") // p is in the linked team: its slug is known
	far, _ = h.addRelay(t, "q", "gamma")
	wantFar(t, h, far, h.run(t, false, "", h.archive, "--team", "gamma"))
}

// Only an id of 16 hex characters is clear: another id can be the slug of a team that a silent profile is in.
func TestImportTeamIDThatIsAWord(t *testing.T) {
	h := newImportHub(t, true)
	far, id := h.addRelay(t, "q", "other")
	far.SetTeamID(id, "acme")
	far.AddNode(model.NodeSummary{ID: "x2", Name: "far-2", Online: true, TeamID: "acme", Allowed: []string{"view", "create"}})
	h.relay.Server.Close()
	h.wantNothing(t, h.run(t, false, "", h.archive, "--team", "acme"), `it is not clear which team "acme" is`, "The relay of profile p did not answer")
}

// Directly on a relay, the error of an unknown team names the team, and the URL is right.
func TestImportUnknownTeamOnRelay(t *testing.T) {
	h := newImportHub(t, true)
	h.share(h.acme, "view", "create")
	r := runCLI(t, tempDir(t), "", "den", "import", h.archive, "--url", h.relay.URL(), "--token", h.session, "--team", "nope")
	h.wantNothing(t, r, `team "nope" is not known`, "no such team")
	if strings.Contains(r.err.Error(), "check the hub") {
		t.Fatalf("a false text: %v", r.err)
	}
}

// A team without an id is no team: it must not match the local node, which is in no team.
func TestImportTeamWithoutID(t *testing.T) {
	for _, tty := range []bool{true, false} {
		h := newImportHub(t, true)
		h.relay.SetTeamID(h.relay.AddTeam("gamma", "ann@example.com"), "")
		far, id := h.addRelay(t, "q", "delta")
		far.SetTeamID(id, "")
		for _, team := range []string{"gamma", "delta"} {
			h.wantNothing(t, h.run(t, tty, "1\n", h.archive, "--team", team), `team "`+team+`" is not known`)
		}
		h.wantNothing(t, h.runLocal(t, tty, "1\n", "p", "--team", "gamma"), `team "gamma" is not known`)
	}
}
