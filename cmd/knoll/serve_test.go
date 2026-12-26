package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

func writeServerRun(t *testing.T, home string, change func(*update.RunFile)) {
	t.Helper()
	now := time.Now()
	f := update.NewRunFile(update.RunRequest{ID: "job_1", From: "0.2.90", To: "0.2.91", Kind: update.KindCLI, PID: os.Getpid(), Start: update.StartServer}, now)
	f.RestartAt = &now
	change(f)
	if err := update.WriteRun(home, f); err != nil {
		t.Fatal(err)
	}
}

// A `knoll serve` in a terminal that ends because its update failed says where the old version goes on. A service and a
// stop without an update say nothing.
func TestServeTellsThatItGoesBack(t *testing.T) {
	startOld := func(f *update.RunFile) {
		f.Run.Progress.Steps = append(f.Run.Progress.Steps, model.ProgressStep{ID: update.StepStartOld, State: model.StepActive})
	}
	for _, c := range []struct {
		name   string
		change func(*update.RunFile)
		failed bool
		want   bool
	}{
		{"the updater stops the new version", startOld, false, true},
		{"the new version does not start", func(*update.RunFile) {}, true, true},
		{"Ctrl-C while the updater waits for the new version", func(*update.RunFile) {}, false, false},
		{"a service", func(f *update.RunFile) { startOld(f); f.Request.Service = []string{"systemctl", "restart", "knoll"} }, false, false},
	} {
		home := tempDir(t)
		var out bytes.Buffer
		if goesBackNotice(&out, home, c.failed); out.Len() != 0 {
			t.Fatalf("a home without an update: %q", out.String())
		}
		writeServerRun(t, home, c.change)
		goesBackNotice(&out, home, c.failed)
		want := ""
		if c.want {
			want = "The update to v0.2.91 failed. Knoll goes back to v0.2.90, which then runs in the background, not in this terminal.\n" +
				"To find its process id, run knoll ui --open and select Settings, Updates, or read " + update.UpdaterLog(home) + "\n"
		}
		if out.String() != want {
			t.Errorf("%s: %q", c.name, out.String())
		}
	}
}

// `knoll serve` that finds its port in use names the background Knoll of a failed update, when that Knoll answers.
func TestServeNamesTheBackgroundKnoll(t *testing.T) {
	h := newUpdateHost(t, debPlan, false) // the running Knoll of h.home
	addr := os.Getenv("KNOLL_LISTEN")
	_, inUse := net.Listen("tcp", addr)
	if inUse == nil {
		t.Fatal("the port is free")
	}
	hint := func(err error) string { return backgroundHint(context.Background(), h.home, err).Error() }
	if got := hint(inUse); got != inUse.Error() {
		t.Fatalf("without an update: %s", got)
	}
	writeServerRun(t, h.home, func(f *update.RunFile) { f.Run.State, f.ServerPID = model.UpdateRunRolledBack, os.Getpid() })
	want := fmt.Sprintf(". After a failed update, Knoll runs in the background (process %d). To stop it, run: %s", os.Getpid(), update.StopCommand(os.Getpid()))
	if got := hint(fmt.Errorf("local listener: %w", inUse)); !strings.HasSuffix(got, want) {
		t.Fatalf("got %s", got)
	}
	if got := hint(errors.New("no space left on device")); strings.Contains(got, "background") {
		t.Fatalf("another error: %s", got)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("KNOLL_LISTEN", free.Addr().String())
	free.Close() // no Knoll answers: the process id belongs to another program
	if got := hint(inUse); strings.Contains(got, "background") {
		t.Fatalf("no Knoll answers: %s", got)
	}
}
