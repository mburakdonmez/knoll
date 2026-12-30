package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// runCLI executes a fresh knoll command tree with home as KNOLL_HOME and no local hub.
func runCLI(t *testing.T, home, stdin string, args ...string) result {
	t.Helper()
	return runCLIAt(t, home, "127.0.0.1:1", stdin, args...)
}

// runCLIAt is runCLI with a local hub at listen.
func runCLIAt(t *testing.T, home, listen, stdin string, args ...string) result {
	t.Helper()
	return runCLIEnv(t, home, listen, "", stdin, args...)
}

// runCLIEnv is runCLIAt with KNOLL_PROFILE.
func runCLIEnv(t *testing.T, home, listen, profile, stdin string, args ...string) result {
	t.Helper()
	return runCLIInput(t, home, listen, profile, strings.NewReader(stdin), args...)
}

// runCLIInput is runCLIEnv with any reader as stdin.
func runCLIInput(t *testing.T, home, listen, profile string, stdin io.Reader, args ...string) result {
	t.Helper()
	return runCLIContext(t, t.Context(), home, listen, profile, stdin, args...)
}

// runCLIContext is runCLIInput with a context: its end is that of the context of main.
func runCLIContext(t *testing.T, ctx context.Context, home, listen, profile string, stdin io.Reader, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if in, ok := stdin.(*interruptedInput); ok {
		catchInterrupts(t)
		in.interrupt = func() { interruptSelf(t) }
	}
	for k, v := range map[string]string{"KNOLL_HOME": home, "KNOLL_TOKEN": "", "KNOLL_PROFILE": profile, "KNOLL_PASSWORD": "", "KNOLL_LISTEN": listen} {
		t.Setenv(k, v)
	}
	cli = clientFlags{}
	lineReaders = map[io.Reader]*bufio.Reader{}
	var res result
	exit = func(code int) { res.code = code }
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	addGlobalFlags(root)
	root.AddCommand(clientCommands()...)
	root.AddCommand(fsCommand())
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(stdin)
	root.SetArgs(args)
	res.err = root.ExecuteContext(ctx)
	res.stdout, res.stderr = out.String(), errOut.String()
	return res
}

// interruptedInput is a terminal where the user presses Ctrl-C at a question and types nothing: the
// read blocks on. After 3 s it gives an answer, so that a command that waits for it does not hang the test.
type interruptedInput struct {
	interrupt context.CancelFunc
	answered  atomic.Bool
}

func (in *interruptedInput) Read(p []byte) (int, error) {
	in.interrupt()
	time.Sleep(3 * time.Second)
	in.answered.Store(true)
	return copy(p, "1\n"), nil
}

func must(t *testing.T, r result) result {
	t.Helper()
	if r.err != nil {
		t.Fatalf("command failed: %v\nstdout: %s\nstderr: %s", r.err, r.stdout, r.stderr)
	}
	return r
}

func relay(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	hub.AddUser("bob@example.com", "password2")
	return hub
}

func profilesOf(t *testing.T, home string) []profiles.Entry {
	t.Helper()
	s, _ := profiles.Open(home)
	l, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLoginPasswordTeamsInvitesGroupsRules(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	r := must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--password", "--email", "ann@example.com"))
	if !strings.Contains(r.stdout, "Signed in to "+hub.URL()+" as ann@example.com") {
		t.Fatalf("login output: %s", r.stdout)
	}
	ps := profilesOf(t, home)
	if len(ps) != 1 || !ps[0].Current || !strings.HasPrefix(ps[0].Session, "ws_") || ps[0].Team == "" {
		t.Fatalf("profile = %+v", ps)
	}
	r = must(t, runCLI(t, home, "", "profile", "ls", "--json"))
	if strings.Contains(r.stdout, "ws_") || strings.Contains(r.stdout, `"session"`) {
		t.Fatalf("profile ls printed the session: %s", r.stdout)
	}

	must(t, runCLI(t, home, "", "team", "create", "Ops", "--slug", "ops", "--use"))
	if p := profilesOf(t, home)[0]; p.Team == ps[0].Team {
		t.Fatal("team create --use did not change the profile team")
	}
	r = must(t, runCLI(t, home, "", "team", "ls"))
	if !regexp.MustCompile(`(?m)^\*\s+\S+\s+ops\s+Ops\s+owner`).MatchString(r.stdout) {
		t.Fatalf("team ls does not mark ops: %s", r.stdout)
	}

	r = must(t, runCLI(t, home, "", "invite", "create", "--email", "carl@example.com", "--role", "viewer"))
	if !strings.Contains(r.stdout, "Invite link: "+hub.URL()+"/invite/") {
		t.Fatalf("invite output: %s", r.stdout)
	}
	r = runCLI(t, home, "", "invite", "create", "--email", "dora@example.com")
	if r.err == nil || !strings.Contains(r.err.Error(), "allows 2 members") || !strings.Contains(r.err.Error(), "quota_exceeded") {
		t.Fatalf("invite past the plan = %v", r.err)
	}

	must(t, runCLI(t, home, "", "group", "create", "ops-people", "--member", "ann@example.com"))
	r = must(t, runCLI(t, home, "", "rule", "add", "--subject", "group:ops-people", "--resource", "den-tag:prod", "--allow", "view,use", "--note", "prod access"))
	if !strings.Contains(r.stdout, "allow group:ops-people view,use on den-tag:prod") {
		t.Fatalf("rule add output: %s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "rule", "add", "--subject", "role:member", "--resource", "nodes:*", "--deny", "create"))
	teamID := profilesOf(t, home)[0].Team
	rules := hub.Rules(teamID)
	if len(rules) != 2 || !strings.HasPrefix(rules[0].Subject, "group:g") || rules[1].Effect != "deny" || rules[1].Subject != "role:member" {
		t.Fatalf("rules = %+v", rules)
	}
	r = must(t, runCLI(t, home, "", "rule", "ls"))
	if !strings.Contains(r.stdout, "group:ops-people") || !strings.Contains(r.stdout, "prod access") {
		t.Fatalf("rule ls is not readable: %s", r.stdout)
	}
	for _, bad := range [][]string{
		{"--subject", "group:nope", "--resource", "nodes:*", "--allow", "view"},
		{"--subject", "everyone", "--resource", "nodes:x", "--allow", "view"},
		{"--subject", "everyone", "--resource", "nodes:*", "--allow", "fly"},
		{"--subject", "everyone", "--resource", "nodes:*", "--allow", "view", "--deny", "use"},
	} {
		if r := runCLI(t, home, "", append([]string{"rule", "add"}, bad...)...); r.err == nil {
			t.Errorf("rule add %v accepted", bad)
		}
	}
	must(t, runCLI(t, home, "", "rule", "rm", rules[1].ID))
	if len(hub.Rules(teamID)) != 1 {
		t.Fatal("rule rm did not remove")
	}
	r = must(t, runCLI(t, home, "", "member", "ls"))
	if !strings.Contains(r.stdout, "ann@example.com") || !strings.Contains(r.stdout, "ops-people") {
		t.Fatalf("member ls: %s", r.stdout)
	}
}

func TestLoginNeedsAFormWithoutTerminal(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	if r := runCLI(t, home, "", "login", "--relay", hub.URL()); r.err == nil || !strings.Contains(r.err.Error(), "choose a login form") {
		t.Fatalf("no form = %v", r.err)
	}
	if r := runCLI(t, home, "", "login", "--password", "--email", "a@b"); r.err == nil || !strings.Contains(r.err.Error(), "--relay is required") {
		t.Fatalf("no relay = %v", r.err)
	}
	if r := runCLI(t, home, "", "login", "--relay", "http://relay.example.com", "--device"); r.err == nil || !strings.Contains(r.err.Error(), "plain http") {
		t.Fatalf("http relay = %v", r.err)
	}
	if r := runCLI(t, home, "", "login", "--relay", hub.URL(), "--device", "--token", "wl_x"); r.err == nil || !strings.Contains(r.err.Error(), "choose one login form") {
		t.Fatalf("two forms = %v", r.err)
	}
	if r := runCLI(t, home, "wrong\n", "login", "--relay", hub.URL(), "--email", "ann@example.com"); r.err == nil || !strings.Contains(r.err.Error(), "wrong email or password") {
		t.Fatalf("wrong password = %v", r.err)
	}
	if len(profilesOf(t, home)) != 0 {
		t.Fatal("a failed login saved a profile")
	}
}

func TestLoginDevice(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	go func() {
		for range 100 {
			if codes := hub.PendingDeviceCodes(); len(codes) > 0 {
				_ = hub.ApproveDevice(codes[0], "bob@example.com", true)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	r := must(t, runCLI(t, home, "", "login", "--relay", hub.URL(), "--device", "--name", "bob"))
	if !strings.Contains(r.stderr, hub.URL()+"/device?code=ABCD-") || !strings.Contains(r.stderr, "shows the code ABCD-") {
		t.Fatalf("device prompt: %s", r.stderr)
	}
	if ps := profilesOf(t, home); len(ps) != 1 || ps[0].Name != "bob" || ps[0].User.Email != "bob@example.com" {
		t.Fatalf("profiles = %+v", ps)
	}
}

func TestLoginTokenAndAPIToken(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--email", "ann@example.com"))
	r := must(t, runCLI(t, home, "", "login-token", "create", "--json"))
	var lt struct{ Token, Command string }
	if err := json.Unmarshal([]byte(r.stdout), &lt); err != nil || !strings.HasPrefix(lt.Token, "wl_") || lt.Command != "knoll login --relay "+hub.URL()+" --token "+lt.Token {
		t.Fatalf("login-token create = %s %v", r.stdout, err)
	}
	other := tempDir(t)
	must(t, runCLI(t, other, "", "login", "--relay", hub.URL(), "--token", lt.Token))
	if r := runCLI(t, tempDir(t), "", "login", "--relay", hub.URL(), "--token", lt.Token); r.err == nil || !strings.Contains(r.err.Error(), "not valid or was used") {
		t.Fatalf("second use of a login token = %v", r.err)
	}
	if r := runCLI(t, tempDir(t), "", "login", "--relay", hub.URL(), "--token", "wt_abc"); r.err == nil || !strings.Contains(r.err.Error(), "--api-token") {
		t.Fatalf("API token passed as --token = %v", r.err)
	}

	r = must(t, runCLI(t, home, "", "token", "create", "ci", "--json"))
	var tok model.APIToken
	if err := json.Unmarshal([]byte(r.stdout), &tok); err != nil || !strings.HasPrefix(tok.Token, "wt_") || tok.TeamID == "" {
		t.Fatalf("token create = %s", r.stdout)
	}
	ci := tempDir(t)
	must(t, runCLI(t, ci, "", "login", "--relay", hub.URL(), "--api-token", tok.Token, "--name", "ci"))
	r = must(t, runCLI(t, ci, "", "team", "ls", "--json"))
	if !strings.Contains(r.stdout, tok.TeamID) {
		t.Fatalf("API token profile cannot list teams: %s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "token", "ls"))
	if !strings.Contains(r.stdout, "ci") || strings.Contains(r.stdout, tok.Token) {
		t.Fatalf("token ls: %s", r.stdout)
	}
	must(t, runCLI(t, home, "", "token", "rm", tok.ID))
	if r := runCLI(t, ci, "", "team", "ls"); r.err == nil || !strings.Contains(r.err.Error(), "unauthorized") {
		t.Fatalf("revoked token still works: %v", r.err)
	}
}

func TestForbiddenForViewerAndTeamFlag(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--email", "ann@example.com"))
	must(t, runCLI(t, home, "", "team", "create", "Shared", "--slug", "shared"))
	r := must(t, runCLI(t, home, "", "team", "show", "shared", "--json"))
	var tm model.Team
	if err := json.Unmarshal([]byte(r.stdout), &tm); err != nil {
		t.Fatal(err)
	}
	teamID := tm.ID
	hub.AddMember(teamID, "bob@example.com", model.RoleViewer)

	bob := tempDir(t)
	must(t, runCLI(t, bob, "password2\n", "login", "--relay", hub.URL(), "--email", "bob@example.com"))
	r = runCLI(t, bob, "", "--team", "shared", "rule", "add", "--subject", "everyone", "--resource", "nodes:*", "--allow", "view")
	if r.err == nil || !strings.Contains(r.err.Error(), "does not allow this (forbidden)") {
		t.Fatalf("viewer rule add = %v", r.err)
	}
	r = runCLI(t, bob, "", "--team", "shared", "pair")
	if r.err == nil || !strings.Contains(r.err.Error(), "forbidden") {
		t.Fatalf("viewer pair = %v", r.err)
	}
	must(t, runCLI(t, bob, "", "team", "use", "shared"))
	r = must(t, runCLI(t, bob, "", "billing", "show"))
	if !strings.Contains(r.stdout, "Only the team owner") {
		t.Fatalf("billing show for a viewer: %s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "--team", "shared", "pair"))
	if !regexp.MustCompile(`knoll link add --relay \S+ --code PAIR-\d+`).MatchString(r.stdout) {
		t.Fatalf("pair output: %s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "--team", "shared", "billing", "checkout", "--seats", "3"))
	if !strings.Contains(r.stdout, "https://checkout.example/"+teamID+"?seats=3") {
		t.Fatalf("checkout: %s", r.stdout)
	}
	r = must(t, runCLI(t, home, "", "--team", "shared", "member", "role", "bob@example.com", "member"))
	if !strings.Contains(r.stdout, "bob@example.com is now member") {
		t.Fatalf("member role: %s", r.stdout)
	}
}

func TestProfilesSwitchAndLogout(t *testing.T) {
	a, b := relay(t), relay(t)
	a.AddNode(model.NodeSummary{ID: "na", Name: "a-node", Online: true})
	b.AddNode(model.NodeSummary{ID: "nb", Name: "b-node", Online: true})
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", a.URL(), "--email", "ann@example.com", "--name", "a"))
	must(t, runCLI(t, home, "password2\n", "login", "--relay", b.URL(), "--email", "bob@example.com", "--name", "b"))
	nodeName := func(args ...string) string {
		r := must(t, runCLI(t, home, "", append(args, "node", "ls", "--json")...))
		var nodes []model.NodeSummary
		if err := json.Unmarshal([]byte(r.stdout), &nodes); err != nil || len(nodes) != 1 {
			t.Fatalf("node ls = %s", r.stdout)
		}
		return nodes[0].Name
	}
	if got := nodeName(); got != "b-node" {
		t.Fatalf("the last login is current: got %s", got)
	}
	if got := nodeName("--profile", "a"); got != "a-node" {
		t.Fatalf("--profile a: got %s", got)
	}
	t.Setenv("KNOLL_PROFILE", "a")
	must(t, runCLI(t, home, "", "profile", "use", "a"))
	if got := nodeName(); got != "a-node" {
		t.Fatalf("after profile use a: got %s", got)
	}
	must(t, runCLI(t, home, "", "profile", "rename", "a", "alpha"))
	r := must(t, runCLI(t, home, "", "profile", "show"))
	if !strings.Contains(r.stdout, "Profile: alpha (current)") || !strings.Contains(r.stdout, "role owner") {
		t.Fatalf("profile show: %s", r.stdout)
	}
	before := a.SessionCount()
	must(t, runCLI(t, home, "", "logout"))
	if a.SessionCount() != before-1 {
		t.Fatal("logout did not end the session on the relay")
	}
	if ps := profilesOf(t, home); len(ps) != 1 || ps[0].Name != "b" || !ps[0].Current {
		t.Fatalf("after logout: %+v", ps)
	}
	must(t, runCLI(t, home, "", "logout", "--all"))
	if len(profilesOf(t, home)) != 0 || b.SessionCount() != 0 {
		t.Fatal("logout --all left profiles or sessions")
	}
	if r := runCLI(t, home, "", "team", "ls"); r.err == nil || !strings.Contains(r.err.Error(), "knoll login") {
		t.Fatalf("team ls without a profile = %v", r.err)
	}
}

func TestNodeAndDenTags(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--email", "ann@example.com"))
	team := profilesOf(t, home)[0].Team
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: team, Online: true, Tags: []string{"old"}})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})

	r := must(t, runCLI(t, home, "", "node", "tag", "box", "--add", "prod,gpu", "--remove", "old"))
	if !strings.Contains(r.stdout, "tags prod, gpu") {
		t.Fatalf("node tag: %s", r.stdout)
	}
	must(t, runCLI(t, home, "", "node", "rename", "box", "big-box"))
	r = must(t, runCLI(t, home, "", "den", "tag", "dev", "prod"))
	if !strings.Contains(r.stdout, "dev: prod") {
		t.Fatalf("den tag: %s", r.stdout)
	}
	ups := hub.TagUpdates()
	if len(ups) != 3 || *ups[1].Name != "big-box" || (*ups[2].Tags)[0] != "prod" {
		t.Fatalf("tag updates = %+v", ups)
	}
	if r := runCLI(t, home, "", "node", "rm", "big-box"); r.err == nil || !strings.Contains(r.err.Error(), "--yes") {
		t.Fatalf("node rm without --yes = %v", r.err)
	}
	must(t, runCLI(t, home, "", "node", "rm", "big-box", "--yes"))
}
