package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
)

func activityHub(t *testing.T) *apiclienttest.Hub {
	hub := newHub(t)
	at := time.Now().Add(-time.Hour)
	hub.AddActivity("aaaaaaaaaaaa",
		model.ActivityEvent{Time: at, Group: model.ActivityGroupLifecycle, Action: "den.start", Actor: model.ActivityActor{Kind: model.ActorLocal, Label: "Local user"}, Text: "Started"},
		model.ActivityEvent{Time: at.Add(time.Minute), Group: model.ActivityGroupCommands, Action: "exec.run", Actor: model.ActivityActor{Kind: model.ActorUser, Label: "CLI via ana@example.com"}, Text: "Ran make test"},
		model.ActivityEvent{Time: at.Add(2 * time.Minute), Group: model.ActivityGroupFiles, Action: "file.upload", Result: model.ActivityFailed, Error: "disk full", Actor: model.ActivityActor{Label: "CLI (local)"}, Text: "Uploaded a.txt"},
		model.ActivityEvent{Time: at.Add(3 * time.Minute), Group: model.ActivityGroupInput, Action: "terminal.input", Detailed: true, Actor: model.ActivityActor{Label: "Local user"}, Text: "ls"},
	)
	return hub
}

func TestDenActivityList(t *testing.T) {
	hub := activityHub(t)
	res := runTree(t, hub, denCommand, "activity", "dev")
	if res.err != nil {
		t.Fatal(res.err, res.stderr)
	}
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "TIME") || !strings.Contains(lines[1], "den.start") ||
		!strings.Contains(lines[2], "CLI via ana@example.com") || !strings.Contains(lines[3], "error   Uploaded a.txt: disk full") {
		t.Fatalf("table:\n%s", res.stdout)
	}

	res = runTree(t, hub, denCommand, "activity", "dev", "--json", "--detailed", "--kind", "input,exec")
	var actions []string
	for _, l := range strings.Split(strings.TrimSpace(res.stdout), "\n") {
		var e model.ActivityEvent
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("json line %q: %v", l, err)
		}
		actions = append(actions, e.Action)
	}
	if res.err != nil || strings.Join(actions, ",") != "exec.run,terminal.input" {
		t.Fatalf("json: %v %q", res.err, res.stdout)
	}

	res = runTree(t, hub, denCommand, "activity", "dev", "--since", "1m")
	if res.err != nil || res.stdout != "" || !strings.Contains(res.stderr, "No entries.") {
		t.Fatalf("since: %+v", res)
	}
	if res = runTree(t, hub, denCommand, "activity", "dev", "--since", "yesterday"); res.err == nil {
		t.Fatal("bad --since must fail")
	}
	if c := hub.ActivityCallers(); c[0] != "cli/" {
		t.Fatalf("callers %q", c)
	}
}

func TestDenActivityFollow(t *testing.T) {
	hub := activityHub(t)
	t.Setenv("KNOLL_HOME", tempDir(t))
	cli = clientFlags{}
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	sub := denCommand()
	root.AddCommand(sub)
	var out syncBuffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"den", "--url", hub.URL(), "--token", hub.Token, "activity", "dev", "--follow"})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- root.ExecuteContext(ctx) }()

	waitFor := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(out.String(), want); {
			if time.Now().After(deadline) {
				t.Fatalf("no %q in:\n%s", want, out.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("Uploaded a.txt")
	hub.AddActivity("aaaaaaaaaaaa", model.ActivityEvent{Group: model.ActivityGroupLifecycle, Action: "den.stop", Text: "Stopped"})
	waitFor("Stopped")
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDenActivityMode(t *testing.T) {
	hub := activityHub(t)
	res := runTree(t, hub, denCommand, "activity", "mode", "dev", "detailed", "--retention", "3")
	if res.err == nil || !strings.Contains(res.err.Error(), "add --yes") || !strings.Contains(res.stderr, "40 MB for each hour of desktop use") ||
		!strings.Contains(res.stderr, "stay 3 days") || len(hub.ActivityPuts()) != 0 {
		t.Fatalf("detailed without --yes: %+v", res)
	}
	res = runTree(t, hub, denCommand, "activity", "mode", "dev", "detailed", "--retention", "3", "--max-size", "200", "--clipboard-text", "--yes")
	if res.err != nil || !strings.Contains(res.stdout, "Mode:       detailed (clipboard text on)") || !strings.Contains(res.stdout, "of 200 MB, 3 days") {
		t.Fatalf("detailed: %+v", res)
	}
	puts := hub.ActivityPuts()
	if p := puts[0]; *p.Mode != model.ActivityDetailed || *p.DetailedRetentionDays != 3 || *p.DetailedMaxMB != 200 || !*p.ClipboardText || p.BasicRetentionDays != nil {
		t.Fatalf("put %+v", p)
	}
	res = runTree(t, hub, denCommand, "activity", "mode", "dev", "basic", "--retention", "60")
	if res.err != nil || *hub.ActivityPuts()[1].BasicRetentionDays != 60 {
		t.Fatalf("basic: %+v", res)
	}
	if res = runTree(t, hub, denCommand, "activity", "mode", "dev", "loud"); res.err == nil {
		t.Fatal("bad mode must fail")
	}

	res = runTree(t, hub, denCommand, "activity", "status", "dev", "--json")
	var st model.ActivityStatus
	if res.err != nil || json.Unmarshal([]byte(res.stdout), &st) != nil || st.Events != 4 || st.Settings.BasicRetentionDays != 60 {
		t.Fatalf("status: %+v", res)
	}
}

func TestDenActivityExportVerifyDelete(t *testing.T) {
	hub := activityHub(t)
	dir := tempDir(t)
	file := filepath.Join(dir, "log.csv")
	res := runTree(t, hub, denCommand, "activity", "export", "dev", "--format", "csv", "-o", file)
	b, _ := os.ReadFile(file)
	if res.err != nil || strings.Count(string(b), "\n") != 3 || !strings.Contains(res.stdout, "Saved "+file) {
		t.Fatalf("export: %+v %q", res, b)
	}
	res = runTree(t, hub, denCommand, "activity", "export", "dev", "--detailed", "-o", "-")
	if res.err != nil || strings.Count(res.stdout, "\n") != 4 {
		t.Fatalf("export stdout: %+v", res)
	}

	res = runTree(t, hub, denCommand, "activity", "verify", "dev")
	if res.err != nil || !strings.Contains(res.stdout, "OK: 4 entries checked, newest #4") || !strings.Contains(res.stdout, "Chain basic: 1 to 4") {
		t.Fatalf("verify: %+v", res)
	}

	if res = runTree(t, hub, denCommand, "activity", "delete", "dev"); res.err == nil || !strings.Contains(res.err.Error(), "--confirm") {
		t.Fatalf("delete without --confirm: %+v", res)
	}
	if res = runTree(t, hub, denCommand, "activity", "delete", "dev", "--confirm", "desk"); res.err == nil {
		t.Fatal("delete with a wrong name must fail")
	}
	res = runTree(t, hub, denCommand, "activity", "delete", "dev", "--confirm", "dev")
	if res.err != nil || !strings.Contains(res.stdout, "Deleted the activity log of dev. 0 entries remain.") {
		t.Fatalf("delete: %+v", res)
	}
}
