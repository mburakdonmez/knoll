package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	relayhost "github.com/mburakdonmez/knoll/internal/relay"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/store"
	"github.com/mburakdonmez/knoll/internal/tunnel"
)

// linkedHome is a home with one link to a real relay, and one more URL of that relay.
func linkedHome(t *testing.T) (home string, link model.NodeLink, newURL string) {
	t.Helper()
	rl, err := relayhost.New(relayhost.Config{Home: tempDir(t), Version: "test", SecretsStore: "file:plain"})
	if err != nil {
		t.Fatal(err)
	}
	first, second := httptest.NewServer(rl.Handler()), httptest.NewServer(rl.Handler())
	t.Cleanup(func() { rl.Close(); first.Close(); second.Close() })
	home = tempDir(t)
	t.Setenv("KNOLL_PASSWORD", "")
	must(t, runCLI(t, home, "password1\n", "login", "--relay", first.URL, "--password", "--email", "ann@example.com", "--signup", "--setup-code", rl.SetupCode()))
	r := must(t, runCLI(t, home, "", "link", "add", "--json"))
	if err := json.Unmarshal([]byte(r.stdout), &link); err != nil {
		t.Fatal(err)
	}
	return home, link, second.URL
}

// One home for both ways, because the signup of linkedHome is slow with -race.
func TestLinkSetURL(t *testing.T) {
	home, link, newURL := linkedHome(t)
	firstURL := link.RelayURL
	for _, c := range []struct{ id, url, want string }{
		{"nope", newURL, `no link "nope"`},
		{link.ID, "http://relay.example.com", "--insecure-relay"},
		{link.ID, "http://127.0.0.1:1", "cannot reach the relay at http://127.0.0.1:1"},
	} {
		if r := runCLI(t, home, "", "link", "set-url", c.id, c.url); r.err == nil || !strings.Contains(r.err.Error(), c.want) || r.stdout != "" {
			t.Fatalf("set-url %s %s = %q, %v; want %q", c.id, c.url, r.stdout, r.err, c.want)
		}
	}
	r := must(t, runCLI(t, home, "", "link", "set-url", link.ID, newURL+"/"))
	if want := "Link " + link.ID + " uses " + newURL + " now. It keeps its dens.\n"; r.stdout != want || !strings.Contains(r.stderr, "Start `knoll serve`") {
		t.Fatalf("set-url = %q %q", r.stdout, r.stderr)
	}
	if ls, err := server.ReadLinks(home); err != nil || len(ls) != 1 || ls[0].ID != link.ID || ls[0].RelayURL != newURL {
		t.Fatalf("saved links = %+v, %v", ls, err)
	}

	// With a server: back to the first URL.
	cfg := server.Defaults(home)
	cfg.Listen, cfg.NoRunner = "127.0.0.1:0", true
	s, err := server.Start(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	listen := strings.TrimPrefix(s.LocalURL(), "http://")
	if r := runCLIAt(t, home, listen, "", "link", "set-url", link.ID, "http://relay.example.com", "--insecure-relay"); r.err == nil || !strings.Contains(r.err.Error(), "`knoll serve` uses its own setting") {
		t.Fatalf("http with the flag and a server without it = %v", r.err)
	}
	r = must(t, runCLIAt(t, home, listen, "", "link", "set-url", link.ID, firstURL, "--json"))
	var got model.NodeLink
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.ID != link.ID || got.RelayURL != firstURL || strings.Contains(r.stderr, "Start `knoll serve`") {
		t.Fatalf("set-url = %q %q", r.stdout, r.stderr)
	}
	if ls := s.Links(); len(ls) != 1 || ls[0].RelayURL != firstURL {
		t.Fatalf("links of the server = %+v", ls)
	}
}

// rm asks with the number of dens, also when no server runs. A count that it cannot get is not 0.
func TestLinkRmWarnsWithoutServer(t *testing.T) {
	home := tempDir(t)
	if err := server.UpdateFileConfig(home, func(fc *server.FileConfig) error {
		fc.Links = []server.StoredLink{{ID: "l1", RelayURL: "http://127.0.0.1:1", TeamID: "t1", TeamName: "Ops", NodeID: "n1", NodeToken: "wn_x"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refused := func(id string, want ...string) {
		t.Helper()
		r := runCLI(t, home, "", "link", "rm", id)
		for _, w := range want {
			if r.err == nil || !strings.Contains(r.err.Error(), w) {
				t.Fatalf("rm %s = %v, want %q", id, r.err, w)
			}
		}
		if ls, _ := server.ReadLinks(home); len(ls) != 1 {
			t.Fatal("rm without --yes removed the link")
		}
	}
	refused("nope", `no link "nope"`)
	refused("l1", "The number of dens of link l1 (team Ops on http://127.0.0.1:1) is not known", "DELETES all dens of the link", "add --yes")

	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	refused("l1", "There are no dens of link l1")
	for i, link := range []string{"l1", "l1", "other"} {
		id := strings.Repeat(string(rune('a'+i)), 12)
		if err := st.Insert(context.Background(), store.Record{Den: model.Den{ID: id, Name: id, Kind: model.KindShell, CreatedAt: time.Now()}, LinkID: link}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			refused("l1", "There is 1 den of link l1", "DELETES it")
		}
	}
	refused("l1", "There are 2 dens of link l1", "DELETES them", "knoll link set-url")

	r := must(t, runCLI(t, home, "", "link", "rm", "l1", "--yes"))
	if ls, _ := server.ReadLinks(home); len(ls) != 0 || !strings.Contains(r.stderr, "next `knoll serve` deletes the dens") {
		t.Fatalf("rm --yes = %q %q, links %+v", r.stdout, r.stderr, ls)
	}
}

// With a running server, --insecure-relay of the command does not count: the error says so.
func TestLinkAddInsecureWithServer(t *testing.T) {
	home := tempDir(t)
	listen := localHubStub(t, home, nil, nil)
	r := runCLIAt(t, home, listen, "", "link", "add", "--relay", "http://relay.example.com", "--code", "ABCD-EFGH", "--insecure-relay")
	if r.err == nil || !strings.Contains(r.err.Error(), "`knoll serve` uses its own setting") || !strings.Contains(r.err.Error(), "KNOLL_INSECURE_RELAY=1") {
		t.Fatalf("add = %v", r.err)
	}
	r = runCLIAt(t, home, listen, "", "link", "add", "--relay", "https://relay.example.com", "--code", "ABCD-EFGH", "--insecure-relay")
	if r.err == nil || strings.Contains(r.err.Error(), "own setting") {
		t.Fatalf("another refusal = %v", r.err)
	}
}

// localHubStub is a running local hub with one link. dens nil: the runner is off.
func localHubStub(t *testing.T, home string, features []string, dens []model.Den) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	j := func(w http.ResponseWriter, status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(status int, code, msg string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			j(w, status, model.ErrorBody{Error: model.ErrorDetail{Code: code, Message: msg}})
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, _ *http.Request) {
		j(w, 200, model.Me{Context: "local", Version: "0.3.1", APIFeatures: features})
	})
	mux.HandleFunc("GET /api/v1/links", func(w http.ResponseWriter, _ *http.Request) {
		j(w, 200, []model.NodeLink{{ID: "l1", RelayURL: "https://relay.example.com", TeamName: "Ops", NodeID: "n1"}})
	})
	if dens != nil {
		mux.HandleFunc("GET /api/v1/nodes/n1/api/v1/dens", func(w http.ResponseWriter, _ *http.Request) { j(w, 200, dens) })
	}
	mux.HandleFunc("GET /api/v1/dens", func(w http.ResponseWriter, _ *http.Request) {
		j(w, 200, model.DenList{Dens: []model.DenEntry{{Via: "local", NodeID: "n1", Den: model.Den{ID: "aaaaaaaaaaaa", Name: "adrift", Labels: map[string]string{backend.LabelLink: "gone"}}}}})
	})
	mux.HandleFunc("DELETE /api/v1/links/l1", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("DELETE /api/v1/profiles/a", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("POST /api/v1/links", func(w http.ResponseWriter, r *http.Request) {
		var rq model.LinkRequest
		_ = json.NewDecoder(r.Body).Decode(&rq)
		_, err := tunnel.CheckRelayURL(rq.RelayURL, false)
		if err == nil {
			err = errors.New("the pairing code is wrong")
		}
		fail(400, model.ErrBadRequest, err.Error())(w, r)
	})
	mux.HandleFunc("/api/", fail(404, model.ErrNotFound, "no such endpoint"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func TestLinkRmWarnsWithServer(t *testing.T) {
	home := tempDir(t)
	of := func(link string) model.Den {
		return model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Labels: map[string]string{backend.LabelLink: link}}
	}
	listen := localHubStub(t, home, nil, []model.Den{of("l1"), of("l2"), of("l1"), of("")})
	if r := runCLIAt(t, home, listen, "", "link", "rm", "l1"); r.err == nil || !strings.Contains(r.err.Error(), "There are 2 dens of link l1 (team Ops on https://relay.example.com)") {
		t.Fatalf("rm = %v", r.err)
	}
	listen = localHubStub(t, home, nil, nil)
	if r := runCLIAt(t, home, listen, "", "link", "rm", "l1"); r.err == nil || !strings.Contains(r.err.Error(), "is not known") {
		t.Fatalf("rm with the runner off = %v", r.err)
	}
}

// A running Knoll 0.3.1 has no such endpoint: the error says to update it.
func TestLinkSetURLOldServer(t *testing.T) {
	home := tempDir(t)
	listen := localHubStub(t, home, []string{model.HubFeatureEntrances}, nil)
	if r := runCLIAt(t, home, listen, "", "link", "set-url", "l1", "https://relay.example.com"); r.err == nil || !strings.Contains(r.err.Error(), "Run: knoll update") {
		t.Fatalf("set-url on an old hub = %v", r.err)
	}
	listen = localHubStub(t, home, model.HubFeatures(), nil)
	if r := runCLIAt(t, home, listen, "", "link", "set-url", "l1", "https://relay.example.com"); r.err == nil || strings.Contains(r.err.Error(), "knoll update") {
		t.Fatalf("404 of a new hub = %v", r.err)
	}
}

// The name of the team comes from the relay: it must not change what the terminal shows.
func TestLinkRmShowsTheTeamNameAsText(t *testing.T) {
	s := newSignOut(t)
	s.b.links[0].TeamName = "Ops\r\x1b[2KNo dens" + strings.Repeat("x", 100)
	r := s.run("", "link", "rm", "la1")
	if r.err == nil || strings.ContainsAny(r.err.Error(), "\r\x1b") {
		t.Fatalf("refusal = %v", r.err)
	}
	wantText(t, r.err.Error(), []string{`There are 2 dens of link la1 (team Ops\r\x1b[2KNo densxxx`, "x… on " + signOutRelay + ")"}, nil)
}

// Without a server: ls shows a lost link after the links, --json prints only the links, and rm deletes its dens
// on the next start.
func TestLostLinksWithoutServer(t *testing.T) {
	home := tempDir(t)
	if err := server.UpdateFileConfig(home, func(fc *server.FileConfig) error {
		fc.Links = []server.StoredLink{{ID: "l1", RelayURL: "http://127.0.0.1:1", TeamID: "t1", TeamName: "Ops", NodeID: "n1", NodeToken: "wn_x"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := must(t, runCLI(t, home, "", "link", "ls", "--json")).stdout
	st, err := store.Open(filepath.Join(home, "knoll.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i, link := range []string{"gone", "gone", "l1", "host", ""} {
		id := strings.Repeat(string(rune('a'+i)), 12)
		if err := st.Insert(context.Background(), store.Record{Den: model.Den{ID: id, Name: id, Kind: model.KindShell, CreatedAt: time.Now()}, LinkID: link}); err != nil {
			t.Fatal(err)
		}
	}
	r := must(t, runCLI(t, home, "", "link", "ls"))
	wantText(t, r.stdout, []string{"l1", "Ops", "Lost links", "gone  2     lost: Knoll keeps the dens", "move-dens <lost id> --local", "knoll link rm <lost id>"}, []string{"host"})
	if r := must(t, runCLI(t, home, "", "link", "ls", "--json")); r.stdout != before || r.stderr != "" {
		t.Fatalf("ls --json = %q %q, want %q", r.stdout, r.stderr, before)
	}
	r = runCLI(t, home, "", "link", "rm", "gone")
	if r.err == nil {
		t.Fatal("rm did not ask")
	}
	wantText(t, r.err.Error(), []string{"There are 2 dens of lost link gone", "DELETES them", "move-dens", "--yes"}, nil)
	for _, id := range []string{"nope", "host", ""} {
		if r := runCLI(t, home, "", "link", "rm", id, "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "no link") {
			t.Fatalf("rm %q = %v", id, r.err)
		}
	}
	r = must(t, runCLI(t, home, "", "link", "rm", "gone", "--yes"))
	wantText(t, r.stderr, []string{"next `knoll serve` deletes the dens"}, nil)
	r = must(t, runCLI(t, home, "", "link", "ls"))
	wantText(t, r.stdout, []string{"removed: the next start of `knoll serve` with the engine of the dens deletes them", "knoll den rm --forget"}, []string{"Knoll keeps the dens"})
	if r := runCLI(t, home, "", "link", "rm", "gone", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "already removed") ||
		!strings.Contains(r.err.Error(), "when the engine that has their containers is in use") || !strings.Contains(r.err.Error(), "knoll den rm --forget") {
		t.Fatalf("a second rm = %v", r.err)
	}
	if r := runCLI(t, home, "", "link", "move-dens", "gone", "--local", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "Start `knoll serve`") {
		t.Fatalf("move-dens without a server = %v", r.err)
	}
}

// With a server: the question of move-dens names the team that gets the dens, and nothing moves without a yes.
func TestLostLinksWithServer(t *testing.T) {
	s := newSignOut(t)
	s.b.lost = []model.LostLink{{ID: "gone", Dens: 2}}
	s.b.links[0].TeamName, s.b.links[0].Error = "Ops\r\x1b[2K", "refused\x1b[8m"
	wantText(t, must(t, s.run("", "link", "ls")).stdout, []string{"la1", `Ops\r\x1b[2K`, `disconnected: refused\x1b[8m`, "Lost links", "gone  2"}, []string{"\r", "\x1b"})
	wantText(t, must(t, s.run("", "link", "add", "--relay", signOutRelay, "--code", "ABCD-EFGH")).stdout, []string{`team Ops\r\x1b[2K on`}, []string{"\r", "\x1b"})
	r := s.run("", "link", "rm", "gone")
	if r.err == nil || !strings.Contains(r.err.Error(), "There are 2 dens of lost link gone") {
		t.Fatalf("rm = %v", r.err)
	}
	for _, c := range []struct {
		args       []string
		want, none []string
	}{
		{[]string{"gone", "--to", "la1"}, []string{"There are 2 dens of lost link gone", `the members of team Ops\r\x1b[2K on ` + signOutRelay + " can use them, with all files", "All dens must be stopped", "detaches the team secrets", "secret values in files and in environment variables stay", "--yes"}, []string{"\r", "\x1b"}},
		{[]string{"gone", "--local"}, []string{"makes them local dens", "detaches the team secrets", "secret values in files and in environment variables stay", "--yes"}, []string{"members of team", "lose"}},
		{[]string{"gone", "--to", "nope"}, []string{`no link "nope"`}, nil},
		{[]string{"la1", "--local"}, []string{`no lost link "la1"`}, nil},
		{[]string{"gone"}, []string{"at least one of the flags"}, nil},
		{[]string{"gone", "--local", "--to", "la1"}, []string{"none of the others can be"}, nil},
	} {
		r := s.run("", append([]string{"link", "move-dens"}, c.args...)...)
		if r.err == nil {
			t.Fatalf("move-dens %v did not ask", c.args)
		}
		wantText(t, r.err.Error(), c.want, c.none)
	}
	if len(s.b.moves) != 0 {
		t.Fatalf("moves without a yes: %v", s.b.moves)
	}
	wantText(t, must(t, s.run("", "link", "move-dens", "gone", "--to", "la1", "--yes")).stdout, []string{"gone: 2.", "link la1"}, nil)
	if r := must(t, s.run("", "link", "move-dens", "gone", "--local", "--yes", "--json")); strings.TrimSpace(r.stdout) != "{\n  \"dens\": 2\n}" {
		t.Fatalf("json = %q", r.stdout)
	}
	if strings.Join(s.b.moves, ",") != "gone la1,gone " {
		t.Fatalf("moves %q", s.b.moves)
	}
}

// A running Knoll 0.3.1 does not know lost links: ls and rm work as before, and move-dens says to update it.
func TestLostLinksOldServer(t *testing.T) {
	home := tempDir(t)
	listen := localHubStub(t, home, []string{model.HubFeatureEntrances}, nil)
	r := must(t, runCLIAt(t, home, listen, "", "link", "ls"))
	if !strings.Contains(r.stdout, "l1") || strings.Contains(r.stdout, "Lost") || r.stderr != "" {
		t.Fatalf("ls = %q %q", r.stdout, r.stderr)
	}
	if r := runCLIAt(t, home, listen, "", "link", "rm", "gone"); r.err == nil || !strings.Contains(r.err.Error(), `no link "gone"`) {
		t.Fatalf("rm = %v", r.err)
	}
	if r := must(t, runCLIAt(t, home, listen, "", "link", "rm", "l1", "--yes")); r.stdout != "Removed link l1.\n" || r.stderr != "" {
		t.Fatalf("rm of a link = %q %q", r.stdout, r.stderr)
	}
	must(t, runCLI(t, home, "password1\n", "login", "--relay", relay(t).URL(), "--email", "ann@example.com", "--name", "a"))
	if r := must(t, runCLIAt(t, home, listen, "", "profile", "rm", "a", "--yes")); r.stdout != "Removed profile a.\n" || r.stderr != "" {
		t.Fatalf("profile rm = %q %q", r.stdout, r.stderr)
	}
	for _, args := range [][]string{{"--local"}, {"--local", "--yes"}} {
		if r := runCLIAt(t, home, listen, "", append([]string{"link", "move-dens", "gone"}, args...)...); r.err == nil || !strings.Contains(r.err.Error(), "Run: knoll update") {
			t.Fatalf("move-dens %v = %v", args, r.err)
		}
	}
}

// With a server, rm says when dens of the link stay. It promises a delete at the next start only when the node
// has the proof of the removal, and it gives no cause, because it does not know one.
func TestLinkRmSaysThatDensStay(t *testing.T) {
	s := newSignOut(t)
	const note = "The next start of `knoll serve` deletes them, when the engine that has the containers is in use. If that engine is gone, run `knoll den rm --forget <den>`."
	if r := must(t, s.run("", "link", "rm", "la1", "--yes")); r.stderr != "" {
		t.Fatalf("no den stays, but rm says %q", r.stderr)
	}
	s.b.lost = []model.LostLink{{ID: "la1", Dens: 2, RemovedDens: 2}, {ID: "other", Dens: 9, RemovedDens: 9}}
	r := must(t, s.run("", "link", "rm", "la1", "--yes"))
	wantText(t, r.stderr, []string{"2 dens of link la1", note}, []string{"9", "runtime", "runner"})
	if r.stdout != "Removed link la1.\n" {
		t.Fatalf("stdout %q", r.stdout)
	}
	r = must(t, s.run("", "link", "rm", "la1", "--yes", "--json"))
	wantText(t, r.stderr, []string{note}, nil)
	if strings.TrimSpace(r.stdout) != "{\n  \"removed\": \"la1\"\n}" {
		t.Fatalf("json = %q", r.stdout)
	}
	s.b.lost[0].RemovedDens = 1
	r = must(t, s.run("", "link", "rm", "la1", "--yes"))
	wantText(t, r.stderr, []string{"2 dens of link la1", "next start of `knoll serve` deletes 1 of them, when the engine that has the containers is in use", "knoll den rm --forget", "keeps the others as a lost link"}, nil)
	wantText(t, must(t, s.run("", "link", "ls")).stdout, []string{"la1    2     removed: the next start of `knoll serve` with the engine of the dens deletes 1 of them and keeps the others"}, nil)
	s.b.lost[0].RemovedDens = 0
	r = must(t, s.run("", "link", "rm", "la1", "--yes"))
	wantText(t, r.stderr, []string{"2 dens of link la1", "keeps them as a lost link", "`knoll link rm la1`"}, []string{"next start", "runtime", "runner"})
}

// A sign-out says the same for the links that it removed, not for a link that was lost before.
func TestSignOutSaysThatDensStay(t *testing.T) {
	before := model.LostLink{ID: "older", Dens: 9, RemovedDens: 9}
	for _, c := range []struct {
		args   []string
		stdout string
	}{
		{[]string{"profile", "rm", "a", "--yes"}, "Removed profile a.\n"},
		{[]string{"logout", "--profile", "a", "--yes"}, "Signed out of a.\n"},
		{[]string{"logout", "--profile", "a", "--yes", "--json"}, "{\n  \"signed_out\": [\n    \"a\"\n  ]\n}\n"},
	} {
		s := newSignOut(t)
		s.b.lost = []model.LostLink{before}
		s.onDelete = func(string) {
			s.b.lost = []model.LostLink{{ID: "la1", Dens: 2, RemovedDens: 2}, {ID: "la2", Dens: 1}, before}
		}
		r := must(t, s.run("", c.args...))
		if r.stdout != c.stdout {
			t.Errorf("%v: stdout = %q", c.args, r.stdout)
		}
		wantText(t, r.stderr, []string{"2 dens of link la1", "next start of `knoll serve` deletes them", "1 den of link la2", "keeps it as a lost link", "`knoll link rm la2`"}, []string{"older"})
	}
}

// den ls names the dens of a lost link. It asks the hub for the lost links only when a listed den needs it.
func TestDenLsShowsLostLinks(t *testing.T) {
	s := newSignOut(t)
	team := func(out, den string) string {
		t.Helper()
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, denID(den)+" ") {
				return l
			}
		}
		t.Fatalf("no %s in %q", den, out)
		return ""
	}
	s.b.dens = []model.Den{denOf("", "plain")}
	if out := must(t, s.run("", "den", "ls")).stdout; !strings.Contains(team(out, "plain"), " local ") || s.b.lostReads != 0 {
		t.Fatalf("den ls = %q, %d reads of the lost links", out, s.b.lostReads)
	}
	s.b.dens = append(s.b.dens, denOf("gone", "adrift"), denOf("la1", "linked"))
	before := must(t, s.run("", "den", "ls", "--json")).stdout
	s.b.lost = []model.LostLink{{ID: "gone", Dens: 1}}
	out := must(t, s.run("", "den", "ls")).stdout
	if !strings.Contains(team(out, "adrift"), " lost link ") || !strings.Contains(team(out, "plain"), " local ") || !strings.Contains(team(out, "linked"), " local ") {
		t.Fatalf("den ls = %q", out)
	}
	if s.b.lostReads != 1 {
		t.Fatalf("%d reads of the lost links", s.b.lostReads)
	}
	if after := must(t, s.run("", "den", "ls", "--json")).stdout; after != before || s.b.lostReads != 1 {
		t.Fatalf("--json changed: %q, %q", before, after)
	}
}

// A Knoll 0.3.1 server does not know lost links: den ls works as before.
func TestDenLsOldServer(t *testing.T) {
	home := tempDir(t)
	listen := localHubStub(t, home, []string{model.HubFeatureEntrances}, nil)
	r := must(t, runCLIAt(t, home, listen, "", "den", "ls"))
	if !strings.Contains(r.stdout, "adrift") || !strings.Contains(r.stdout, " local ") || r.stderr != "" {
		t.Fatalf("den ls = %q %q", r.stdout, r.stderr)
	}
}
