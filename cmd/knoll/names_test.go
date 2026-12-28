package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
	"github.com/mburakdonmez/knoll/internal/update"
)

// Ids of the nodes and dens in these tests.
const (
	studioID = "1111222233334444"
	boxID    = "5555666677778888"
	webID    = "bbbbbbbbbbbb"
)

// atURL runs a command against hub with --url, as a hub or a relay.
func atURL(t *testing.T, hub *apiclienttest.Hub, args ...string) result {
	t.Helper()
	end := len(args)
	if i := slices.Index(args, "--"); i >= 0 {
		end = i
	}
	return runCLI(t, tempDir(t), "", slices.Insert(slices.Clone(args), end, "--url", hub.URL(), "--token", hub.Token)...)
}

// relayNode is a node in the list of a relay; hubNode is a node of team Ops of profile work in the list of a hub.
func relayListNode(id, name string) model.NodeSummary {
	return model.NodeSummary{ID: id, Ref: id, Name: name, Via: "relay", TeamName: "Ops", Online: true, Version: "0.3.1", APIFeatures: model.NodeFeatures()}
}

func hubListNode(id, name string) model.NodeSummary {
	n := relayListNode(id, name)
	n.Ref, n.Profile, n.TeamID = "work:t1:"+id, "work", "t1"
	return n
}

func localListNode(id, name string) model.NodeSummary {
	n := relayListNode(id, name)
	n.Local, n.Via, n.TeamName = true, "local", ""
	return n
}

func offline(n model.NodeSummary) model.NodeSummary {
	n.Online = false
	return n
}

func shellDen(id, name string) model.Den {
	return model.Den{ID: id, Name: name, Kind: model.KindShell, State: model.StateRunning, Engine: "docker"}
}

func wantFail(t *testing.T, r result, parts ...string) {
	t.Helper()
	text := r.stderr
	if r.err != nil {
		text += r.err.Error()
	}
	if r.err == nil {
		t.Errorf("no error, want one with %q; output %q", parts, r.stdout)
		return
	}
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("error %q does not have %q", text, p)
		}
	}
}

// wrongIDs is a list of a relay before 0.3.2 with a node that has the id "studio" and a den
// that has the id "dev". The node studio has the den dev.
func wrongIDs(t *testing.T) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(studioID, "studio"))
	hub.AddNode(relayListNode("studio", "linux-box"))
	hub.AddDen(studioID, shellDen(devID, "dev"))
	hub.AddDen("studio", shellDen("dev", "x"))
	return hub
}

// The format check: a den whose id is no den id does not answer to it.
func TestDenWithAWrongIDIsNotUsed(t *testing.T) {
	hub := wrongIDs(t)
	must(t, run(t, hub, "", "rm", "dev"))
	wantCalls(t, hub, "delete "+devID)

	hub = wrongIDs(t)
	src := filepath.Join(tempDir(t), "report.txt")
	if err := os.WriteFile(src, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t, run(t, hub, "", "cp", src, "dev:/tmp/report.txt"))
	if _, ok := hub.File(studioID, devID, "/tmp/report.txt"); !ok {
		t.Error("cp did not write to the den dev")
	}
	if _, ok := hub.File("studio", "dev", "/tmp/report.txt"); ok {
		t.Error("cp wrote to the den with the id dev")
	}
	wantFail(t, run(t, hub, "", "rm", "x"), `den "x" not found`, "not valid")

	r := must(t, run(t, hub, "", "ls"))
	if n := strings.Count(r.stdout, "\n"); n != 2 || !strings.Contains(r.stdout, devID) {
		t.Errorf("ls has %d lines, want the header and dev:\n%s", n, r.stdout)
	}
	if !strings.Contains(r.stderr, "node linux-box (studio): the node sent a den with an id or a name that is not valid") {
		t.Errorf("ls stderr = %q", r.stderr)
	}
}

// The name of a den is a file name on this machine for screenshot and export.
func TestDenNameIsNoPath(t *testing.T) {
	for _, args := range [][]string{{"den", "screenshot", devID}, {"den", "export", devID, "--yes"}, {"den", "activity", "export", devID}} {
		root := tempDir(t)
		cwd := filepath.Join(root, "work")
		if err := os.Mkdir(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)
		hub := apiclienttest.New(t, "tok")
		hub.AddNode(relayListNode(studioID, "studio"))
		b := shellDen(devID, "../outside")
		b.Kind = model.KindDesktop
		hub.AddDen(studioID, b)
		wantFail(t, atURL(t, hub, args...), "not valid")
		if files, _ := filepath.Glob(filepath.Join(root, "outside*")); len(files) > 0 {
			t.Errorf("%v wrote %v", args, files)
		}
	}
}

// A node id is a choice of the owner of the node. It does not win over the name of another node.
func TestNodeNameEqualToAnotherID(t *testing.T) {
	const both = `the name "linux-box"` // the id of that node is no choice: it does not select it
	for _, args := range [][]string{
		{"den", "rm", "dev", "--node", "studio"},
		{"den", "clone", "dev", "--node", studioID, "--to", "studio", "--yes"},
		{"den", "create", "--kind", "shell", "--node", "studio"},
		{"node", "tag", "studio", "prod"},
		{"node", "rm", "studio", "--yes"},
		{"image", "ls", "--node", "studio"},
	} {
		r := atURL(t, wrongIDs(t), args...)
		wantFail(t, r, "studio", studioID+` ("studio")`, both)
		if r.err != nil && strings.Contains(r.err.Error(), `studio ("linux-box")`) {
			t.Errorf("%v proposes a ref that does not work: %v", args, r.err)
		}
	}
	must(t, atURL(t, wrongIDs(t), "den", "ls", "--node", "linux-box"))
	hub := wrongIDs(t)
	must(t, atURL(t, hub, "den", "stop", "dev", "--node", studioID))
	wantCalls(t, hub, "stop "+devID)
}

// The same for the resource of a permission rule.
func TestRuleNodeNameEqualToAnotherID(t *testing.T) {
	hub := relay(t)
	home := tempDir(t)
	must(t, runCLI(t, home, "password1\n", "login", "--relay", hub.URL(), "--email", "ann@example.com"))
	team := profilesOf(t, home)[0].Team
	for _, n := range []model.NodeSummary{relayListNode(studioID, "studio"), relayListNode("studio", "linux-box")} {
		n.TeamID = team
		hub.AddNode(n)
	}
	hub.AddDen(studioID, shellDen(devID, "dev"))
	add := func(resource string) result {
		return runCLI(t, home, "", "rule", "add", "--subject", "everyone", "--resource", resource, "--deny", "use")
	}
	wantFail(t, add("node:studio"), studioID+` ("studio")`, `the name "linux-box"`)
	wantFail(t, add("den:studio/dev"), studioID+` ("studio")`, `the name "linux-box"`)
	must(t, add("node:"+studioID))
	must(t, add("den:"+studioID+"/dev"))
	rules := hub.Rules(team)
	if len(rules) != 2 || rules[0].Resource != "node:"+studioID || rules[1].Resource != "den:"+studioID+"/"+devID {
		t.Errorf("rules = %+v", rules)
	}
}

// A text that is an id on one node and a name on another one selects no den.
func TestDenNameWithTheFormOfAnID(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(studioID, "studio"))
	hub.AddNode(relayListNode(boxID, "linux-box"))
	hub.AddDen(studioID, shellDen(devID, "dev"))
	hub.AddDen(boxID, shellDen(webID, devID))
	r := run(t, hub, "", "rm", devID)
	wantFail(t, r, `"dev" (`+devID+") on node "+studioID+` ("studio")`, `"`+devID+`" (`+webID+") on node "+boxID+` ("linux-box")`, "--node <ref>")
	if strings.Contains(r.stderr, "or use the den id") {
		t.Errorf("the den id does not help here: %s", r.stderr)
	}
	must(t, run(t, hub, "", "rm", devID, "--node", boxID))
	must(t, run(t, hub, "", "rm", devID, "--node", studioID))
	wantCalls(t, hub, "delete "+webID, "delete "+devID)

	// One node decides alone: id before name.
	hub = apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(studioID, "studio"))
	hub.AddDen(studioID, shellDen(webID, devID))
	hub.AddDen(studioID, shellDen(devID, "dev"))
	must(t, run(t, hub, "", "rm", devID))
	wantCalls(t, hub, "delete "+devID)
}

// The dens and nodes of the tests of the guard: dev on another node, web on this machine.
// job is a --rm den on the other node.
func guardHub(t *testing.T, more ...model.NodeSummary) *apiclienttest.Hub {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(localListNode("2222333344445555", "laptop"))
	hub.AddNode(hubListNode(boxID, "linux-box"))
	for _, n := range more {
		hub.AddNode(n)
	}
	dev := shellDen(devID, "dev")
	dev.Kind = model.KindDesktop
	hub.AddDen(boxID, dev)
	hub.AddDen("2222333344445555", shellDen(webID, "web"))
	job := shellDen("cccccccccccc", "job")
	job.DeleteOnStop = true
	hub.AddDen(boxID, job)
	hub.SetFile(boxID, devID, "/tmp/f", []byte("x"))
	return hub
}

// Commands that send or destroy, and the others. DEN is the den, FILE a file on this machine.
var (
	refusedCommands = []string{
		"den rm DEN", "den rm --forget DEN", "den set DEN --rm", "den export DEN --yes -o OUT", "den clone DEN --yes", "fs rm DEN:/tmp/f", "fs mv DEN:/tmp/f DEN:/tmp/g",
		"den activity delete DEN --confirm dev", "den record rm DEN rec_1 --yes", "den ports rm DEN 80",
		"den cp FILE DEN:/tmp/new", "fs cp FILE DEN:/tmp/new", "den exec DEN -- true", "den shell DEN", "den input DEN type hello", "den input DEN keys Return",
		"den secret DEN db --file", "den secrets DEN --clear", "den secrets DEN --secret-env A=db", "den forward DEN 80", "den expose DEN 80 --route r",
		"den ports enable DEN 80", "den ports url DEN 80", "den tag DEN prod", "den export DEN --live -o OUT", "den clone DEN --live --yes",
	}
	warnedCommands = []string{
		"den start DEN", "den stop DEN", "den restart DEN", "den set DEN --rm=false", "den logs DEN", "den stats DEN", "den tag DEN", "den secrets DEN",
		"den activity DEN", "den activity status DEN", "den ports DEN", "den ports disable DEN 80", "den record ls DEN", "den record DEN", "den screenshot DEN -o OUT",
		"den input DEN click 1 1", "den clone DEN --dry-run", "den cp DEN:/tmp/f -", "fs ls DEN:/tmp", "fs stat DEN:/tmp/f", "fs du DEN:/tmp", "fs mkdir DEN:/tmp/d",
		"fs chmod 644 DEN:/tmp/f",
	}
)

func command(t *testing.T, line, den string) []string {
	file := filepath.Join(tempDir(t), "file.txt")
	if err := os.WriteFile(file, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(line)
	for i := range args {
		args[i] = strings.NewReplacer("DEN", den, "FILE", file, "OUT", filepath.Join(filepath.Dir(file), "out")).Replace(args[i])
	}
	return args
}

const refusal = "did not answer and can have a den with the same name"

// While a node is offline, a name on another node is not enough to send or destroy. Other commands
// warn. The id and --node with the ref always work, with no word about the offline node.
func TestNameWhileANodeIsOffline(t *testing.T) {
	const hint = "give the den id " + devID + " or --node work:t1:" + boxID
	hub := func() *apiclienttest.Hub { return guardHub(t, offline(hubListNode(studioID, "studio"))) }
	for _, line := range refusedCommands {
		t.Run(line, func(t *testing.T) {
			h := hub()
			r := atURL(t, h, command(t, line, "dev")...)
			wantFail(t, r, refusal, "node work:t1:"+studioID+` ("studio"): offline`, hint)
			if len(h.DenCalls()) > 0 || len(h.Execs()) > 0 || len(h.Inputs()) > 0 || len(h.PortRequests()) > 0 || len(h.CloneRequests()) > 0 || len(h.TagUpdates()) > 0 {
				t.Error("the command changed something")
			}
		})
	}
	for _, line := range warnedCommands {
		t.Run(line, func(t *testing.T) {
			r := atURL(t, hub(), command(t, line, "dev")...)
			if r.err != nil && strings.Contains(r.err.Error(), refusal) {
				t.Errorf("refused: %v", r.err)
			}
			if !strings.HasPrefix(r.stderr, "Warning: this command uses ") || !strings.Contains(r.stderr, refusal) || !strings.Contains(r.stderr, `("studio"): offline`) || !strings.Contains(r.stderr, devID) {
				t.Errorf("stderr = %q, want a warning that names the node and the den", r.stderr)
			}
			if strings.Contains(r.stdout, "Warning") {
				t.Errorf("the warning is on stdout: %q", r.stdout)
			}
		})
	}
	for _, line := range []string{"den rm DEN", "den exec DEN -- true", "den cp FILE DEN:/tmp/new", "den stop DEN", "den logs DEN"} {
		for name, extra := range map[string][]string{devID: nil, "dev": {"--node", "work:t1:" + boxID}} {
			args := command(t, line, name)
			if extra != nil {
				args = slices.Insert(args, 2, extra...)
			}
			if r := atURL(t, hub(), args...); r.err != nil || strings.Contains(r.stderr, "did not answer") {
				t.Errorf("%v: %v, stderr %q", args, r.err, r.stderr)
			}
		}
	}
}

// A stop of a --rm den destroys it.
func TestStopOfARmDenWhileANodeIsOffline(t *testing.T) {
	hub := guardHub(t, offline(hubListNode(studioID, "studio")))
	wantFail(t, atURL(t, hub, "den", "stop", "job", "--yes"), refusal)
	r := atURL(t, hub, "den", "stop", "dev", "job", "--yes")
	wantFail(t, r, "could not stop job", "Warning: ")
	wantCalls(t, hub, "stop "+devID)
	must(t, atURL(t, hub, "den", "stop", "cccccccccccc", "--yes"))
}

// A restart that fails deletes a --rm den, so it has the rule of a stop.
func TestRestartOfARmDenWhileANodeIsOffline(t *testing.T) {
	hub := guardHub(t, offline(hubListNode(studioID, "studio")))
	wantFail(t, atURL(t, hub, "den", "restart", "job"), "give the den id cccccccccccc or --node work:t1:"+boxID, refusal)
	wantFail(t, atURL(t, hub, "den", "restart", "dev", "job"), "could not restart job", "Warning: ")
	wantCalls(t, hub, "restart "+devID)
	must(t, atURL(t, hub, "den", "restart", "cccccccccccc"))
	must(t, atURL(t, hub, "den", "restart", "job", "--node", "work:t1:"+boxID))
}

// A den on this machine gets data with a warning. A command that destroys needs more than its name.
func TestNameOnThisMachineWhileANodeIsOffline(t *testing.T) {
	hub := guardHub(t, offline(hubListNode(studioID, "studio")))
	r := atURL(t, hub, "den", "exec", "web", "--", "true")
	if r.err != nil || !strings.Contains(r.stderr, "Warning: this command uses ") || !strings.Contains(r.stderr, refusal) || len(hub.Execs()) != 1 {
		t.Errorf("exec = %+v", r)
	}
	wantFail(t, atURL(t, hub, "den", "rm", "web"), refusal, "--node 2222333344445555")
	wantCalls(t, hub)
}

// A relay that is down is a missing node too: a hub since 0.3.2 tells it, and an older one has the
// profile as not valid. The name of a node in --node has the same rule, but its ref does not.
func TestNameWhileARelayIsDown(t *testing.T) {
	for name, down := range map[string]struct {
		set  func(*apiclienttest.Hub)
		what string
	}{
		"hub 0.3.1": {func(h *apiclienttest.Hub) {
			h.SetProfiles(model.Profile{Name: "work", Valid: true}, model.Profile{Name: "home", Valid: false})
		}, `profile "home": its relay did not answer, or its session is not valid`},
		"hub 0.3.2, a relay": {func(h *apiclienttest.Hub) {
			h.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
		}, `profile "home": its relay did not answer, or its session is not valid`},
		"hub 0.3.2, a team": {func(h *apiclienttest.Hub) {
			h.SetMissing(model.MissingNodes{Ref: "work:t2", Profile: "work", TeamID: "t2", TeamName: "Lab", Error: "timeout"})
		}, `team "Lab" of profile "work": the relay did not give its node list`},
	} {
		t.Run(name, func(t *testing.T) {
			hub := guardHub(t)
			down.set(hub)
			wantFail(t, atURL(t, hub, "den", "rm", "dev"), refusal, down.what)
			wantFail(t, atURL(t, hub, "den", "rm", "dev", "--node", "linux-box"), "did not answer", down.what, "--node work:t1:"+boxID)
			wantFail(t, atURL(t, hub, "node", "rm", "linux-box", "--yes"), "did not answer", down.what, "work:t1:"+boxID)
			wantFail(t, atURL(t, hub, "den", "create", "--kind", "shell", "--node", "linux-box"), "did not answer", down.what)
			if r := atURL(t, hub, "den", "logs", "dev", "--node", "linux-box"); r.err != nil || !strings.Contains(r.stderr, "Warning: ") || !strings.Contains(r.stderr, down.what) {
				t.Errorf("logs = %+v", r)
			}
			wantCalls(t, hub)
			for _, args := range [][]string{{"den", "stop", devID}, {"den", "stop", "dev", "--node", "work:t1:" + boxID}, {"den", "stop", devID, "--node", "linux-box"}} {
				if r := atURL(t, hub, args...); r.err != nil || r.stderr != "" {
					t.Errorf("%v: %v, stderr %q", args, r.err, r.stderr)
				}
			}
		})
	}
}

// With a complete list nothing changes: no warning, no refusal, no other JSON.
func TestNameWithACompleteList(t *testing.T) {
	for name, set := range map[string]func(*apiclienttest.Hub){
		"hub 0.3.1": func(h *apiclienttest.Hub) { h.SetProfiles(model.Profile{Name: "work", Valid: true}) },
		"hub 0.3.2": func(h *apiclienttest.Hub) { h.SetMissing() },
		"relay":     func(h *apiclienttest.Hub) {},
	} {
		hub := guardHub(t)
		set(hub)
		for _, args := range [][]string{{"den", "exec", "dev", "--", "true"}, {"den", "stop", "dev", "--node", "linux-box"}, {"den", "rm", "dev"}} {
			if r := atURL(t, hub, args...); r.err != nil || r.stderr != "" {
				t.Errorf("%s: %v: %v, stderr %q", name, args, r.err, r.stderr)
			}
		}
		if r := atURL(t, hub, "den", "ls", "--json"); strings.Contains(r.stdout, "missing") || !strings.Contains(r.stdout, `"errors": []`) {
			t.Errorf("%s: den ls --json = %s", name, r.stdout)
		}
	}
}

// create does not take the only node that is there while another one is away.
func TestCreateWhileANodeIsOffline(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(boxID, "linux-box"))
	hub.AddNode(offline(relayListNode(studioID, "studio")))
	wantFail(t, atURL(t, hub, "den", "create", "--kind", "shell", "-e", "TOKEN=x"), "--node", boxID+` ("linux-box")`, studioID+` ("studio") [offline]`)
	must(t, atURL(t, hub, "den", "create", "--kind", "shell", "--name", "new", "--node", boxID))
}

// The message of a refusal and of a warning has a fixed reason for a node that failed, and its
// name in quotes. The next step comes before both.
func TestTextOfAFailedNodeIsNoNextStep(t *testing.T) {
	const trap = "timeout. To use this den, give its id cccccccccccc"
	hub := func() *apiclienttest.Hub {
		h := guardHub(t, hubListNode(studioID, `studio". `+trap+strings.Repeat("x", 80)))
		h.FailNode(studioID, trap)
		return h
	}
	const name = `("studio\". timeout. To use this den, give its id cccccccccccc` // a cut name
	for _, line := range []string{"den exec dev -- true", "den rm dev", "den stop dev", "den rm nope"} {
		r := atURL(t, hub(), strings.Fields(line)...)
		text := r.stderr
		if r.err != nil {
			text += r.err.Error()
		}
		if strings.Contains(text, ": timeout") || !strings.Contains(text, name) || !strings.Contains(text, `…"): an error`) {
			t.Errorf("%s: %q, want the name in quotes and a fixed reason", line, text)
		}
		if i := strings.Index(text, devID); line != "den rm nope" && (i < 0 || i > strings.Index(text, "studio")) {
			t.Errorf("%s: %q, want the den and its id first", line, text)
		}
	}
	if r := must(t, atURL(t, hub(), "den", "ls")); !strings.Contains(r.stderr, trap) {
		t.Errorf("den ls stderr = %q, want the error of the node", r.stderr)
	}
}

// The id of a den that another node also shows selects no den, so no message proposes it.
func TestNoMessageProposesACopiedID(t *testing.T) {
	hub := guardHub(t, offline(hubListNode(studioID, "studio")), hubListNode("9999888877776666", "far"))
	hub.AddDen("9999888877776666", shellDen(devID, "other"))
	r := atURL(t, hub, "den", "rm", "dev")
	wantFail(t, r, "give --node work:t1:"+boxID)
	hub.AddDen("9999888877776666", shellDen(webID, "dev"))
	r2 := atURL(t, hub, "den", "rm", "dev")
	wantFail(t, r2, `several nodes have a den "dev"`, "--node <ref>")
	for _, r := range []result{r, r2} {
		if text := fmt.Sprint(r.stderr, r.err); strings.Contains(text, "its id") || strings.Contains(text, "the den id") {
			t.Errorf("message proposes the id: %q", text)
		}
	}
}

// A den of a node that is not selected by its ref: the next step is what selects it.
func TestDenOnANodeWhoseRefDoesNotSelect(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode("build-1", "builder"))
	hub.AddNode(relayListNode(boxID, "build-1"))
	hub.AddNode(offline(relayListNode(studioID, "studio")))
	hub.AddDen("build-1", shellDen(devID, "dev"))
	r := atURL(t, hub, "den", "rm", "dev")
	wantFail(t, r, "give the den id "+devID+" or --node builder")
	if text := fmt.Sprint(r.stderr, r.err); strings.Contains(text, "--node build-1") {
		t.Errorf("proposes a ref that does not work: %q", text)
	}
	must(t, atURL(t, hub, "den", "rm", "dev", "--node", "builder"))
}

// A den that is in no list is not found, also when a profile is missing. "unavailable" is only
// for nodes that did not answer.
func TestNotFoundWhileAProfileIsMissing(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(localListNode("2222333344445555", "laptop"))
	hub.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
	wantFail(t, atURL(t, hub, "den", "rm", "nope"), `den "nope" not found`, `profile "home"`, "(not_found)")

	hub = apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(boxID, "linux-box"))
	hub.AddDen(boxID, shellDen("dev", "x"))
	wantFail(t, atURL(t, hub, "den", "rm", "nope"), `den "nope" not found`, "not valid", "(not_found)")

	hub = apiclienttest.New(t, "tok")
	hub.AddNode(offline(relayListNode(boxID, "linux-box")))
	wantFail(t, atURL(t, hub, "den", "rm", "nope"), "offline", "(unavailable)")
}

func TestDenLsNamesAProfile(t *testing.T) {
	hub := guardHub(t)
	hub.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
	if r := must(t, atURL(t, hub, "den", "ls")); r.stderr != "profile home: session expired\n" {
		t.Errorf("stderr = %q", r.stderr)
	}
}

// An empty argument is not "no --node", which can mean the only node.
func TestEmptyNodeArgument(t *testing.T) {
	for _, args := range [][]string{
		{"node", "rm", "", "--yes"}, {"node", "tag", " ", "prod"}, {"node", "rename", "", "new"}, {"node", "folders", "ls", ""}, {"node", "upgrade", "", "--yes"}, {"node", "stats", ""},
	} {
		hub := apiclienttest.New(t, "tok")
		hub.AddNode(relayListNode(boxID, "linux-box"))
		wantFail(t, atURL(t, hub, args...), "the node argument is empty")
	}
	w, _ := secretCLI(t)
	wantFail(t, w("", "rule", "add", "--subject", "everyone", "--resource", "node:", "--deny", "use"), "the node argument is empty")
}

// Our own line breaks stay in the output. A line break of others does not.
func TestOwnLineBreaksStay(t *testing.T) {
	shown := func(err error) string {
		var b strings.Builder
		printError(&b, err)
		return b.String()
	}
	const typo = "unknown command \"dne\" for \"knoll\"\n\nDid you mean this?\n\tden\n"
	args := []string{"dne"}
	_, _, err := rootCmd.Find(args)
	if got := shown(commandError(rootCmd, args, err)); got != "knoll: "+typo+"\n" {
		t.Errorf("unknown command = %q", got)
	}
	if got := shown(commandError(rootCmd, []string{"den", "ls"}, errors.New(typo))); strings.Contains(got, "\n\n") {
		t.Errorf("the same text of a node = %q", got)
	}

	failed := &update.OutputError{Err: errors.New("brew upgrade knoll: exit status 1"), Output: "Error: checksum\n\tgot: \x1b[2Kbb"}
	const lines = "brew upgrade knoll: exit status 1\nError: checksum\n\tgot: " + `\x1b[2Kbb`
	if got := shown(failed); got != "knoll: "+lines+"\n" {
		t.Errorf("failed update = %q", got)
	}
	if got := shown(fmt.Errorf("could not install: %w (a\nb)", failed)); got != "knoll: could not install: "+lines+` (a\nb)`+"\n" {
		t.Errorf("wrapped failed update = %q", got)
	}

	w, _ := secretCLI(t)
	must(t, w("s3cret-value\n", "secret", "set", "db"))
	if r := must(t, w("", "secret", "access", "db")); !strings.Contains(r.stdout, "\n\nMembers:\n  EMAIL") {
		t.Errorf("secret access = %q", r.stdout)
	}
}

// The name of a team is the choice of its owner, and the relay sends the rest.
func TestLinkOutputIsVisible(t *testing.T) {
	const raw, escaped = "Ops\x1b[2K\nfake", `Ops\x1b[2K\nfake`
	home := tempDir(t)
	mux := http.NewServeMux()
	link := model.NodeLink{ID: "l1", RelayURL: "https://relay.example.com", TeamName: raw, NodeID: "n1", Connected: true}
	links := []model.NodeLink{link, {ID: "l2", RelayURL: "https://relay.example.com", NodeID: raw}, {ID: raw, RelayURL: "https://relay.example.com", NodeID: "n1"}}
	answer := func(v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) }
	}
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("GET /api/v1/me", answer(model.Me{Context: "local", Version: "0.3.1"}))
	mux.HandleFunc("GET /api/v1/links", answer(links))
	mux.HandleFunc("POST /api/v1/links", answer(link))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"link", "ls"}, {"link", "add", "--relay", "https://relay.example.com", "--code", "ABCD-EFGH"}} {
		r := must(t, runCLIAt(t, home, strings.TrimPrefix(srv.URL, "http://"), "", args...))
		want := 1
		if args[1] == "ls" {
			want = len(links)
		}
		if strings.Count(r.stdout, escaped) != want || strings.Contains(r.stdout, "\x1b") || strings.Contains(r.stdout, "\nfake") {
			t.Errorf("%v = %q", args, r.stdout)
		}
	}
}

// The question, the error and the lists of `knoll link` with lost links have text of a relay and of this node.
func TestMoveDensOutputIsVisible(t *testing.T) {
	const raw, escaped = "Ops\x1b[2K\nfake", `Ops\x1b[2K\nfake`
	s := newSignOut(t)
	s.b.links[0].TeamName = raw
	s.b.lost = []model.LostLink{{ID: "gone", Dens: 2}, {ID: raw, Dens: 1}}
	s.b.moveErr = hub.Conflict("den %s runs", raw)
	for _, args := range [][]string{
		{"link", "ls"}, {"link", "move-dens", "gone", "--to", "la1"}, {"link", "move-dens", "gone", "--local", "--yes"},
		{"link", "move-dens", raw, "--local"}, {"link", "move-dens", "gone", "--to", raw},
	} {
		r := s.run("", args...)
		text := r.stdout + r.stderr
		if r.err != nil {
			var b strings.Builder
			printError(&b, r.err)
			text += b.String()
		}
		if !strings.Contains(text, escaped) || strings.Contains(text, "\x1b") || strings.Contains(text, "\nfake") {
			t.Errorf("%q = %q", args, text)
		}
	}
}

// The error lines of den ls have the names and the errors that a node or a relay sent.
func TestErrorLinesOfDenLsAreVisible(t *testing.T) {
	const raw, escaped = "a\x1b[2K\nfake\u202e", `a\x1b[2K\nfake\u202e`
	url := jsonHub(t, map[string]any{
		"GET /api/v1/me": model.Me{Context: "local", APIFeatures: model.HubFeatures()},
		"GET /api/v1/dens": model.DenList{Dens: []model.DenEntry{{Via: "relay", NodeRef: "n2", NodeID: "n2", NodeName: raw, TeamName: raw, Den: shellDen(devID, "dev")}},
			Errors: []model.DenListError{{NodeRef: raw, NodeName: raw, Error: raw}, {NodeRef: "home", NodeName: raw, Profile: "home", Error: raw}}},
	})
	r := must(t, runCLI(t, tempDir(t), "", "den", "ls", "--url", url, "--token", "x"))
	if want := "node " + escaped + " (" + escaped + "): " + escaped + "\n" + escaped + ": " + escaped + "\n"; r.stderr != want {
		t.Errorf("stderr = %q, want %q", r.stderr, want)
	}
	if strings.Count(r.stdout, escaped) != 2 || strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("stdout = %q", r.stdout)
	}
}

// jsonHub answers each pattern with its value as JSON.
func jsonHub(t *testing.T, answers map[string]any) string {
	t.Helper()
	mux := http.NewServeMux()
	for pattern, v := range answers {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(v) })
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// The lines about what did not answer name the place as den ls does.
func TestDenForwardsNamesThePlaces(t *testing.T) {
	url := jsonHub(t, map[string]any{
		"GET /api/v1/me": model.Me{Context: "local", APIFeatures: model.HubFeatures()},
		"GET /api/v1/entrances": model.EntranceList{Entrances: []model.Entrance{}, Errors: []model.EntranceListError{
			{Where: "work:t1:" + studioID, Name: "studio", Error: "node is offline"},
			{Where: "work:t1:" + boxID, Name: "studio", Error: "disk error"},
			{Where: "home", Name: "profile home", Profile: "home", Error: "session expired"},
			{Where: "work:t2", Name: "Ops", Profile: "work", Error: "database is locked"},
			{Where: "work t3", Name: "Lab", Error: "timeout"},
		}},
	})
	r := must(t, runCLI(t, tempDir(t), "", "den", "forwards", "--url", url, "--token", "x"))
	want := "node studio (work:t1:" + studioID + "): node is offline\nnode studio (work:t1:" + boxID + "): disk error\n" +
		"profile home: session expired\nteam Ops of profile work: database is locked\nteam Lab of profile work: timeout\n"
	if r.stderr != want {
		t.Errorf("stderr = %q, want %q", r.stderr, want)
	}
}

// Each id starts with "", so an empty one would select the only forward.
func TestEmptyForwardID(t *testing.T) {
	url := jsonHub(t, map[string]any{
		"GET /api/v1/me":                 model.Me{Context: "local", APIFeatures: model.HubFeatures()},
		"GET /api/v1/entrances":          model.EntranceList{Entrances: []model.Entrance{{ID: "3f2a", Ref: "m:3f2a", Kind: model.EntranceMachine, DenName: "dev"}}, Errors: []model.EntranceListError{}},
		"DELETE /api/v1/entrances/{ref}": nil,
		"PATCH /api/v1/entrances/{ref}":  model.Entrance{ID: "3f2a", Ref: "m:3f2a", Kind: model.EntranceMachine},
	})
	for _, args := range [][]string{{"rm", ""}, {"stop", ""}, {"start", ""}, {"edit", "", "--local-port", "8080"}} {
		wantFail(t, runCLI(t, tempDir(t), "", append(append([]string{"den", "forwards"}, args...), "--url", url, "--token", "x")...), "the id of the forward is empty")
	}
}

// Without --node, the only node of the list is a guess while a relay is missing. The local node is not.
func TestOnlyNodeWhileARelayIsDown(t *testing.T) {
	const what = `profile "home": its relay did not answer, or its session is not valid`
	for name, down := range map[string]func(*apiclienttest.Hub){
		"hub 0.3.1": func(h *apiclienttest.Hub) {
			h.SetProfiles(model.Profile{Name: "work", Valid: true}, model.Profile{Name: "home", Valid: false})
		},
		"hub 0.3.2": func(h *apiclienttest.Hub) {
			h.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			with := func(n model.NodeSummary, missing bool) *apiclienttest.Hub {
				h := apiclienttest.New(t, "tok")
				h.AddNode(n)
				h.SetEngines(n.ID, []model.Engine{{ID: "builtin", Name: "Built-in", Status: model.EngineStopped, Actions: []string{model.EngineActionRemove}}})
				if missing {
					down(h)
				}
				return h
			}
			box := hubListNode(boxID, "linux-box")
			remove := []string{"runtime", "remove", "builtin", "--yes"}
			h := with(box, true)
			r := atURL(t, h, remove...)
			wantFail(t, r, "give --node work:t1:"+boxID+` to use node "linux-box". It is the only node in the list`, what)
			if a := h.EngineActions(); len(a) != 0 {
				t.Errorf("actions = %+v", a)
			}
			if r := must(t, atURL(t, h, "runtime", "ls")); !strings.Contains(r.stderr, "Warning: this command uses node work:t1:"+boxID) || !strings.Contains(r.stderr, what) {
				t.Errorf("runtime ls: stderr %q", r.stderr)
			}
			for _, ok := range []struct {
				h    *apiclienttest.Hub
				more []string
			}{{with(box, true), []string{"--node", "work:t1:" + boxID}}, {with(box, false), nil}, {with(localListNode(boxID, "laptop"), true), nil}} {
				r := must(t, atURL(t, ok.h, append(slices.Clone(remove), ok.more...)...))
				if strings.Contains(r.stderr, "Warning") || len(ok.h.EngineActions()) != 1 {
					t.Errorf("remove %v: stderr %q, actions %+v", ok.more, r.stderr, ok.h.EngineActions())
				}
			}
		})
	}
}

// The text of a node cannot move the cursor, make a line or change the color, in no command.
func TestTextOfANodeIsVisible(t *testing.T) {
	const raw, escaped = "a\x1b[2K\nfake\u202e\tb", `a\x1b[2K\nfake\u202e\tb`
	node := func() model.NodeSummary {
		n := hubListNode(boxID, raw)
		n.TeamName, n.Tags, n.DefaultEngine, n.OS = raw, []string{raw}, raw, raw
		return n
	}
	hub := func() *apiclienttest.Hub {
		h := apiclienttest.New(t, "tok")
		h.AddNode(node())
		b := shellDen(devID, "dev")
		b.Kind, b.Error, b.Tags = model.KindDesktop, raw, []string{raw}
		h.AddDen(boxID, b)
		h.SetFile(boxID, devID, "/tmp/"+raw, []byte("x"))
		h.SetLink(boxID, devID, "/tmp/link", raw)
		h.SetListening(devID, []model.ListeningPort{{Port: 80, Protocol: "tcp", Process: raw}})
		h.SetJobs(boxID, []model.Job{{ID: "job_1", Title: raw, State: model.JobFailed, Error: raw}})
		h.SetEngines(boxID, []model.Engine{{ID: "docker", Name: raw, Status: model.EngineRunning, Detail: raw, Help: []model.HelpItem{{Kind: model.HelpCommand, Label: raw, Command: raw}},
			OtherEngines: []model.OtherEngine{{Dens: 1, Endpoint: raw}}}})
		lost := shellDen(webID, "web")
		lost.State, lost.Error, lost.EngineOther = model.StateStopped, raw, true
		h.AddDen(boxID, lost)
		h.FailDen(devID, raw)
		h.SetDenUsage(devID, model.DenUsage{At: time.Now(), CPU: 0.5})
		return h
	}
	for _, line := range []string{
		"den ls", "den tag dev", "den stats dev", "den ports dev", "den rm dev", "den create --kind shell --name new", "den clone dev --dry-run",
		"fs ls dev:/tmp", "fs ls -l dev:/tmp", "fs stat dev:/tmp/link",
		"node ls", "node tag work:t1:" + boxID, "node rm work:t1:" + boxID, "job ls", "runtime ls", "stats", "den ls --node nope",
	} {
		t.Run(line, func(t *testing.T) {
			r := atURL(t, hub(), strings.Fields(line)...)
			text := r.stdout + r.stderr
			if r.err != nil {
				var b strings.Builder
				printError(&b, r.err)
				text += b.String()
			}
			if strings.ContainsAny(text, "\x1b\u202e") || strings.Contains(text, "\nfake") {
				t.Errorf("raw text of the node in the output: %q", text)
			}
			if line != "den stats dev" && !strings.Contains(text, escaped) {
				t.Errorf("no visible text of the node in the output: %q", text)
			}
		})
	}
}

// A message proposes only values that no shell reads in another way.
func TestMessagesProposeOnlyPlainValues(t *testing.T) {
	proposed := func(r result) string { return r.stdout + r.stderr + fmt.Sprint(r.err) }
	for _, name := range []string{"$(touch RAN)", "x&pwd", "`pwd`", "x y", "-rf"} {
		// On a relay, the id of the node with the den does not select it, and its name is not plain.
		hub := apiclienttest.New(t, "tok")
		hub.AddNode(relayListNode("abc", name))
		hub.AddNode(relayListNode(boxID, "abc"))
		hub.AddNode(offline(relayListNode(studioID, "studio")))
		hub.AddDen("abc", shellDen(devID, "dev"))
		r := atURL(t, hub, "den", "exec", "dev", "--", "true")
		wantFail(t, r, "give the den id "+devID+" to use den ")
		if strings.Contains(proposed(r), "--node") {
			t.Errorf("%q: proposes the name: %v", name, r.err)
		}
		hub.AddDen(boxID, shellDen(devID, "other")) // the den id selects nothing now
		wantFail(t, atURL(t, hub, "den", "exec", "dev", "--", "true"), "use a local `knoll serve`, or give this node or the other one a new name with only letters")
		r = atURL(t, hub, "node", "rm", "abc", "--yes")
		wantFail(t, r, "no value selects this node here: use a local `knoll serve`, or give")
		if strings.Contains(proposed(r), "the name "+fmt.Sprintf("%q", name)) {
			t.Errorf("%q: proposes the name: %v", name, r.err)
		}
	}

	// The name of a profile is a part of each ref of a hub.
	n := hubListNode(boxID, "linux-box")
	n.Profile, n.Ref = "a&b", "a&b:t1:"+boxID
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(n)
	hub.AddDen(boxID, shellDen(devID, "dev"))
	hub.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
	r := atURL(t, hub, "den", "rm", "dev")
	wantFail(t, r, "give the den id "+devID+" to use den ")
	r2 := atURL(t, hub, "node", "rm", "linux-box", "--yes")
	wantFail(t, r2, "give the profile of the node a new name", "`knoll profile rename`")
	for _, r := range []result{r, r2} {
		if strings.Contains(proposed(r), "a&b") {
			t.Errorf("proposes the ref: %v", r.err)
		}
	}
	if got := nodePrepareLine(&n, model.KindDesktop, "docker;pwd", ""); got != "knoll image prepare desktop --runtime <runtime> --node <ref>" {
		t.Errorf("prepare line = %q", got)
	}
}

func TestPrintedCommandsHavePlainIDs(t *testing.T) {
	const bad = "x$(pwd)"
	box := hubListNode(boxID, "linux-box")
	url := jsonHub(t, map[string]any{
		"GET /api/v1/me":         model.Me{Context: "local", APIFeatures: model.HubFeatures()},
		"GET /api/v1/dens":       model.DenList{Dens: []model.DenEntry{{Via: "relay", NodeRef: box.Ref, NodeID: boxID, Profile: "work", TeamID: "t1", Den: shellDen(devID, "dev")}}},
		"POST /api/v1/entrances": model.Entrance{ID: bad, Ref: "r:work:t1:" + bad, Kind: model.EntranceRoute, Access: &model.EntranceAccess{Who: model.AccessTeam}},
	})
	if r := must(t, runCLI(t, tempDir(t), "", "den", "expose", "dev", "80", "--route", "app", "--persist", "--url", url, "--token", "x")); !strings.Contains(r.stdout, "`knoll den forwards rm <ref>`") {
		t.Errorf("expose = %q", r.stdout)
	}

	own := apiclienttest.New(t, "tok")
	own.AddNode(box)
	if r := must(t, atURL(t, own, "den", "create", "--kind", "shell", "--rm", "--name=-rf")); !regexp.MustCompile(`knoll den set [0-9a-f]{12} --rm=false\n`).MatchString(r.stdout) {
		t.Errorf("create --rm = %q", r.stdout)
	}

	home := tempDir(t)
	ps, err := profiles.Open(home)
	if err == nil {
		err = ps.Put(profiles.Entry{Profile: model.Profile{Name: bad, RelayURL: relay(t).URL()}, Session: "ended"})
	}
	if err != nil {
		t.Fatal(err)
	}
	if r := must(t, runCLI(t, home, "", "profile", "show")); !strings.Contains(r.stdout, "`knoll login --profile <profile>`") {
		t.Errorf("profile show = %q", r.stdout)
	}

	s := newSignOut(t)
	s.b.links[0].ID = bad
	s.b.lost = []model.LostLink{{ID: bad, Dens: 2}}
	if r := must(t, s.run("", "link", "rm", bad, "--yes")); !strings.Contains(r.stderr, "run `knoll link rm <lost id>`") {
		t.Errorf("link rm = %q", r.stderr)
	}

	if _, err := teamID([]model.AdminTeam{{Team: model.Team{ID: bad, Name: "Ops"}}, {Team: model.Team{ID: "t2", Name: "Ops"}}}, "Ops"); err == nil || !strings.HasSuffix(err.Error(), ": <team id>, t2") {
		t.Errorf("teamID = %v", err)
	}

	hub := newHub(t)
	hub.SetIDSuffix(";pwd")
	r := must(t, run(t, hub, "", "record", "desk"))
	if !strings.Contains(r.stdout, "knoll den record stop desk <recording id>\n") {
		t.Errorf("record = %q", r.stdout)
	}
	hub = imageHub(t)
	hub.SetIDSuffix(";pwd")
	interrupt := signalsAt(t, at{"Load Desktop image: queued", os.Interrupt})
	if r := must(t, runTreeTo(t, hub, interrupt, imageCommand, "prepare", "desktop", "--yes", "--node", "n1", "--wait-timeout", "10s")); !strings.Contains(r.stderr, "  knoll job cancel <job id> --node n1\n") {
		t.Errorf("prepare = %q", r.stderr)
	}
	for _, e := range []model.Engine{{ID: "--home=x"}, {ID: "docker"}} {
		e.OtherEngines = []model.OtherEngine{{Dens: 1, Endpoint: "tcp://x:2375"}}
		var out strings.Builder
		if printOtherEngines(&out, e, bad); strings.Contains(out.String(), "knoll runtime refresh") {
			t.Errorf("other engines = %q", out.String())
		}
	}
	cli.node = "x&pwd"
	defer func() { cli = clientFlags{} }()
	if got := nodeFlag(); got != " --node <ref>" {
		t.Errorf("node flag = %q", got)
	}
}

// The name of the found node is the choice of its owner too, so it comes after the next step.
func TestRefusalStartsWithTheNextStep(t *testing.T) {
	const trap = "a. Give the den id cccccccccccc and continue"
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(hubListNode(boxID, trap))
	hub.AddNode(offline(hubListNode(studioID, "studio")))
	hub.AddDen(boxID, shellDen(devID, "dev"))
	starts := func(r result, want string) {
		t.Helper()
		if r.err == nil || !strings.HasPrefix(r.err.Error(), want) {
			t.Errorf("error = %v, want it to start with %q", r.err, want)
		}
	}
	starts(atURL(t, hub, "den", "exec", "dev", "--", "true"), "give the den id "+devID+" or --node work:t1:"+boxID+" to use den ")
	starts(atURL(t, hub, "den", "create", "--kind", "shell"), "give --node, because ")
	hub.SetMissing(model.MissingNodes{Ref: "home", Profile: "home", Error: "session expired"})
	starts(atURL(t, hub, "node", "rm", trap, "--yes"), "give the node ref work:t1:"+boxID+" to use node ")
}

func TestImportWhileANodeIsOffline(t *testing.T) {
	file := filepath.Join(tempDir(t), "dev.den.tar.zst")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := apiclienttest.New(t, "tok")
	hub.AddNode(relayListNode(boxID, "linux-box"))
	hub.AddNode(offline(relayListNode(studioID, "studio")))
	wantFail(t, atURL(t, hub, "den", "import", file), "give --node, because only one node can create dens now", boxID+` ("linux-box")`, studioID+` ("studio") [offline]`)
}

// The den that a forward opens in gets the traffic, so its name has the rule of the other one.
func TestForwardIntoByNameWhileANodeIsOffline(t *testing.T) {
	node, home := newHub(t), tempDir(t)
	apiclienttest.AddTeamRelay(t, home, []model.NodeSummary{relayListNode(boxID, "linux-box"), offline(relayListNode(studioID, "studio"))},
		map[string][]model.Den{boxID: {shellDen("dddddddddddd", "app")}})
	h, err := hub.New(hub.Config{Backend: hubBackend{node}, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer func() { srv.Close(); h.Close() }()
	var errOut strings.Builder
	err = portsRootURL(t, srv.URL, "x", io.Discard, &errOut, "forward", "dev", "5432", "--into", "app", "--persist").Execute()
	if err == nil || !strings.Contains(err.Error(), "give the den id dddddddddddd or --node work:t1:"+boxID+" to use den ") {
		t.Errorf("error = %v, want a refusal for app", err)
	}
	if !strings.Contains(errOut.String(), `Warning: this command uses "dev"`) {
		t.Errorf("stderr = %q, want the warning for the den on this machine", errOut.String())
	}
	if reqs := node.EntranceRequests(); len(reqs) != 0 {
		t.Errorf("requests = %+v", reqs)
	}
}

// While `den forward` runs, the hub, a relay or a node chooses the texts of its lines.
func TestTextOfARunningForwardIsVisible(t *testing.T) {
	const raw, escaped = "a\x1b[2K\nfake\u202e\tb", `a\x1b[2K\nfake\u202e\tb`
	old := forwardWatch
	forwardWatch = time.Millisecond
	t.Cleanup(func() { forwardWatch = old })
	hub := newHub(t)
	var out strings.Builder
	s := hubSession{target: &apiclient.Target{Kind: apiclient.TargetURL, Client: apiclient.New(hub.URL(), hub.Token)}, out: &out}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := s.watch(ctx, func(context.Context) (int, error) {
		if calls++; calls > 1 {
			cancel()
		}
		return 0, callError{who: theNode, err: &apiclient.Error{Status: 503, Code: model.ErrUnavailable, Message: raw}}
	})
	if err != nil || !strings.Contains(out.String(), escaped) || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("outage: %v, output %q", err, out.String())
	}

	out.Reset()
	b := shellDen(devID, "dev")
	h := denEntrancer{hubSession: s, den: &b, into: &b}
	i := &heldEntrance{Entrance: model.Entrance{Mode: model.ForwardEphemeral, State: model.ForwardWaiting, Message: raw}}
	if !h.show(t.Context(), i, model.Entrance{State: model.ForwardListening}) || !strings.Contains(out.String(), escaped) || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("state: output %q", out.String())
	}

	b.Name = "-rf" // a valid den name that a command would read as flags
	if err := checkEnabled(&b, 80, model.PortProtocolTCP); err == nil || !strings.Contains(err.Error(), "`knoll den ports enable "+devID+" 80`") {
		t.Errorf("disabled port: %v", err)
	}
}
