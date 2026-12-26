package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// A `knoll serve` in a terminal that the user stops during its update says what the update does, and tells the updater.
func TestServeTellsTheUpdateThatTheUserStops(t *testing.T) {
	startOld := func(f *update.RunFile) {
		f.Run.Progress.Steps = append(f.Run.Progress.Steps, model.ProgressStep{ID: update.StepStartOld, State: model.StepActive})
	}
	for _, c := range []struct {
		name   string
		change func(*update.RunFile)
		mark   bool
		want   string
	}{
		{"during the install", func(f *update.RunFile) { f.RestartAt = nil }, true, "The update to v0.2.91 goes on, but it does not start Knoll."},
		{"while the updater waits for the new version", func(*update.RunFile) {}, true, "The update to v0.2.91 goes on, but it does not start Knoll."},
		{"the updater stops it", startOld, false, "The update to v0.2.91 failed."},
		{"a service", func(f *update.RunFile) { f.Request.Service = []string{"systemctl", "restart", "knoll"} }, false, ""},
		{"the run ended", func(f *update.RunFile) { f.Run.State = model.UpdateRunSucceeded }, false, ""},
	} {
		home := tempDir(t)
		writeServerRun(t, home, c.change)
		var out bytes.Buffer
		stopNotice(&out, home)
		if got := out.String(); !strings.HasPrefix(got, c.want) || c.want == "" && got != "" {
			t.Errorf("%s: %q", c.name, got)
		}
		if _, err := os.Stat(filepath.Join(update.UpdaterDir(home, "job_1"), "stopped")); (err == nil) != c.mark {
			t.Errorf("%s: the mark: %v", c.name, err)
		}
	}
}

// `knoll serve` that finds its port in use names the process id that the Knoll at this port tells, and no other one.
func TestServeNamesTheKnollAtItsPort(t *testing.T) {
	home := tempDir(t)
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	pid, code := 4744, http.StatusOK
	knoll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("request %s", r.URL)
		}
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(model.Me{Version: "v0.2.90", PID: pid})
	}))
	defer knoll.Close()
	addr := knoll.Listener.Addr().String()
	_, inUse := net.Listen("tcp", addr)
	if inUse == nil {
		t.Fatal("the port is free")
	}
	hint := func(home string, err error) string {
		return strings.TrimPrefix(portHint(context.Background(), home, addr, err).Error(), err.Error())
	}
	want := ". Knoll v0.2.90 runs there with the process id 4744. If it runs in the background, stop it with: " + update.StopCommand(4744)
	if got := hint(home, fmt.Errorf("local listener: %w", inUse)); got != want {
		t.Errorf("got %q", got)
	}
	if got := hint(home, errors.New("no space left on device")); got != "" {
		t.Errorf("another error: %q", got)
	}
	if got := hint(tempDir(t), inUse); got != "" {
		t.Errorf("a home that never ran: %q", got)
	}
	if pid = 0; hint(home, inUse) != "" {
		t.Error("a Knoll that does not tell its process id")
	}
	if pid, code = 4744, http.StatusUnauthorized; hint(home, inUse) != "" {
		t.Error("the Knoll of another home")
	}
	if knoll.Close(); hint(home, inUse) != "" {
		t.Error("no Knoll answers")
	}
}
