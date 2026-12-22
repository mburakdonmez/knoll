package main

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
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

// Ctrl-C ends the command while it waits for an answer.
func TestInterruptAtTheQuestion(t *testing.T) {
	onTerminal(t)
	hub := newHub(t)
	in, typed := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	asked := make(chan struct{})
	inputTTY = func(*cobra.Command) bool {
		select {
		case <-asked:
		default:
			close(asked)
		}
		return true
	}
	done := make(chan result, 1)
	go func() { done <- runIn(t, ctx, hub, in, "rm", "dev", "desk") }()
	select {
	case <-asked:
	case r := <-done:
		t.Fatalf("no question: %+v", r)
	}
	cancel()
	select {
	case r := <-done:
		if r.err == nil || r.stdout != "" {
			t.Fatalf("got %+v", r)
		}
	case <-time.After(10 * time.Second):
		_ = typed.Close()
		<-done
		t.Fatal("the command waits for an answer after the interrupt")
	}
	_ = typed.Close()
	wantCalls(t, hub)
}
