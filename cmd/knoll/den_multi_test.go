package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	deskID  = "bbbbbbbbbbbb"
	jobID   = "cccccccccccc"
	batchID = "dddddddddddd"
)

// onTerminal makes the commands of a test ask, as on a terminal.
func onTerminal(t *testing.T) {
	t.Helper()
	old := inputTTY
	inputTTY = func(*cobra.Command) bool { return true }
	t.Cleanup(func() { inputTTY = old })
}

// rmHub is newHub (dev, desk) with two dens made with --rm (job, batch).
func rmHub(t *testing.T) *apiclienttest.Hub {
	hub := newHub(t)
	hub.AddDen("n1", model.Den{ID: jobID, Name: "job", Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: true})
	hub.AddDen("n1", model.Den{ID: batchID, Name: "batch", Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: true})
	return hub
}

func wantCalls(t *testing.T, hub *apiclienttest.Hub, want ...string) {
	t.Helper()
	if got := hub.DenCalls(); !slices.Equal(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

// questions counts the questions on stderr.
func questions(r result) int { return strings.Count(r.stderr, "[y/N]") }

// denActions are the four commands with the call each makes, its output line and its verb in the final error.
var denActions = []struct{ cmd, call, line, verb string }{
	{"rm", "delete", "Removed %n (%i)\n", "remove"},
	{"start", "start", "Started %n (%i): running\n", "start"},
	{"stop", "stop", "Stopped %n (%i): stopped\n", "stop"},
	{"restart", "restart", "Restarted %n (%i): running\n", "restart"},
}

func denLine(format, name, id string) string {
	return strings.NewReplacer("%n", name, "%i", id).Replace(format)
}

func TestDenActionsSeveralNames(t *testing.T) {
	for _, a := range denActions {
		t.Run(a.cmd, func(t *testing.T) {
			hub := newHub(t)
			r := run(t, hub, "", a.cmd, "desk", "dev")
			if r.err != nil || r.stderr != "" || r.stdout != denLine(a.line, "desk", deskID)+denLine(a.line, "dev", devID) {
				t.Fatalf("got %+v", r)
			}
			wantCalls(t, hub, a.call+" "+deskID, a.call+" "+devID)
		})
	}
}

// A name that does not resolve and a den that refuses do not stop the others.
func TestDenActionsGoOnAfterAFailure(t *testing.T) {
	for _, a := range denActions {
		t.Run(a.cmd, func(t *testing.T) {
			hub := newHub(t)
			r := run(t, hub, "", a.cmd, "dev", "nope", "desk")
			if r.err == nil || r.err.Error() != "could not "+a.verb+" nope" {
				t.Fatalf("error %v", r.err)
			}
			if !strings.HasPrefix(r.stderr, "nope: ") || !strings.Contains(r.stderr, `den "nope" not found`) || strings.Count(r.stderr, "\n") != 1 {
				t.Fatalf("stderr %q", r.stderr)
			}
			if r.stdout != denLine(a.line, "dev", devID)+denLine(a.line, "desk", deskID) {
				t.Fatalf("stdout %q", r.stdout)
			}
			wantCalls(t, hub, a.call+" "+devID, a.call+" "+deskID)

			hub = newHub(t)
			hub.FailDen(devID, "den dev is busy")
			r = run(t, hub, "", a.cmd, "dev", "nope", "desk")
			if r.err == nil || r.err.Error() != "could not "+a.verb+" dev, nope" {
				t.Fatalf("error %v", r.err)
			}
			if !strings.Contains(r.stderr, "dev: ") || !strings.Contains(r.stderr, "den dev is busy") || !strings.Contains(r.stderr, "nope: ") {
				t.Fatalf("stderr %q", r.stderr)
			}
			if r.stdout != denLine(a.line, "desk", deskID) {
				t.Fatalf("stdout %q", r.stdout)
			}
		})
	}
}

func TestDenActionsSameDenTwice(t *testing.T) {
	for _, a := range denActions {
		t.Run(a.cmd, func(t *testing.T) {
			hub := newHub(t)
			r := run(t, hub, "", a.cmd, "dev", devID, "dev")
			if r.err != nil || r.stderr != "" || r.stdout != denLine(a.line, "dev", devID) {
				t.Fatalf("got %+v", r)
			}
			wantCalls(t, hub, a.call+" "+devID)

			r = run(t, hub, "", a.cmd, "nope", "nope")
			if r.err == nil || r.err.Error() != "could not "+a.verb+" nope" || strings.Count(r.stderr, "nope: ") != 1 {
				t.Fatalf("the same bad name twice: %+v", r)
			}

			// Two nodes have a den "dev": the ids name two dens.
			hub = multiNodeHub(t)
			if r = run(t, hub, "", a.cmd, devID, deskID); r.err != nil {
				t.Fatalf("two dens with one name: %+v", r)
			}
			wantCalls(t, hub, a.call+" "+devID, a.call+" "+deskID)
		})
	}
}

// With one name, start, stop and restart return the error of the den itself.
func TestDenActionsOneBadName(t *testing.T) {
	hub := newHub(t)
	hub.FailDen(devID, "den dev is busy")
	for _, cmd := range []string{"start", "stop", "restart"} {
		if r := run(t, hub, "", cmd, "nope"); r.err == nil || !strings.HasPrefix(r.err.Error(), `den "nope" not found`) || r.stderr != "" || r.stdout != "" {
			t.Fatalf("%s nope: %+v", cmd, r)
		}
		if r := run(t, hub, "", cmd, "dev", "--json"); r.err == nil || !strings.Contains(r.err.Error(), "den dev is busy") || r.stderr != "" || r.stdout != "" {
			t.Fatalf("%s dev: %+v", cmd, r)
		}
	}
	if r := run(t, hub, "", "rm", "nope"); r.err == nil || r.err.Error() != "could not remove nope" || !strings.HasPrefix(r.stderr, "nope: ") {
		t.Fatalf("rm nope: %+v", r)
	}
}

// An empty name has its own error also when the node or the list is bad.
func TestDenActionsEmptyName(t *testing.T) {
	const want = "a den id or name is required (bad_request)"
	for _, a := range denActions {
		r := run(t, newHub(t), "", a.cmd, "", "--node", "ghost")
		if a.cmd == "rm" {
			if r.err == nil || r.stderr != ": "+want+"\n" {
				t.Fatalf("%s: %+v", a.cmd, r)
			}
		} else if r.err == nil || r.err.Error() != want || r.stderr != "" {
			t.Fatalf("%s: %+v", a.cmd, r)
		}

		hub := newHub(t)
		r = run(t, hub, "", a.cmd, "dev", "", "desk")
		if r.err == nil || r.stderr != ": "+want+"\n" || r.stdout != denLine(a.line, "dev", devID)+denLine(a.line, "desk", deskID) {
			t.Fatalf("%s with an empty name among others: %+v", a.cmd, r)
		}
		wantCalls(t, hub, a.call+" "+devID, a.call+" "+deskID)
	}
}

func TestRmAsksOnceOnATerminal(t *testing.T) {
	onTerminal(t)

	hub := newHub(t)
	r := run(t, hub, "y\n", "rm", "dev", "nope", "desk", devID)
	if r.err == nil || r.err.Error() != "could not remove nope" || questions(r) != 1 {
		t.Fatalf("answer yes: %+v", r)
	}
	q := r.stderr[strings.Index(r.stderr, "Remove "):]
	if !strings.Contains(q, "2 dens") || strings.Count(q, "dev ("+devID+")") != 1 || !strings.Contains(q, "desk ("+deskID+")") || strings.Contains(q, "nope") {
		t.Fatalf("question %q", q)
	}
	wantCalls(t, hub, "delete "+devID, "delete "+deskID)

	for name, input := range map[string]string{"no": "n\n", "empty line": "\n", "end of input": ""} {
		t.Run(name, func(t *testing.T) {
			hub := newHub(t)
			r := run(t, hub, input, "rm", "dev", "desk")
			if r.err == nil || r.stdout != "" || questions(r) != 1 {
				t.Fatalf("got %+v", r)
			}
			wantCalls(t, hub)
		})
	}
	for _, flag := range []string{"--yes", "-y"} {
		t.Run(flag, func(t *testing.T) {
			hub := newHub(t)
			r := run(t, hub, "", "rm", "dev", "desk", flag)
			if r.err != nil || r.stderr != "" {
				t.Fatalf("got %+v", r)
			}
			wantCalls(t, hub, "delete "+devID, "delete "+deskID)
		})
	}
}

// Scripts without a terminal keep working without --yes.
func TestRmWithoutATerminal(t *testing.T) {
	for _, args := range [][]string{{"rm", "dev", "desk"}, {"rm", "dev", "desk", "--yes"}} {
		hub := newHub(t)
		if r := run(t, hub, "n\n", args...); r.err != nil || r.stderr != "" {
			t.Fatalf("%v: %+v", args, r)
		}
		wantCalls(t, hub, "delete "+devID, "delete "+deskID)
	}
}

func TestStopAsksOnceForTheRmDens(t *testing.T) {
	names := []string{"stop", "dev", "job", "nope", "desk", "batch"}
	all := []string{"stop " + devID, "stop " + jobID, "stop " + deskID, "stop " + batchID}
	out := "Stopped dev (" + devID + "): stopped\nStopped and deleted job (" + jobID + ")\n" +
		"Stopped desk (" + deskID + "): stopped\nStopped and deleted batch (" + batchID + ")\n"

	t.Run("no terminal", func(t *testing.T) {
		hub := rmHub(t)
		r := run(t, hub, "y\n", names...)
		if r.err == nil || !strings.Contains(r.err.Error(), "add --yes") || !strings.Contains(r.err.Error(), "job ("+jobID+"), batch ("+batchID+")") || r.stdout != "" {
			t.Fatalf("got %+v", r)
		}
		wantCalls(t, hub)
	})
	t.Run("--yes", func(t *testing.T) {
		hub := rmHub(t)
		r := run(t, hub, "", append(names, "--yes")...)
		if r.err == nil || r.err.Error() != "could not stop nope" || r.stdout != out {
			t.Fatalf("got %+v", r)
		}
		wantCalls(t, hub, all...)
	})

	onTerminal(t)
	t.Run("yes", func(t *testing.T) {
		hub := rmHub(t)
		r := run(t, hub, "y\n", names...)
		if r.err == nil || r.err.Error() != "could not stop nope" || r.stdout != out || questions(r) != 1 {
			t.Fatalf("got %+v", r)
		}
		q := r.stderr[strings.Index(r.stderr, "Dens "):]
		if !strings.Contains(q, "job ("+jobID+"), batch ("+batchID+")") || !strings.Contains(q, "Stop 4 dens") || strings.Contains(q, "nope") || strings.Contains(q, "dev") {
			t.Fatalf("question %q", q)
		}
		wantCalls(t, hub, all...)
	})
	for name, input := range map[string]string{"no": "n\n", "end of input": ""} {
		t.Run(name, func(t *testing.T) {
			hub := rmHub(t)
			r := run(t, hub, input, "stop", "dev", "job", "desk")
			if r.err == nil || r.stdout != "" || questions(r) != 1 || !strings.Contains(r.stderr, "Den job ("+jobID+") is deleted when it stops") {
				t.Fatalf("got %+v", r)
			}
			wantCalls(t, hub)
		})
	}
	t.Run("only normal dens", func(t *testing.T) {
		hub := rmHub(t)
		if r := run(t, hub, "", "stop", "dev", "desk"); r.err != nil || r.stderr != "" {
			t.Fatalf("got %+v", r)
		}
	})
	t.Run("one name", func(t *testing.T) {
		hub := rmHub(t)
		r := run(t, hub, "y\n", "stop", "job")
		if r.err != nil || r.stderr != "Den job is deleted when it stops (--rm), with its files. Stop and delete it? [y/N] " {
			t.Fatalf("got %+v", r)
		}
		wantCalls(t, hub, "stop "+jobID)
	})
	t.Run("restart keeps them", func(t *testing.T) {
		hub := rmHub(t)
		if r := run(t, hub, "", "restart", "job", "batch"); r.err != nil || r.stderr != "" {
			t.Fatalf("got %+v", r)
		}
	})
}

func TestNoQuestionWhenNoNameResolves(t *testing.T) {
	onTerminal(t)
	for _, a := range denActions {
		hub := rmHub(t)
		r := run(t, hub, "y\n", a.cmd, "nope", "nada")
		if r.err == nil || r.err.Error() != "could not "+a.verb+" nope, nada" || questions(r) != 0 {
			t.Fatalf("%s: %+v", a.cmd, r)
		}
		wantCalls(t, hub)
	}
}

// The number of names picks the JSON shape: one name an object, several an array.
func TestDenActionsJSON(t *testing.T) {
	for _, cmd := range []string{"start", "stop", "restart"} {
		t.Run(cmd, func(t *testing.T) {
			r := run(t, newHub(t), "", cmd, "dev", "--json")
			var one model.Den
			if err := json.Unmarshal([]byte(r.stdout), &one); r.err != nil || err != nil || one.ID != devID {
				t.Fatalf("one name: %v %+v", err, r)
			}
			for _, tc := range []struct {
				args    []string
				want    []string
				wantErr string
			}{
				{[]string{"desk", "dev"}, []string{deskID, devID}, ""},
				{[]string{"desk", "nope", "dev"}, []string{deskID, devID}, "could not " + cmd + " nope"},
				{[]string{"nope", "dev"}, []string{devID}, "could not " + cmd + " nope"},
				{[]string{"dev", devID}, []string{devID}, ""},
				{[]string{"nope", "nada"}, []string{}, "could not " + cmd + " nope, nada"},
			} {
				r := run(t, newHub(t), "", append([]string{cmd, "--json"}, tc.args...)...)
				var dens []model.Den
				if err := json.Unmarshal([]byte(r.stdout), &dens); err != nil || dens == nil {
					t.Fatalf("%v: want one array: %v %+v", tc.args, err, r)
				}
				ids := []string{}
				for _, b := range dens {
					ids = append(ids, b.ID)
				}
				if !slices.Equal(ids, tc.want) {
					t.Fatalf("%v: dens %q, want %q", tc.args, ids, tc.want)
				}
				if got := r.err; (got == nil) != (tc.wantErr == "") || (got != nil && got.Error() != tc.wantErr) {
					t.Fatalf("%v: error %v, want %q", tc.args, got, tc.wantErr)
				}
			}
		})
	}

	r := run(t, rmHub(t), "", "stop", "dev", "job", "--yes", "--json")
	var dens []model.Den
	if err := json.Unmarshal([]byte(r.stdout), &dens); r.err != nil || err != nil || len(dens) != 2 || dens[0].Deleted || !dens[1].Deleted {
		t.Fatalf("stop of a --rm den: %v %+v", err, r)
	}
	// Nothing stopped: an empty array for several names, no output for one.
	if r = run(t, rmHub(t), "", "stop", "dev", "job", "--json"); r.err == nil || r.stdout != "[]\n" {
		t.Fatalf("several names without --yes: %+v", r)
	}
	if r = run(t, rmHub(t), "", "stop", "job", "--json"); r.err == nil || r.stdout != "" {
		t.Fatalf("one name without --yes: %+v", r)
	}

	for _, args := range [][]string{{"rm", "dev", "--json"}, {"rm", "dev", "desk", "--json"}} {
		if r := run(t, newHub(t), "", args...); r.err != nil || r.stdout != "" || r.stderr != "" {
			t.Fatalf("%v: %+v", args, r)
		}
	}
}

// A command that finds no hub obeys the JSON rule too. The empty --url wins over the one of run.
func TestDenActionsJSONWithoutAHub(t *testing.T) {
	for _, a := range denActions {
		many := "[]\n"
		if a.cmd == "rm" {
			many = ""
		}
		r := run(t, newHub(t), "", a.cmd, "dev", "desk", "--json", "--url", "")
		if r.err == nil || !strings.Contains(r.err.Error(), "nothing to talk to") || r.stdout != many {
			t.Fatalf("%s, two names: %+v", a.cmd, r)
		}
		if r = run(t, newHub(t), "", a.cmd, "dev", "--json", "--url", ""); r.err == nil || r.stdout != "" {
			t.Fatalf("%s, one name: %+v", a.cmd, r)
		}
	}
}

// Text from a node cannot change how the terminal shows the rest of the text.
func TestDenActionsEscapeTheTextOfANode(t *testing.T) {
	const (
		raw     = "x\x1b[2K\ry\u202ez\u2028\n"
		escaped = `x\x1b[2K\ry\u202ez\u2028\n`
		normal  = `Büro 開発 🙂 a\b "q"`
	)
	textHub := func(t *testing.T, rm bool) *apiclienttest.Hub {
		hub := apiclienttest.New(t, "tok")
		hub.AddNode(model.NodeSummary{ID: "n1", Name: "studio", Local: true, Online: true})
		hub.AddDen("n1", model.Den{ID: devID, Name: raw, Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: rm})
		hub.AddDen("n1", model.Den{ID: deskID, Name: normal, Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: rm})
		return hub
	}
	clean := func(t *testing.T, r result) {
		t.Helper()
		text := r.stdout + r.stderr
		if r.err != nil {
			text += r.err.Error()
		}
		if i := strings.IndexFunc(text, func(c rune) bool { return c != '\n' && !strconv.IsGraphic(c) }); i >= 0 {
			t.Fatalf("raw text at %q in %q", text[i:], text)
		}
	}
	for _, a := range denActions {
		t.Run(a.cmd, func(t *testing.T) {
			r := run(t, textHub(t, false), "", a.cmd, devID, deskID)
			if r.err != nil || r.stdout != denLine(a.line, escaped, devID)+denLine(a.line, normal, deskID) {
				t.Fatalf("output lines: %+v", r)
			}

			hub := textHub(t, false)
			hub.FailDen(devID, "den "+raw+" is busy")
			r = run(t, hub, "", a.cmd, raw, "no"+raw, deskID)
			clean(t, r)
			if r.err == nil || r.err.Error() != "could not "+a.verb+" "+escaped+", no"+escaped ||
				!strings.Contains(r.stderr, escaped+": den "+escaped+" is busy") || !strings.Contains(r.stderr, "no"+escaped+": ") || strings.Count(r.stderr, "\n") != 2 {
				t.Fatalf("failures: %+v", r)
			}
			r = run(t, hub, "", a.cmd, devID)
			clean(t, r)
			if r.err == nil || !strings.Contains(r.stderr+r.err.Error(), "den "+escaped+" is busy") {
				t.Fatalf("failure of one name: %+v", r)
			}
		})
	}
	t.Run("questions", func(t *testing.T) {
		onTerminal(t)
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"rm", devID, deskID}, escaped + " (" + devID + "), " + normal + " (" + deskID + ")?"},
			{[]string{"rm", devID}, "Remove den " + escaped + " ("},
			{[]string{"stop", devID, deskID}, "Dens " + escaped + " (" + devID + "), " + normal + " (" + deskID + ") are"},
			{[]string{"stop", devID}, "Den " + escaped + " is"},
			{[]string{"stop", deskID}, "Den " + normal + " is"},
		} {
			r := run(t, textHub(t, true), "n\n", tc.args...)
			clean(t, r)
			if r.err == nil || !strings.Contains(r.stderr, tc.want) || questions(r) != 1 {
				t.Fatalf("%v: %+v", tc.args, r)
			}
		}
	})
	t.Run("json", func(t *testing.T) {
		r := run(t, textHub(t, false), "", "stop", devID, "--json")
		var b model.Den
		if err := json.Unmarshal([]byte(r.stdout), &b); r.err != nil || err != nil || b.Name != raw {
			t.Fatalf("JSON has the name as it is: %v %+v", err, r)
		}
	})
	t.Run("the runtime hint stays", func(t *testing.T) {
		hub := newHub(t)
		hub.SetNoRuntime(true)
		if r := run(t, hub, "", "stop", "dev"); r.err == nil || !strings.Contains(r.err.Error(), "\nSet one up: ") {
			t.Fatalf("got %+v", r)
		}
	})
}

// A long name or id from a node leaves room for the other names.
func TestDenActionsCutLongNames(t *testing.T) {
	longID := strings.Repeat("e", 65)
	nameHub := func(t *testing.T, id, name string, rm bool) *apiclienttest.Hub {
		hub := apiclienttest.New(t, "tok")
		hub.AddNode(model.NodeSummary{ID: "n1", Name: "studio", Local: true, Online: true})
		hub.AddDen("n1", model.Den{ID: id, Name: name, Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: rm})
		hub.AddDen("n1", model.Den{ID: deskID, Name: "desk", Kind: model.KindShell, State: model.StateRunning, DeleteOnStop: rm})
		return hub
	}
	x := func(n int) string { return strings.Repeat("x", n) }
	for _, tc := range []struct{ title, name, want string }{
		{"40 characters", x(40), x(40)},
		{"64 characters", x(64), x(64)},
		{"65 characters", x(65), x(64) + "…"},
		{"very long", x(5000), x(64) + "…"},
		{"characters, not bytes", strings.Repeat("開", 65), strings.Repeat("開", 64) + "…"},
		{"an escape that fits", x(60) + "\x1b", x(60) + `\x1b`},
		{"a cut after an escape", x(60) + "\x1bz", x(60) + `\x1b…`},
		{"a cut before an escape", x(61) + "\x1bz", x(61) + "…"},
		{"only escapes", strings.Repeat("\u202e", 5000), strings.Repeat(`\u202e`, 10) + "…"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			for _, a := range denActions {
				r := run(t, nameHub(t, devID, tc.name, false), "", a.cmd, devID, deskID)
				if r.err != nil || r.stdout != denLine(a.line, tc.want, devID)+denLine(a.line, "desk", deskID) {
					t.Fatalf("%s: %+v", a.cmd, r)
				}
			}
			if r := run(t, nameHub(t, devID, tc.name, true), "", "stop", devID, "--yes"); r.stdout != "Stopped and deleted "+tc.want+" ("+devID+")\n" {
				t.Fatalf("stop of a --rm den: %+v", r)
			}
		})
	}
	t.Run("id", func(t *testing.T) {
		for _, a := range denActions {
			r := run(t, nameHub(t, longID, "dev", false), "", a.cmd, "dev")
			if r.err != nil || r.stdout != denLine(a.line, "dev", longID[:64]+"…") {
				t.Fatalf("%s: %+v", a.cmd, r)
			}
		}
	})
	t.Run("questions", func(t *testing.T) {
		onTerminal(t)
		both := x(64) + "… (" + longID[:64] + "…), desk (" + deskID + ")"
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"rm", longID, deskID}, "in them: " + both + "? [y/N] "},
			{[]string{"rm", longID}, "Remove den " + x(64) + "… (" + longID[:64] + "…) and"},
			{[]string{"stop", longID, deskID}, "Dens " + both + " are"},
			{[]string{"stop", longID}, "Den " + x(64) + "… is"},
		} {
			r := run(t, nameHub(t, longID, x(5000), true), "n\n", tc.args...)
			if r.err == nil || !strings.Contains(r.stderr, tc.want) || questions(r) != 1 {
				t.Fatalf("%v: %+v", tc.args, r)
			}
		}
	})
	t.Run("errors and arguments stay whole", func(t *testing.T) {
		for _, a := range denActions {
			hub := nameHub(t, devID, x(100), false)
			hub.FailDen(devID, "den "+x(200)+" is busy")
			r := run(t, hub, "", a.cmd, x(100), "desk")
			if r.err == nil || r.err.Error() != "could not "+a.verb+" "+x(100) || !strings.HasPrefix(r.stderr, x(100)+": den "+x(200)+" is busy") {
				t.Fatalf("%s: %+v", a.cmd, r)
			}
		}
	})
}

// A den that becomes a --rm den after the command read it did not get a yes.
func TestStopReadsAgainTheDensTheQuestionDidNotName(t *testing.T) {
	onTerminal(t)
	out := "Stopped and deleted job (" + jobID + ")\nStopped desk (" + deskID + "): stopped\n"
	check := func(t *testing.T, hub *apiclienttest.Hub, r result) {
		t.Helper()
		if r.err == nil || r.err.Error() != "could not stop dev" || r.stdout != out {
			t.Fatalf("got %+v", r)
		}
		if !strings.Contains(r.stderr, "dev: ") || !strings.Contains(r.stderr, "--rm") || questions(r) != 1 {
			t.Fatalf("stderr %q", r.stderr)
		}
		wantCalls(t, hub, "stop "+jobID, "stop "+deskID)
		if got := hub.DenGets(); !slices.Equal(got, []string{devID, deskID}) {
			t.Fatalf("dens read again %q", got)
		}
	}
	t.Run("change during the question", func(t *testing.T) {
		hub := rmHub(t)
		in := &firstRead{Reader: strings.NewReader("y\n"), f: func() { hub.SetDeleteOnStop("n1", devID, true) }}
		check(t, hub, runIn(t, context.Background(), hub, in, "stop", "job", "dev", "desk"))
	})
	t.Run("change while another den stops", func(t *testing.T) {
		hub := rmHub(t)
		hub.OnDenCall(func(call string) {
			if call == "stop "+jobID {
				hub.SetDeleteOnStop("n1", devID, true)
			}
		})
		check(t, hub, run(t, hub, "y\n", "stop", "job", "dev", "desk"))
	})
	t.Run("change while another den stops, no question", func(t *testing.T) {
		for _, busy := range []bool{false, true} {
			hub := rmHub(t)
			want, wantErr := "Stopped desk ("+deskID+"): stopped\n", "could not stop dev"
			if busy { // the stop of the first den fails, but it took time too
				hub.FailDen(deskID, "den desk is busy")
				want, wantErr = "", "could not stop desk, dev"
			}
			hub.OnDenCall(func(call string) {
				if call == "stop "+deskID {
					hub.SetDeleteOnStop("n1", devID, true)
				}
			})
			r := run(t, hub, "", "stop", "desk", "dev")
			if r.err == nil || r.err.Error() != wantErr || r.stdout != want || questions(r) != 0 {
				t.Fatalf("got %+v", r)
			}
			if !strings.Contains(r.stderr, "dev: not stopped: ") || !strings.Contains(r.stderr, "--rm") {
				t.Fatalf("stderr %q", r.stderr)
			}
			wantCalls(t, hub, "stop "+deskID)
		}
	})
	t.Run("which dens it reads again", func(t *testing.T) {
		for _, tc := range []struct {
			args []string
			want []string
		}{
			{[]string{"stop", "dev"}, nil},
			{[]string{"stop", "dev", "desk"}, []string{deskID}},
			{[]string{"stop", "nope", "dev", "desk"}, []string{deskID}}, // dev is the first den that stop handles
			{[]string{"stop", "dev", devID}, nil},
			{[]string{"stop", "dev", "desk", "--yes"}, nil},
			{[]string{"stop", "job", "dev", "--yes"}, nil},
			{[]string{"start", "dev", "desk"}, nil},
			{[]string{"restart", "dev", "job"}, nil},
			{[]string{"rm", "dev", "desk", "--yes"}, nil},
		} {
			hub := rmHub(t)
			run(t, hub, "", tc.args...)
			if got := hub.DenGets(); !slices.Equal(got, tc.want) {
				t.Fatalf("%v: dens read again %q, want %q", tc.args, got, tc.want)
			}
		}
	})
	t.Run("the question of rm names every den", func(t *testing.T) {
		hub := rmHub(t)
		if r := run(t, hub, "y\n", "rm", "dev", "job"); r.err != nil || len(hub.DenGets()) != 0 {
			t.Fatalf("dens read again %q, %+v", hub.DenGets(), r)
		}
	})
}

// firstRead calls f before the first read: the question is there and waits.
type firstRead struct {
	io.Reader
	once sync.Once
	f    func()
}

func (r *firstRead) Read(p []byte) (int, error) {
	r.once.Do(r.f)
	return r.Reader.Read(p)
}

// waitingInput is an input without an answer. asked closes when a question waits for it.
func waitingInput(t *testing.T) (in io.Reader, typed *io.PipeWriter, asked chan struct{}) {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	asked = make(chan struct{})
	return &firstRead{Reader: r, f: func() { close(asked) }}, w, asked
}

// interruptSelf sends a real Ctrl-C signal to this process. The test keeps the signal from ending it.
func interruptSelf(t *testing.T) {
	t.Helper()
	p, err := os.FindProcess(os.Getpid())
	if err == nil {
		err = p.Signal(os.Interrupt)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func catchInterrupts(t *testing.T) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt)
	t.Cleanup(func() { signal.Stop(ch) })
}

// endsAfter waits for the end of a command; after 10 s it closes the input and fails.
func endsAfter(t *testing.T, done <-chan result, typed io.Closer) result {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		_ = typed.Close()
		<-done
		t.Fatal("the command waits for an answer after the interrupt")
		return result{}
	}
}

// Ctrl-C ends the command while it waits for an answer.
func TestInterruptAtTheQuestion(t *testing.T) {
	onTerminal(t)
	catchInterrupts(t)
	hub := newHub(t)
	in, typed, asked := waitingInput(t)
	done := make(chan result, 1)
	go func() { done <- runIn(t, context.Background(), hub, in, "rm", "dev", "desk") }()
	select {
	case <-asked:
	case r := <-done:
		t.Fatalf("no question: %+v", r)
	}
	interruptSelf(t)
	r := endsAfter(t, done, typed)
	if r.err == nil || r.err.Error() != "canceled" || r.stdout != "" || questions(r) != 1 || !strings.Contains(r.stderr, "Remove these 2 dens") {
		t.Fatalf("got %+v", r)
	}
	wantCalls(t, hub)
}

// The Ctrl-C that starts the cancel question also ends the context of the
// command. The question must still wait for its answer.
func TestCancelQuestionWaitsAfterCtrlC(t *testing.T) {
	onTerminal(t)
	catchInterrupts(t)
	oldInt := interrupts
	t.Cleanup(func() { interrupts = oldInt })

	// install starts an install that gets Ctrl-C at once, and waits until the question reads its answer.
	install := func(t *testing.T) (*apiclienttest.Hub, *io.PipeWriter, <-chan result) {
		hub := newHub(t)
		hub.SetEngines("n1", []model.Engine{
			{ID: model.EngineBuiltin, Name: "Built-in (gVisor)", Status: model.EngineNotInstalled, Actions: []string{model.EngineActionInstall, model.EngineActionCancel}},
		})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		interrupts = func() (<-chan os.Signal, func()) {
			cancel()
			sig := make(chan os.Signal, 1)
			sig <- os.Interrupt
			return sig, func() {}
		}
		in, typed, asked := waitingInput(t)
		done := make(chan result, 1)
		go func() { done <- runRuntimeIn(t, ctx, hub, in, "install", "builtin") }()
		select {
		case <-asked:
		case r := <-done:
			t.Fatalf("no question: %+v", r)
		}
		select {
		case r := <-done:
			t.Fatalf("the question did not wait for an answer: %+v", r)
		case <-time.After(300 * time.Millisecond):
		}
		return hub, typed, done
	}
	actions := func(hub *apiclienttest.Hub) (out []string) {
		for _, r := range hub.EngineActions() {
			out = append(out, r.Action)
		}
		return out
	}

	t.Run("yes", func(t *testing.T) {
		hub, typed, done := install(t)
		_, _ = io.WriteString(typed, "y\n")
		r := endsAfter(t, done, typed)
		if r.err != nil || !strings.Contains(r.stderr, "Cancel the install of runtime builtin?") || !strings.Contains(r.stderr, "Canceled.") {
			t.Fatalf("got %+v", r)
		}
		if got := actions(hub); !slices.Equal(got, []string{model.EngineActionInstall, model.EngineActionCancel}) {
			t.Fatalf("actions %q", got)
		}
	})
	for name, answer := range map[string]func(*testing.T, io.Writer){
		"no":            func(_ *testing.T, w io.Writer) { _, _ = io.WriteString(w, "n\n") },
		"second Ctrl-C": func(t *testing.T, _ io.Writer) { interruptSelf(t) },
	} {
		t.Run(name, func(t *testing.T) {
			hub, typed, done := install(t)
			answer(t, typed)
			r := endsAfter(t, done, typed)
			if r.err != nil || !strings.Contains(r.stderr, "still installing in the background") {
				t.Fatalf("got %+v", r)
			}
			if got := actions(hub); !slices.Equal(got, []string{model.EngineActionInstall}) {
				t.Fatalf("actions %q", got)
			}
		})
	}
	t.Run("an answer that is ready counts each time", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for i := range 200 {
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.SetIn(strings.NewReader("y\ny\n")) // one answer for each question
			cmd.SetErr(io.Discard)
			if !askCancel(cmd, "Cancel?") {
				t.Fatalf("try %d: the answer y did not count", i)
			}
			if err := confirm(cmd, false, "Continue?"); err != nil {
				t.Fatalf("try %d: %v", i, err)
			}
		}
	})
}
