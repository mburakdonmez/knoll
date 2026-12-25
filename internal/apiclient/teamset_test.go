package apiclient_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

const (
	acmeID  = "aaaaaaaaaaaaaaaa"
	betaID  = "bbbbbbbbbbbbbbbb"
	gammaID = "cccccccccccccccc"
	linkID  = "dddddddddddddddd"
)

// teamHub is a local hub with the current profile p in Acme and Beta Labs, and the profile q on another relay in Gamma.
// Each team has one node, and the hub has the local node.
type teamHub struct {
	profiles []model.Profile
	teams    map[string][]model.Team // of each profile
	hold     string                  // the relay of this profile does not answer the request for its teams
	links    []model.NodeLink
	nodes    []model.NodeSummary
	missing  []model.MissingNodes // nil: a hub 0.3.1

	mu    sync.Mutex
	calls []string
}

func newTeamHub() *teamHub {
	node := func(id, profile, team string) model.NodeSummary {
		return model.NodeSummary{ID: id, Ref: profile + ":" + team + ":" + id, Name: id, Via: "relay", Profile: profile, TeamID: team, Online: true}
	}
	return &teamHub{
		profiles: []model.Profile{{Name: "p", RelayURL: "https://one.example.com", Current: true, Valid: true}, {Name: "q", RelayURL: "https://two.example.com", Valid: true}},
		teams: map[string][]model.Team{
			"p": {{ID: acmeID, Slug: "acme", Name: "Acme"}, {ID: betaID, Slug: "beta", Name: "Beta Labs"}},
			"q": {{ID: gammaID, Slug: "gamma", Name: "Gamma"}},
		},
		nodes: []model.NodeSummary{{ID: "n1", Ref: "n1", Name: "laptop", Local: true, Via: "local", Online: true},
			node("a1", "p", acmeID), node("b1", "p", betaID), node("g1", "q", gammaID)},
	}
}

func (h *teamHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		return
	}
	h.mu.Lock()
	h.calls = append(h.calls, r.Method+" "+r.URL.Path)
	h.mu.Unlock()
	var out any
	profile, relay := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/profiles/"), "/relay/api/v1/teams")
	switch {
	case r.URL.Path == "/api/v1/me":
		out = model.Me{Context: "local", APIFeatures: model.HubFeatures()}
	case r.URL.Path == "/api/v1/profiles":
		out = h.profiles
	case r.URL.Path == "/api/v1/links":
		out = h.links
	case r.URL.Path == "/api/v1/nodes" && h.missing != nil && r.URL.Query().Has("missing"):
		out = model.NodeList{Nodes: h.nodes, Missing: h.missing}
	case r.URL.Path == "/api/v1/nodes":
		out = h.nodes
	case relay && profile == h.hold:
		<-r.Context().Done()
		return
	case relay:
		out = h.teams[profile]
	default:
		w.WriteHeader(404)
		out = model.ErrorBody{Error: model.ErrorDetail{Code: model.ErrNotFound, Message: "no such endpoint"}}
	}
	_ = json.NewEncoder(w).Encode(out)
}

// resolve is a command with --team and --profile at the running hub h, or with --url.
func (h *teamHub) resolve(t *testing.T, profile, team string, withURL bool) (*apiclient.Target, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	home := t.TempDir()
	writeProfiles(t, home, profiles.Entry{Profile: model.Profile{Name: "p", RelayURL: "http://127.0.0.1:1"}, Session: "s"},
		profiles.Entry{Profile: model.Profile{Name: "q", RelayURL: "http://127.0.0.1:1"}, Session: "s"})
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := apiclient.Options{Home: home, Profile: profile, Team: team}
	if withURL {
		o.URL, o.Token = srv.URL, "tok"
	}
	t.Setenv("KNOLL_LISTEN", srv.URL)
	return apiclient.Resolve(ctx(t), o)
}

// atURL changes what a refusal proposes to what it proposes with --url: there a profile has no effect.
var atURL = strings.NewReplacer("use --profile with the id of the team, ", "use a node ref in --node and no --team, ",
	"give --profile", "give a node ref in --node and no --team",
	"give --team "+gammaID+" --profile q ", "give a node ref in --node and no --team ",
	"(a --profile that is in the team, and --team "+linkID+")", "(a node ref in --node and no --team: sign in to the relay of the team, then take the ref from `knoll node ls`)")

func TestTeamSelectsOneTeam(t *testing.T) {
	const bad = "$(pwd)\x1b[2K"
	rename := func(profile string, i int, to model.Team) func(*teamHub) {
		return func(h *teamHub) {
			tm := &h.teams[profile][i]
			tm.Slug, tm.Name = to.Slug, to.Name
			if to.ID != "" {
				tm.ID = to.ID
			}
		}
	}
	offline := func(h *teamHub) { h.nodes = slices.Delete(h.nodes, 1, 2) } // Acme has no node
	silent := func(name string) func(*teamHub) {
		return func(h *teamHub) {
			i := slices.IndexFunc(h.profiles, func(p model.Profile) bool { return p.Name == name })
			h.profiles[i].Valid = false
			h.nodes = slices.DeleteFunc(h.nodes, func(n model.NodeSummary) bool { return n.Profile == name })
		}
	}
	current := func(name string) func(*teamHub) {
		return func(h *teamHub) {
			for i := range h.profiles {
				h.profiles[i].Current = h.profiles[i].Name == name
			}
		}
	}
	reverse := func(h *teamHub) { slices.Reverse(h.profiles) }
	// other makes the relay of q send these teams. It has the node x1 in the team with the id of Acme.
	other := func(teams ...model.Team) func(*teamHub) {
		return func(h *teamHub) {
			h.teams["q"] = teams
			h.nodes[3].TeamID = acmeID
			h.nodes[3].ID, h.nodes[3].Name = "x1", "x1"
		}
	}
	sameID := other(model.Team{ID: acmeID, Slug: "zzz", Name: "Other"})
	third := func(h *teamHub) { // the current profile is in neither team
		h.profiles = append(h.profiles, model.Profile{Name: "r", RelayURL: "https://three.example.com", Valid: true})
		current("r")(h)
	}
	linked := func(h *teamHub) {
		h.links = []model.NodeLink{{ID: "l", RelayURL: "https://three.example.com", TeamID: linkID, TeamName: "Linked", NodeID: "n1", Connected: true}}
	}
	// The links of this machine to the id of Acme. A relay URL with "!" at the end: the link is not connected.
	acmeAt := func(urls ...string) func(*teamHub) {
		return func(h *teamHub) {
			for _, u := range urls {
				u, stopped := strings.CutSuffix(u, "!")
				h.links = append(h.links, model.NodeLink{ID: "l-" + u, RelayURL: u, TeamID: acmeID, TeamName: "Acme", NodeID: "n1", Connected: !stopped})
			}
		}
	}
	// self makes the relay of a profile list this machine in Acme. The link to the URL link is the proof of the hub.
	self := func(profile, link string) func(*teamHub) {
		return func(h *teamHub) {
			h.missing = []model.MissingNodes{}
			h.nodes = append(h.nodes, model.NodeSummary{ID: "n1", Ref: profile + ":" + acmeID + ":n1", Name: "laptop", Via: "self", Link: "l-" + link, Profile: profile, TeamID: acmeID, Online: true})
		}
	}
	noProof := func(h *teamHub) { h.nodes[len(h.nodes)-1].Link = "" } // a hub 0.3.1
	at := func(profile int, url string) func(*teamHub) {
		return func(h *teamHub) { h.profiles[profile].RelayURL = url }
	}
	const one, two, oneB, twoB = "https://one.example.com", "https://two.example.com", "https://one-b.example.com", "https://two-b.example.com"
	for _, tc := range []struct {
		name          string
		change        []func(*teamHub)
		profile, team string
		nodes         string // the nodes that the command sees
		code          string // or its error
		msg           []string
	}{
		{name: "a slug", team: "ACME", nodes: "a1"},
		{name: "a name", team: "beta labs", nodes: "b1"},
		{name: "an id", team: gammaID, nodes: "g1"},
		{name: "a slug in another profile", team: "gamma", nodes: "g1"},
		{name: "the slug of one team is the name of another", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: "acme"})}, team: "acme",
			code: model.ErrBadRequest, msg: []string{"use --profile with the id of the team, ", `team "Acme" on one.example.com: id ` + acmeID + `, slug acme, profile p`, `team "acme" on one.example.com: id ` + betaID + ", slug beta"}},
		{name: "the same, and the right team has no node", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: "acme"}), offline}, team: "acme", code: model.ErrBadRequest},
		{name: "a slug on two relays", change: []func(*teamHub){rename("q", 0, model.Team{Slug: "acme", Name: "Other"}), offline}, team: "acme",
			code: model.ErrBadRequest, msg: []string{`team "Other" on two.example.com: id ` + gammaID + `, slug acme, profile q`}},
		{name: "a name that is the id of a team", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: acmeID})}, team: acmeID, nodes: "a1"},
		{name: "the same, and the right team has no node", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: acmeID}), offline}, team: acmeID, nodes: ""},
		{name: "an id that is a name, and its profile is silent", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: gammaID}), silent("q")}, team: gammaID,
			code: model.ErrNotFound, msg: []string{`team "` + gammaID + `" is not known`, `profile "q" (its relay did not answer, or its session is not valid)`}},
		{name: "the same, and the profiles are in the other order", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: gammaID}), silent("q"), reverse}, team: gammaID, code: model.ErrNotFound},
		{name: "the same, and the other team is outside the current profile", change: []func(*teamHub){rename("q", 0, model.Team{Slug: "gamma", Name: acmeID}), silent("p")}, team: acmeID,
			code: model.ErrNotFound, msg: []string{`profile "p"`}},
		{name: "an id that is a name, and no team has it", change: []func(*teamHub){rename("p", 1, model.Team{Slug: "beta", Name: linkID})}, team: linkID, code: model.ErrNotFound},
		{name: "an id that is a slug, and no team has it", change: []func(*teamHub){rename("p", 1, model.Team{Slug: linkID, Name: "Beta Labs"})}, team: linkID, code: model.ErrNotFound},
		{name: "two profiles in one team", change: []func(*teamHub){rename("q", 0, model.Team{ID: acmeID, Slug: "acme", Name: "Acme"}), func(h *teamHub) {
			h.profiles[1].RelayURL, h.nodes[3].TeamID = "https://ONE.example.com:443/", acmeID
		}, current("q")}, team: "acme", nodes: "a1 g1"},
		{name: "another relay has the slug for its team, and the id with another slug", change: []func(*teamHub){other(model.Team{ID: acmeID, Slug: "zzz"}, model.Team{ID: gammaID, Slug: "acme"})}, team: "acme",
			code: model.ErrBadRequest, msg: []string{"id " + acmeID + ", slug acme, profile p", "id " + gammaID + ", slug acme, profile q"}},
		{name: "the same in the other order", change: []func(*teamHub){other(model.Team{ID: acmeID, Slug: "zzz"}, model.Team{ID: gammaID, Slug: "acme"}), reverse}, team: "acme", code: model.ErrBadRequest},
		{name: "another relay sends the ids with exchanged slugs", change: []func(*teamHub){other(model.Team{ID: acmeID, Slug: "beta"}, model.Team{ID: betaID, Slug: "acme"})}, team: "acme",
			code: model.ErrBadRequest, msg: []string{"id " + acmeID + ", slug acme, profile p", "id " + betaID + ", slug acme, profile q"}},
		{name: "the same in the other order", change: []func(*teamHub){other(model.Team{ID: acmeID, Slug: "beta"}, model.Team{ID: betaID, Slug: "acme"}), reverse}, team: "acme", code: model.ErrBadRequest},
		{name: "one id on two relays", change: []func(*teamHub){sameID}, team: acmeID, nodes: "a1"},
		{name: "the same with the slug", change: []func(*teamHub){sameID}, team: "acme", nodes: "a1"},
		{name: "the same in the other order", change: []func(*teamHub){sameID, reverse}, team: acmeID, nodes: "a1"},
		{name: "the same, and the current profile has no node there", change: []func(*teamHub){sameID, offline}, team: acmeID, nodes: ""},
		{name: "the same with the current profile q", change: []func(*teamHub){sameID, current("q")}, team: acmeID, nodes: "x1"},
		{name: "the same with --profile", change: []func(*teamHub){sameID}, profile: "q", team: acmeID, nodes: "x1"},
		{name: "one id on two relays, and no current profile is in it", change: []func(*teamHub){sameID, third}, team: acmeID,
			code: model.ErrBadRequest, msg: []string{"give --profile", `team "Acme" on one.example.com: id ` + acmeID + ", slug acme, profile p", `team "Other" on two.example.com: id ` + acmeID + ", slug zzz, profile q"}},
		{name: "links to both relays, and the right one is silent", change: []func(*teamHub){sameID, silent("p"), acmeAt(one, two)}, team: acmeID, nodes: ""},
		{name: "the same in the other order", change: []func(*teamHub){sameID, silent("p"), acmeAt(two, one)}, team: acmeID, nodes: ""},
		{name: "the same, and the other relay lists this machine", change: []func(*teamHub){sameID, silent("p"), acmeAt(one, two), self("q", two)}, team: acmeID, nodes: ""},
		{name: "the same in the other order", change: []func(*teamHub){sameID, silent("p"), acmeAt(two, one), self("q", two)}, team: acmeID, nodes: ""},
		{name: "the same at another URL of the other relay", change: []func(*teamHub){sameID, silent("p"), acmeAt(one, two), self("q", two), at(1, twoB)}, team: acmeID, nodes: ""},
		{name: "the same, and the link to the other relay stopped just now", change: []func(*teamHub){sameID, silent("p"), acmeAt(two+"!", one), self("q", two)}, team: acmeID, nodes: ""},
		{name: "links to both relays that are not connected", change: []func(*teamHub){sameID, silent("p"), acmeAt(one+"!", two+"!")}, team: acmeID, nodes: ""},
		{name: "links to both relays, and the current profile is on a third one", change: []func(*teamHub){sameID, silent("p"), acmeAt(one, two), self("q", two), third}, team: acmeID,
			code: model.ErrBadRequest, msg: []string{"give --profile", "several relay URLs have a team with the id " + acmeID, `team "Acme" on one.example.com`, `team "Other" on two.example.com`}},
		{name: "links to both relays, and --profile on the right one", change: []func(*teamHub){sameID, silent("p"), acmeAt(one, two), self("q", two)}, profile: "p", team: acmeID,
			code: model.ErrBadRequest, msg: []string{`it is not known if profile "p" is in team "Acme" on one.example.com`}},
		{name: "links to both relays, and both answer", change: []func(*teamHub){sameID, acmeAt(one, two), self("q", two)}, team: acmeID, nodes: "a1"},
		{name: "one link at another URL that the hub knows, and the current profile is on another relay", change: []func(*teamHub){acmeAt(oneB), self("p", oneB), third}, team: acmeID, nodes: "a1 n1"},
		{name: "the same, and the link is not connected", change: []func(*teamHub){acmeAt(oneB + "!"), third}, team: acmeID, code: model.ErrBadRequest, msg: []string{"give --profile", "several relay URLs"}},
		{name: "the same with --profile", change: []func(*teamHub){acmeAt(oneB + "!"), third}, profile: "p", team: acmeID, nodes: "a1"},
		{name: "that link with the slug", change: []func(*teamHub){rename("p", 0, model.Team{Slug: "acme-co", Name: "Acme"}), acmeAt(oneB), self("p", oneB), third}, team: "acme-co", nodes: "a1 n1"},
		{name: "that link with the name", change: []func(*teamHub){rename("p", 0, model.Team{Slug: "acme-co", Name: "Acme"}), acmeAt(oneB), self("p", oneB), third}, team: "acme", nodes: "a1 n1"},
		{name: "that link, and the current profile is in the team", change: []func(*teamHub){rename("p", 0, model.Team{Slug: "acme-co", Name: "Acme"}), acmeAt(oneB), self("p", oneB)}, team: "acme-co", nodes: "a1 n1"},
		{name: "that link, and the slug of another team", change: []func(*teamHub){acmeAt(oneB), self("p", oneB)}, team: "gamma", nodes: "g1"},
		{name: "that link, and the id of another team", change: []func(*teamHub){acmeAt(oneB), self("p", oneB)}, team: gammaID, nodes: "g1"},
		{name: "that link with a hub that sends no proof", change: []func(*teamHub){acmeAt(oneB), self("p", oneB), noProof, third}, team: acmeID, code: model.ErrBadRequest, msg: []string{"several relay URLs"}},
		{name: "the relay of this process is the proof, and the link is to another relay", change: []func(*teamHub){acmeAt(two), self("p", ""), func(h *teamHub) { h.nodes[len(h.nodes)-1].Link = "host" }, third}, team: acmeID, code: model.ErrBadRequest, msg: []string{"several relay URLs"}},
		{name: "two links to one relay, and the one at the URL of the profile does not work", change: []func(*teamHub){acmeAt(one+"!", oneB), self("p", oneB), third}, team: acmeID, nodes: "a1 n1"},
		{name: "the same in the other order", change: []func(*teamHub){acmeAt(oneB, one+"!"), self("p", oneB), third}, team: acmeID, nodes: "a1 n1"},
		{name: "the same with the name", change: []func(*teamHub){acmeAt(oneB, one+"!"), self("p", oneB), third}, team: "acme", nodes: "a1 n1"},
		{name: "the same, and the slug of another team", change: []func(*teamHub){acmeAt(oneB, one+"!"), self("p", oneB)}, team: "gamma", nodes: "g1"},
		{name: "the link of the proof stopped just now", change: []func(*teamHub){acmeAt(oneB + "!"), self("p", oneB), third}, team: acmeID, nodes: "a1 n1"},
		{name: "the other relay listed this machine, and its link is gone", change: []func(*teamHub){sameID, silent("p"), acmeAt(one), self("q", two)}, team: acmeID, nodes: ""},
		{name: "the same with the name", change: []func(*teamHub){sameID, silent("p"), acmeAt(one), self("q", two)}, team: "acme", nodes: ""},
		{name: "the same, and the current profile is on a third relay", change: []func(*teamHub){sameID, silent("p"), acmeAt(one), self("q", two), third}, team: acmeID, code: model.ErrBadRequest, msg: []string{"give --profile", "several relay URLs"}},
		{name: "the same at another URL of the other relay", change: []func(*teamHub){sameID, silent("p"), acmeAt(one), self("q", two), at(1, twoB)}, team: acmeID, nodes: ""},
		{name: "--profile limits the teams", change: []func(*teamHub){rename("q", 0, model.Team{Slug: "acme", Name: "Other"})}, profile: "q", team: "acme", nodes: "g1"},
		{name: "--profile is not in the team", profile: "p", team: "gamma", code: model.ErrBadRequest, msg: []string{"use --profile q, because ", `profile "p" is not in team "Gamma" on two.example.com`}},
		{name: "the same with an id", profile: "p", team: gammaID, code: model.ErrBadRequest, msg: []string{"use --profile q"}},
		{name: "no such team", team: "typo", code: model.ErrNotFound, msg: []string{`team "typo" is not known`}},
		{name: "a slug of the current profile", change: []func(*teamHub){silent("q")}, team: "acme", nodes: "a1"},
		{name: "a silent profile can have the slug", change: []func(*teamHub){silent("p")}, team: "gamma", code: model.ErrConflict,
			msg: []string{"give --team " + gammaID + ` --profile q to use team "Gamma" on two.example.com`, `a team of profile "p" (its relay did not answer, or its session is not valid)`}},
		{name: "an id is clear", change: []func(*teamHub){silent("p")}, team: gammaID, nodes: "g1"},
		{name: "an unknown team while a profile is silent", change: []func(*teamHub){silent("q")}, team: "gamma", code: model.ErrNotFound, msg: []string{`profile "q"`}},
		{name: "a linked team can have the slug", change: []func(*teamHub){linked}, team: "gamma", code: model.ErrConflict, msg: []string{`team "Linked" on three.example.com (a --profile that is in the team, and --team ` + linkID + ")"}},
		{name: "a linked team that no profile shows", change: []func(*teamHub){linked}, team: "linked", nodes: ""},
		{name: "a team with an empty id", change: []func(*teamHub){func(h *teamHub) { h.teams["p"] = append(h.teams["p"], model.Team{Slug: "ghost", Name: "Ghost"}) }}, team: "ghost", code: model.ErrNotFound},
		{name: "a node with an empty team id", change: []func(*teamHub){func(h *teamHub) { h.nodes[3].TeamID = "" }}, team: "acme", nodes: "a1"},
		{name: "names of others are quoted", change: []func(*teamHub){rename("q", 0, model.Team{ID: bad, Slug: "acme", Name: bad})}, team: "acme",
			code: model.ErrBadRequest, msg: []string{`team "$(pwd)\x1b[2K" on two.example.com: id "$(pwd)\x1b[2K", slug acme, profile q`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, withURL := range []bool{false, true} {
				if withURL && tc.profile != "" {
					continue // a hub at --url uses the profiles of its own home
				}
				h := newTeamHub()
				for _, change := range tc.change {
					change(h)
				}
				tg, err := h.resolve(t, tc.profile, tc.team, withURL)
				if apiclient.ErrorCode(err) != tc.code || err != nil && tc.code == "" {
					t.Fatalf("url %v: error %v, want %q", withURL, err, tc.code)
				}
				for _, m := range tc.msg {
					if withURL {
						m = atURL.Replace(m)
					}
					if !strings.Contains(err.Error(), m) {
						t.Errorf("error %q\nhas no %q", err, m)
					}
				}
				if err != nil {
					for _, c := range h.calls { // before a node gets a call
						if strings.Contains(c, "/nodes/") || strings.Contains(c, "/dens") {
							t.Errorf("call %s", c)
						}
					}
					continue
				}
				nodes, err := tg.Client.Nodes(ctx(t))
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, n := range nodes {
					got = append(got, n.ID)
				}
				if s := strings.Join(got, " "); s != tc.nodes {
					t.Errorf("url %v: nodes %q, want %q", withURL, s, tc.nodes)
				}
			}
		})
	}
}

// The hub gives its profiles and its nodes. Then the id of a team of the current profile needs no more answer of a relay.
func TestTeamIDNeedsNoListOfTeams(t *testing.T) {
	h := newTeamHub()
	h.hold = "q"
	start := time.Now()
	tg, err := h.resolve(t, "", acmeID, false)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the lookup took %s", d)
	}
	if n, err := tg.Client.ResolveNode(ctx(t), "", apiclient.EffectDestroy); err != nil || n.ID != "a1" {
		t.Errorf("node = %+v, %v", n, err)
	}
}

// With --team, a profile on the relay of the team makes a node uncertain when it did not answer: it can show more nodes.
func TestMissingNodesOfTheTeam(t *testing.T) {
	for name, tc := range map[string]struct {
		missing model.MissingNodes
		refused bool
	}{
		"another relay":                {model.MissingNodes{Ref: "q", Profile: "q"}, false},
		"another team of the profile":  {model.MissingNodes{Ref: "p:" + betaID, Profile: "p", TeamID: betaID}, false},
		"the profile that is in it":    {model.MissingNodes{Ref: "p", Profile: "p"}, true},
		"the team id on another relay": {model.MissingNodes{Ref: "q:" + acmeID, Profile: "q", TeamID: acmeID}, false},
		"another account in the team":  {model.MissingNodes{Ref: "admin", Profile: "admin"}, true},
		"a profile that is new":        {model.MissingNodes{Ref: "new", Profile: "new"}, true},
		"the hub knows no profile now": {model.MissingNodes{Ref: model.AllProfiles, Profile: model.AllProfiles}, true},
	} {
		for _, team := range []string{"acme", acmeID} {
			h := newTeamHub()
			h.profiles = append(h.profiles, model.Profile{Name: "admin", RelayURL: "https://one.example.com"})
			h.missing = []model.MissingNodes{tc.missing}
			tg, err := h.resolve(t, "", team, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tg.Client.ResolveNode(ctx(t), "a1", apiclient.EffectDestroy); (err != nil) != tc.refused {
				t.Errorf("%s, --team %s: %v, want refused %v", name, team, err, tc.refused)
			}
		}
	}
}

// A hub 0.3.1 says only which profiles are not valid.
func TestMissingAccountOfTheTeamWithAnOldHub(t *testing.T) {
	for _, team := range []string{"acme", acmeID} {
		for relay, refused := range map[string]bool{"https://one.example.com": true, "https://two.example.com": false} {
			h := newTeamHub()
			h.profiles = append(h.profiles, model.Profile{Name: "admin", RelayURL: relay})
			tg, err := h.resolve(t, "", team, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tg.Client.ResolveNode(ctx(t), "a1", apiclient.EffectDestroy); (err != nil) != refused {
				t.Errorf("admin on %s, --team %s: %v, want refused %v", relay, team, err, refused)
			}
		}
	}
}

// What a refusal says to give selects the team that its text names, in the same state.
func TestRefusalProposesWhatSelects(t *testing.T) {
	const one, two = "https://one.example.com", "https://two.example.com"
	link := func(u string, connected bool) model.NodeLink {
		return model.NodeLink{ID: "l-" + u, RelayURL: u, TeamID: acmeID, TeamName: "Acme", NodeID: "n1", Connected: connected}
	}
	third := func(h *teamHub) {
		h.profiles[0].Current = false
		h.profiles = append(h.profiles, model.Profile{Name: "r", RelayURL: "https://three.example.com", Current: true, Valid: true})
	}
	linked := func(h *teamHub) {
		h.links = []model.NodeLink{{ID: "l", RelayURL: "https://three.example.com", TeamID: linkID, TeamName: "Linked", NodeID: "n1"}}
	}
	oneRelay := func(h *teamHub) {
		linked(h)
		h.links[0].RelayURL, h.profiles[1].RelayURL = one, one
	}
	sameID := func(h *teamHub) { // the relay of q sends the id of Acme, and the relay of p is silent
		h.teams["q"] = []model.Team{{ID: acmeID, Slug: "zzz", Name: "Other"}}
		h.nodes[3].TeamID = acmeID
		h.nodes = slices.Delete(h.nodes, 1, 3)
		h.profiles[0].Valid = false
		h.links = []model.NodeLink{link(one, true), link(two, true)}
		third(h)
	}
	for name, tc := range map[string]struct {
		change func(*teamHub)
		team   string
		url    bool
		give   string // before " to use <team>"
		to     string
		node   string // that the proposed flags select, "" for a text without flags
		has    string
	}{
		"one id": {change: linked,
			team: "gamma", give: "--team " + gammaID + " --profile q", to: `team "Gamma" on two.example.com`, node: "g1",
			has: `team "Linked" on three.example.com (a --profile that is in the team, and --team ` + linkID + ")"},
		"one id at --url": {change: linked, url: true,
			team: "gamma", give: "a node ref in --node and no --team", to: `team "Gamma" on two.example.com`,
			has: `team "Linked" on three.example.com (a node ref in --node and no --team: sign in to the relay of the team, then take the ref from ` + "`knoll node ls`)"},
		"each profile is on the relay of the team": {change: oneRelay,
			team: "gamma", give: "--team " + gammaID, to: `team "Gamma" on one.example.com`, node: "g1", has: `team "Linked" on one.example.com (--team ` + linkID + ")"},
		"the same at --url": {change: oneRelay, url: true,
			team: "gamma", give: "--team " + gammaID, to: `team "Gamma" on one.example.com`, node: "g1", has: `team "Linked" on one.example.com (--team ` + linkID + ")"},
		"two silent accounts, and the current one is the second": {change: func(h *teamHub) {
			h.links = []model.NodeLink{{ID: "l", RelayURL: one, TeamID: linkID, TeamName: "Linked", NodeID: "n1"}}
			h.profiles = []model.Profile{{Name: "b", RelayURL: one}, {Name: "p2", RelayURL: one, Current: true}, {Name: "q", RelayURL: two, Valid: true}}
			h.nodes = slices.Delete(h.nodes, 1, 3)
		},
			team: "gamma", give: "--team " + gammaID + " --profile q", to: `team "Gamma" on two.example.com`, node: "g1",
			has: `team "Linked" on one.example.com (--team ` + linkID + " --profile p2)"},
		"a good account, and the silent current one": {change: func(h *teamHub) {
			h.profiles[0].Current = false
			h.profiles = append(h.profiles, model.Profile{Name: "b", RelayURL: one, Current: true})
		},
			team: "acme", give: "--team " + acmeID + " --profile p", to: `team "Acme" on one.example.com`, node: "a1"},
		"one id at two relays": {change: sameID, team: "zzz", give: "--team " + acmeID + " --profile q", to: `team "Other" on two.example.com`, node: "g1",
			has: `team "Acme" on one.example.com (--team ` + acmeID + " --profile p)"},
		"two URLs of one relay": {change: func(h *teamHub) {
			third(h)
			h.teams["p"][0].Slug = "acme-co"
			h.links = []model.NodeLink{link("https://one-b.example.com", false)}
		},
			team: "acme-co", give: "--team " + acmeID + " --profile p", to: `team "Acme" on one.example.com`, node: "a1",
			has: `team "Acme" on one-b.example.com (a --profile that is in the team, and --team ` + acmeID + ")"},
		"a profile name that is not plain": {change: func(h *teamHub) {
			sameID(h)
			h.profiles[1].Name, h.nodes[1].Profile, h.teams["my prof"] = "my prof", "my prof", h.teams["q"]
		}, team: "zzz", give: "a --profile that is in the team, and --team " + acmeID, to: `team "Other" on two.example.com`},
		"a hub at --url": {change: sameID, team: "zzz", url: true, give: "a node ref in --node and no --team", to: `team "Other" on two.example.com`},
	} {
		t.Run(name, func(t *testing.T) {
			state := func() *teamHub {
				h := newTeamHub()
				tc.change(h)
				return h
			}
			_, err := state().resolve(t, "", tc.team, tc.url)
			if want := "give " + tc.give + " to use " + tc.to + ". "; apiclient.ErrorCode(err) != model.ErrConflict || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), tc.has) {
				t.Fatalf("error %v\nhas no %q or no %q", err, want, tc.has)
			}
			if tc.node == "" {
				return
			}
			flags := append(strings.Fields(tc.give), "", "")
			tg, err := state().resolve(t, flags[3], flags[1], false)
			if err != nil {
				t.Fatal(err)
			}
			if nodes, err := tg.Client.Nodes(ctx(t)); err != nil || len(nodes) != 1 || nodes[0].ID != tc.node {
				t.Errorf("%s selects %+v, %v", tc.give, nodes, err)
			}
		})
	}
	// With --profile, the id of a linked team does not work alone.
	h := newTeamHub()
	h.links = []model.NodeLink{{ID: "l", RelayURL: two, TeamID: linkID, TeamName: "Linked", NodeID: "n1"}}
	if _, err := h.resolve(t, "p", "typo", false); err == nil || !strings.Contains(err.Error(), "(a --profile that is in the team, and --team "+linkID+")") {
		t.Errorf("error %v", err)
	}
}
