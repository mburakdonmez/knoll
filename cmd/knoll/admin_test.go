package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
	relayhost "github.com/mburakdonmez/knoll/internal/relay"
)

// unlink finds the team by id, slug or name, and the node with the lookup rule. A wrong or an
// empty argument removes nothing.
func TestAdminUnlinkFindsTheNode(t *testing.T) {
	home, srv := realRelay(t, false)
	call := func(method, path string, in, out any) {
		t.Helper()
		b, _ := json.Marshal(in)
		rq, _ := http.NewRequest(method, srv.URL+path, bytes.NewReader(b))
		rq.Header.Set("Authorization", "Bearer "+profilesOf(t, home)[0].Session)
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s = %d", method, path, resp.StatusCode)
		}
		if out != nil {
			_ = json.NewDecoder(resp.Body).Decode(out)
		}
	}
	var team model.Team
	call("POST", "/api/v1/teams", model.CreateTeamRequest{Name: "Build Farm"}, &team)
	if team.Slug == "" || team.Slug == team.Name {
		t.Fatalf("team = %+v", team)
	}
	register := func(id, name string) {
		call("POST", "/api/v1/nodes/register", model.RegisterNodeRequest{TeamID: team.ID, NodeID: id, Name: name}, nil)
	}
	unlink := func(team, node string) result {
		return runCLI(t, home, "", "admin", "nodes", "unlink", team, node, "--yes")
	}
	left := func() (ids []string) {
		var nodes []model.NodeSummary
		if err := json.Unmarshal([]byte(must(t, runCLI(t, home, "", "admin", "nodes", "ls", "--json")).stdout), &nodes); err != nil {
			t.Fatal(err)
		}
		for _, n := range nodes {
			ids = append(ids, n.ID)
		}
		return ids
	}

	register(studioID, "studio")
	for _, ref := range []string{team.ID, team.Slug, team.Name} {
		wantFail(t, unlink(ref, ""), "the node argument is empty")
		wantFail(t, unlink(ref, "nope"), `node "nope" not found`)
	}
	wantFail(t, unlink("", "studio"), "the team argument is empty")
	wantFail(t, unlink("nope", "studio"), `"nope"`)
	register("studio", "linux-box")
	for _, ref := range []string{team.ID, team.Slug, team.Name} {
		wantFail(t, unlink(ref, "studio"), studioID+` ("studio")`, `the name "linux-box"`)
	}
	if ids := left(); len(ids) != 2 {
		t.Fatalf("nodes = %v, want both", ids)
	}
	must(t, unlink(team.Slug, "linux-box"))
	must(t, unlink(team.Slug, "studio"))
	if ids := left(); len(ids) != 0 {
		t.Fatalf("nodes = %v, want none", ids)
	}

	// No value selects the node farm. The command asks the relay, so a local hub does not help.
	register("farm", "farm")
	register(studioID, "farm")
	r := unlink(team.Slug, "farm")
	wantFail(t, r, `"farm" (no value selects this node here: give this node or the other one a new name`, studioID+` ("farm")`)
	if strings.Contains(r.err.Error(), "knoll serve") {
		t.Errorf("proposes a local hub: %v", r.err)
	}
}

// realRelay runs a relay with the operator op@example.com and the user
// ann@example.com, and signs the CLI in as the operator. It returns the
// CLI home.
func realRelay(t *testing.T, plans bool) (string, *httptest.Server) {
	t.Helper()
	rl, err := relayhost.New(relayhost.Config{Home: t.TempDir(), OwnerEmail: "op@example.com", Plans: plans,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(rl.Handler())
	srv.Listener.Close()
	srv.Listener = testListener(t)
	srv.Start()
	t.Cleanup(func() {
		srv.Close()
		rl.Close()
	})
	for _, email := range []string{"op@example.com", "ann@example.com"} {
		b, _ := json.Marshal(model.Credentials{Email: email, Password: "password123", SetupCode: rl.SetupCode()})
		resp, err := http.Post(srv.URL+"/api/v1/auth/signup", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("signup %s = %d", email, resp.StatusCode)
		}
	}
	home := tempDir(t)
	must(t, runCLI(t, home, "password123\n", "login", "--relay", srv.URL, "--password", "--email", "op@example.com"))
	return home, srv
}

// testListener listens on a free loopback port in 17000-17999 (the test port range).
func testListener(t *testing.T) net.Listener {
	t.Helper()
	start := rand.IntN(1000)
	for i := range 1000 {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(17000+(start+i)%1000)); err == nil {
			return ln
		}
	}
	t.Fatal("no free port in 17000-17999")
	return nil
}

func TestPlanTextOnlyWithPlansOn(t *testing.T) {
	for _, tt := range []struct {
		name  string
		plans bool
		want  map[string][]string // command -> lines (regexps) it must print
		never []string            // words no command may print
	}{
		{
			name:  "plans off",
			plans: false,
			want: map[string][]string{
				"team ls":      {`(?m)^\s+ID\s+SLUG\s+NAME\s+ROLE\s+MEMBERS\s+NODES\s+DENS$`, `(?m)^\*\s+\S+\s+op-s-team\s+op's team\s+owner\s+1\s+0\s+0$`},
				"team show":    {`(?m)^Members:  1$`, `(?m)^Nodes:    0$`},
				"billing show": {`(?m)^Billing is off on this relay\.$`, `(?m)^Members:  1$`},
				"admin teams":  {`(?m)^ID\s+SLUG\s+NAME\s+OWNERS\s+MEMBERS\s+NODES\s+DENS\s+LIMITS$`, `(?m)\s+op@example\.com\s+1\s+0\s+0\s+default$`},
				"admin usage":  {`(?m)^Teams:   2$`},
			},
			never: []string{"Plan", "PLAN", "SEATS", "paid", "unlimited", "∞", "/"},
		},
		{
			name:  "plans on",
			plans: true,
			want: map[string][]string{
				"team ls":      {`(?m)^\s+ID\s+SLUG\s+NAME\s+ROLE\s+PLAN\s+MEMBERS\s+NODES\s+DENS$`, `(?m)\s+owner\s+free\s+1/2\s+0/3\s+0/5$`},
				"team show":    {`(?m)^Plan:     free$`, `(?m)^Members:  1/2$`},
				"billing show": {`(?m)^Plan:     free$`, `(?m)^Members:  1/2$`},
				"admin teams":  {`(?m)^ID\s+SLUG\s+NAME\s+OWNERS\s+PLAN\s+SEATS\s+MEMBERS\s+NODES\s+DENS\s+LIMITS$`, `(?m)\s+free\s+0\s+1\s+0\s+0\s+default$`},
				"admin usage":  {`(?m)^Teams:   2 \(0 paid, 0 seats\)$`},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home, _ := realRelay(t, tt.plans)
			for command, lines := range tt.want {
				r := must(t, runCLI(t, home, "", strings.Fields(command)...))
				for _, l := range lines {
					if !regexp.MustCompile(l).MatchString(r.stdout) {
						t.Errorf("%s: no line %q in:\n%s", command, l, r.stdout)
					}
				}
				for _, w := range tt.never {
					if strings.Contains(r.stdout, w) {
						t.Errorf("%s prints %q with plans off:\n%s", command, w, r.stdout)
					}
				}
			}
		})
	}
}

func TestAdminCommands(t *testing.T) {
	home, srv := realRelay(t, false)
	run := func(args ...string) result {
		t.Helper()
		return must(t, runCLI(t, home, "", append([]string{"admin"}, args...)...))
	}
	contains := func(r result, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(r.stdout, w) {
				t.Fatalf("no %q in:\n%s", w, r.stdout)
			}
		}
	}
	needsYes := func(args ...string) {
		t.Helper()
		if r := runCLI(t, home, "", append([]string{"admin"}, args...)...); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
			t.Fatalf("%v without --yes = %v", args, r.err)
		}
	}

	for _, args := range [][]string{{"users"}, {"users", "ls"}} {
		r := run(args...)
		if !regexp.MustCompile(`(?m)^ID\s+EMAIL\s+NAME\s+STATE\s+OPERATOR\s+TEAMS\s+LAST SEEN\s+CREATED$`).MatchString(r.stdout) ||
			!regexp.MustCompile(`(?m)\s+op@example\.com\s+-\s+active\s+yes\s+1\s`).MatchString(r.stdout) {
			t.Fatalf("admin %v:\n%s", args, r.stdout)
		}
	}
	r := run("users", "create", "new@example.com", "--name", "New", "--team", "op-s-team", "--role", "manager")
	contains(r, "Added new@example.com", srv.URL+"/login/email?token=we_", "Login link (one use")
	var link model.AdminLoginLink
	r = run("users", "reset", "new@example.com", "--yes", "--json")
	if err := json.Unmarshal([]byte(r.stdout), &link); err != nil || !strings.Contains(link.LoginLink, "token=we_") {
		t.Fatalf("reset --json: %v %s", err, r.stdout)
	}
	needsYes("users", "reset", "new@example.com")

	needsYes("users", "delete", "ann@example.com")
	contains(run("users", "delete", "ann@example.com", "--yes"), "Deleted ann@example.com.")
	if r := runCLI(t, home, "", "admin", "users", "delete", "op@example.com", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), "operator cannot be deleted") {
		t.Fatalf("delete the operator = %v", r.err)
	}

	contains(run("teams", "rename", "op-s-team", "Ops"), "Renamed team op-s-team to Ops.")
	needsYes("teams", "transfer", "op-s-team", "new@example.com")
	contains(run("teams", "transfer", "op-s-team", "new@example.com", "--yes"), "new@example.com is now the owner of team Ops.")
	contains(run("teams"), "new@example.com")
	contains(run("teams", "create", "Data Lab", "--owner", "new@example.com"), "Created team Data Lab (slug data-lab", "owner new@example.com.")
	var created model.AdminTeam
	r = run("teams", "create", "Mine", "--slug", "mine-x", "--json")
	if err := json.Unmarshal([]byte(r.stdout), &created); err != nil || created.Slug != "mine-x" || len(created.Owners) != 1 || created.Owners[0].Email != "op@example.com" {
		t.Fatalf("teams create --json: %v %s", err, r.stdout)
	}
	if r := runCLI(t, home, "", "admin", "teams", "create", "Again", "--slug", "mine-x"); r.err == nil || !strings.Contains(r.err.Error(), "the slug mine-x is taken") {
		t.Fatalf("duplicate slug = %v", r.err)
	}
	needsYes("teams", "delete", "op-s-team")

	contains(run("signup"), "Signup: open (the --signup flag)")
	contains(run("signup", "set", "closed"), "Signup: closed (set by the operator; the --signup flag is open)")
	contains(run("signup", "get"), "Signup: closed")
	contains(run("signup", "set", "default"), "Signup: open (the --signup flag)")
	if r := runCLI(t, home, "", "admin", "signup", "set", "sometimes"); r.err == nil {
		t.Fatal("bad signup mode accepted")
	}

	contains(run("nodes"), "ID", "TEAM", "LAST SEEN")
	contains(run("nodes", "ls"), "PLATFORM")
	if r := runCLI(t, home, "", "admin", "nodes", "unlink", "op-s-team", "nope", "--yes"); r.err == nil || !strings.Contains(r.err.Error(), `node "nope" not found`) {
		t.Fatalf("unlink unknown node = %v", r.err)
	}
	contains(run("teams", "delete", "op-s-team", "--yes"), "Deleted team op-s-team.")
}
