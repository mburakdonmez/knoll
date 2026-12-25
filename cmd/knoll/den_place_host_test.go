package main

import (
	"strings"
	"testing"
)

// newRelayHost is a machine whose hub process also runs the relay. Its node is in the team acme there, and has no link.
func newRelayHost(t *testing.T, signedIn bool) *importHub {
	t.Helper()
	h := newImportHub(t, signedIn)
	h.host = h.acme
	h.share(h.acme, "view", "create")
	return h
}

// both runs f for den create and den import.
func both(t *testing.T, f func(t *testing.T, name string, run func(h *importHub, tty bool, stdin string, args ...string) result)) {
	t.Run("create", func(t *testing.T) {
		f(t, "create", func(h *importHub, tty bool, stdin string, args ...string) result {
			return h.createLocal(t, tty, stdin, "", args...)
		})
	})
	t.Run("import", func(t *testing.T) {
		f(t, "import", func(h *importHub, tty bool, stdin string, args ...string) result {
			return h.runLocal(t, tty, stdin, "", args...)
		})
	})
}

// dens counts the new dens on this machine without a team and in teams.
func (h *importHub) newDens() (local, team int) {
	return len(h.node.Creates()) + len(h.node.Imports()), len(h.relay.Creates()) + len(h.relay.Imports())
}

func TestRelayHostWithoutTerminalWarns(t *testing.T) {
	both(t, func(t *testing.T, name string, run func(*importHub, bool, string, ...string) result) {
		h := newRelayHost(t, false)
		r := run(h, false, "")
		if local, team := h.newDens(); r.err != nil || local != 1 || team != 0 {
			t.Fatalf("want one local den: %+v", r)
		}
		for _, w := range []string{"warning: this makes a local den", "in a team that this node is in, add its flag: " + titled("acme", h.relay) + " (--team " + h.acme + ")", "--local"} {
			if !strings.Contains(r.stderr, w) {
				t.Errorf("stderr %q\nhas no %q", r.stderr, w)
			}
		}
		// The proposed flag gives the next steps, and it works after them.
		r = run(h, false, "", "--team", h.acme)
		if r.err == nil {
			t.Fatalf("no profile is in the team: %+v", r)
		}
		for _, w := range []string{"no signed-in profile is in " + titled("acme", h.relay) + ", but this node is in it", "\n  knoll login --relay " + h.relay.URL(), "\n  knoll den " + name + " "} {
			if !strings.Contains(r.err.Error(), w) {
				t.Errorf("error %q\nhas no %q", r.err, w)
			}
		}
		if strings.Contains(r.err.Error(), "knoll link ls") || strings.Contains(r.err.Error(), "linked") {
			t.Errorf("a relay host has no link: %v", r.err)
		}
		h.signIn(t, "p", h.relay, h.session)
		again, env := proposedImport(t, r, "")
		must(t, runCLIEnv(t, h.home, strings.TrimPrefix(h.url, "http://"), env, "", again...))
		if local, team := h.newDens(); local != 1 || team != 1 {
			t.Errorf("after the sign-in: %d local dens, %d in the team", local, team)
		}
	})
}

func TestRelayHostAsksOnTerminal(t *testing.T) {
	both(t, func(t *testing.T, name string, run func(*importHub, bool, string, ...string) result) {
		h := newRelayHost(t, false)
		r := run(h, true, "2\n")
		if local, team := h.newDens(); r.err == nil || local+team != 0 || !strings.Contains(r.err.Error(), "knoll login --relay "+h.relay.URL()) {
			t.Fatalf("want the next steps and no den: %+v", r)
		}
		for _, w := range []string{"local den in no team", `2) "laptop"  ` + titled("acme", h.relay) + " · not usable now: sign in first\n"} {
			if !strings.Contains(r.stderr, w) {
				t.Errorf("question %q\nhas no %q", r.stderr, w)
			}
		}
		h = newRelayHost(t, true)
		r = must(t, run(h, true, "2\n"))
		if local, team := h.newDens(); local != 0 || team != 1 {
			t.Errorf("want one den in the team: %+v", r)
		}
		h = newRelayHost(t, false)
		r = must(t, run(h, true, "", "--local"))
		quiet(t, r)
	})
}

// --team of the relay host: this machine wins without a question, as for a linked team.
func TestRelayHostTeam(t *testing.T) {
	both(t, func(t *testing.T, name string, run func(*importHub, bool, string, ...string) result) {
		h := newRelayHost(t, true)
		addNode(h.relay, h.acme, true, "view", "create")
		must(t, run(h, false, "", "--team", "acme"))
		node := ""
		for _, c := range h.relay.Creates() {
			node = c.Node
		}
		for _, c := range h.relay.Imports() {
			node = c.Node
		}
		if node != "n1" {
			t.Errorf("the den is on %q", node)
		}
		// A team that the user names is as clear as before: the team of the relay host does not change the lookup.
		h = newImportHub(t, true)
		far, _ := h.addRelay(t, "q", "gamma")
		h.host, h.hostName = "0123456789abcdef", "Host team"
		must(t, run(h, false, "", "--team", "gamma"))
		if len(far.Creates())+len(far.Imports()) != 1 {
			t.Error("--team gamma made no den there")
		}
	})
}

// A hub before 0.3.3 does not know the question: the commands do as before.
func TestRelayHostWithAnOldHub(t *testing.T) {
	both(t, func(t *testing.T, name string, run func(*importHub, bool, string, ...string) result) {
		for _, tty := range []bool{true, false} {
			h := newRelayHost(t, false)
			h.oldLinks = true
			quiet(t, must(t, run(h, tty, "")))
		}
	})
}
