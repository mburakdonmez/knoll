package launch

import (
	"os"
	"strings"
	"testing"
)

// fakeWindow keeps scripts as Wails does: they run only after the message of the runtime.
type fakeWindow struct {
	ready         bool
	pending, runs []string
}

func (w *fakeWindow) HandleMessage(message string) {
	if message == "wails:runtime:ready" {
		w.ready = true
		w.runs = append(w.runs, w.pending...)
		w.pending = nil
	}
}

func (w *fakeWindow) ExecJS(js string) {
	if w.ready {
		w.runs = append(w.runs, js)
	} else {
		w.pending = append(w.pending, js)
	}
}

func TestTellClosedReachesAPageWithoutTheRuntime(t *testing.T) {
	w := &fakeWindow{}
	TellClosed(w)
	if len(w.runs) != 1 || w.runs[0] != closedJS {
		t.Fatalf("scripts that ran: %q", w.runs)
	}
	// The UI must listen for the same event, or the microphone stays on behind a closed window.
	src, err := os.ReadFile("../../../ui/src/lib/microphone.ts")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(closedJS, `Event("`)
	event, _, ok := strings.Cut(rest, `"`)
	if !ok || !strings.Contains(string(src), "'"+event+"'") {
		t.Fatalf("the UI does not know the event %q", event)
	}
}
