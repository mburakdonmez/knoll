package apiclient_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func TestActivityCalls(t *testing.T) {
	hub, c := recordHub(t)
	ctx := ctx(t)
	hub.AddActivity(deskID,
		model.ActivityEvent{Group: model.ActivityGroupLifecycle, Action: "den.start", Text: "Started"},
		model.ActivityEvent{Group: model.ActivityGroupCommands, Action: "exec.run", Target: "ls", Text: "Ran ls"},
		model.ActivityEvent{Group: model.ActivityGroupInput, Action: "terminal.input", Detailed: true, Text: "typed"},
	)

	page, err := c.Activity(ctx, "n1", deskID, apiclient.ActivityQuery{})
	if err != nil || len(page.Events) != 2 || page.Events[0].Action != "exec.run" || page.Latest != 3 {
		t.Fatalf("page: %+v %v", page, err)
	}
	page, err = c.Activity(ctx, "n1", deskID, apiclient.ActivityQuery{Detailed: true, Groups: []string{"input", "commands"}, Limit: 1})
	if err != nil || len(page.Events) != 1 || page.Events[0].Action != "terminal.input" || page.Before != 3 {
		t.Fatalf("detailed page: %+v %v", page, err)
	}
	page, err = c.Activity(ctx, "n1", deskID, apiclient.ActivityQuery{After: 3, Wait: 1})
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("wait: %+v %v", page, err)
	}

	st, err := c.SetActivitySettings(ctx, "n1", deskID, model.ActivitySettingsRequest{Mode: new(model.ActivityDetailed), DetailedRetentionDays: new(3)})
	if err != nil || st.Settings.Mode != model.ActivityDetailed || st.Settings.DetailedRetentionDays != 3 || st.Settings.BasicMaxMB != 50 {
		t.Fatalf("settings: %+v %v", st, err)
	}
	if st, err = c.ActivityStatus(ctx, "n1", deskID); err != nil || st.Events != 3 || !st.Capturing {
		t.Fatalf("status: %+v %v", st, err)
	}

	var buf bytes.Buffer
	name, err := c.ActivityExport(ctx, "n1", deskID, apiclient.ActivityExportOptions{Format: "csv"}, &buf)
	if err != nil || name != "desk-activity.csv" || strings.Count(buf.String(), "\n") != 2 {
		t.Fatalf("export %q: %q %v", name, buf.String(), err)
	}
	v, err := c.VerifyActivity(ctx, "n1", deskID)
	if err != nil || !v.OK || v.Checked != 3 || len(v.Chains) != 1 {
		t.Fatalf("verify: %+v %v", v, err)
	}
	if _, err := c.DeleteActivity(ctx, "n1", deskID, "nope"); !apiclient.IsBadRequest(err) {
		t.Fatalf("delete with a wrong name: %v", err)
	}
	if st, err = c.DeleteActivity(ctx, "n1", deskID, "desk"); err != nil || st.Events != 0 {
		t.Fatalf("delete: %+v %v", st, err)
	}

	d, err := c.SetActivityDefaults(ctx, "n1", model.ActivitySettingsRequest{BasicRetentionDays: new(90)})
	if err != nil || d.BasicRetentionDays != 90 {
		t.Fatalf("set defaults: %+v %v", d, err)
	}
	if d, err = c.ActivityDefaults(ctx, "n1"); err != nil || d.BasicRetentionDays != 90 || d.Mode != model.ActivityBasic {
		t.Fatalf("defaults: %+v %v", d, err)
	}

	callers := hub.ActivityCallers()
	if len(callers) == 0 || slices.ContainsFunc(callers, func(s string) bool { return s != "cli/" }) {
		t.Fatalf("callers %q", callers)
	}
	if _, err := c.WithProgram("mcp", "claude-code").ActivityStatus(ctx, "n1", deskID); err != nil {
		t.Fatal(err)
	}
	if callers = hub.ActivityCallers(); callers[len(callers)-1] != "mcp/claude-code" {
		t.Fatalf("mcp caller %q", callers)
	}

	hub.SetNodeVersion("n1", "0.2.14")
	if _, err := c.ActivityStatus(ctx, "n1", deskID); !apiclient.IsNeedsUpgrade(err) || !strings.Contains(err.Error(), "activity needs Knoll v0.2.15") {
		t.Fatalf("old node: %v", err)
	}
}

func TestActivityFollowWakesOnNewEntries(t *testing.T) {
	hub, c := recordHub(t)
	ctx := ctx(t)
	go func() {
		time.Sleep(100 * time.Millisecond)
		hub.AddActivity(deskID, model.ActivityEvent{Group: model.ActivityGroupLifecycle, Action: "den.stop"})
	}()
	start := time.Now()
	page, err := c.Activity(ctx, "n1", deskID, apiclient.ActivityQuery{After: 0, Wait: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) == 0 {
		page, err = c.Activity(ctx, "n1", deskID, apiclient.ActivityQuery{After: page.Latest, Wait: 5})
	}
	if err != nil || len(page.Events) != 1 || time.Since(start) > 3*time.Second {
		t.Fatalf("follow: %+v %v", page, err)
	}
}
