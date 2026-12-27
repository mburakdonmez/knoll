package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
		{"there is no other version", func(f *update.RunFile) { f.Run.From = f.Run.To }, true, true},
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
			want = "The update to v0.2.91 failed. Knoll goes back to v0.2.90, which then runs in the background, not in this terminal.\n"
			if c.name == "there is no other version" {
				want = "The update to v0.2.91 failed, and Knoll has no copy of another version to go back to. Knoll starts v0.2.91 again in the background, not in this terminal.\n"
			}
			want +=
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

// An updater can start until the job queue is closed. A stop that found no update looks again after that.
func TestServeStopFindsAnUpdateThatStartsDuringTheClose(t *testing.T) {
	home := tempDir(t)
	var out bytes.Buffer
	closed := errors.New("close")
	err := stopServe(&out, home, func() error {
		if out.Len() != 0 {
			t.Errorf("before the update: %q", out.String())
		}
		writeServerRun(t, home, func(f *update.RunFile) { f.RestartAt = nil })
		return closed
	})
	if _, merr := os.Stat(filepath.Join(update.UpdaterDir(home, "job_1"), "stopped")); err != closed || merr != nil {
		t.Errorf("error %v, the mark: %v", err, merr)
	}
	if !strings.HasPrefix(out.String(), "The update to v0.2.91 goes on, but it does not start Knoll.") {
		t.Errorf("notice %q", out.String())
	}

	home = tempDir(t)
	writeServerRun(t, home, func(*update.RunFile) {})
	out.Reset()
	if err := stopServe(&out, home, func() error { return nil }); err != nil || strings.Count(out.String(), "goes on") != 1 {
		t.Errorf("%v, the notice comes one time: %q", err, out.String())
	}
}

// Another program can hold the port of `knoll serve`: it must not get a request, because that would carry the local token.
func TestServeSendsNothingToTheProgramAtItsPort(t *testing.T) {
	home := tempDir(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request %s %s, Authorization %q", r.Method, r.URL, r.Header.Get("Authorization"))
		json.NewEncoder(w).Encode(model.Me{Version: "v0.2.90", PID: 4744})
	}))
	defer other.Close()
	for k, v := range map[string]string{
		"HOME": home, "KNOLL_HOME": home, "KNOLL_LISTEN": other.Listener.Addr().String(), "KNOLL_SECRETS_STORE": "file:plain",
		"DOCKER_HOST": "tcp://127.0.0.1:1", "KNOLL_BUILTIN_ENGINE": "off",
	} {
		t.Setenv(k, v)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rootCmd.SetArgs([]string{"serve"})
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	err := rootCmd.ExecuteContext(ctx)
	if err == nil || !strings.Contains(err.Error(), "is in use by another program") || strings.Contains(err.Error(), "4744") {
		t.Errorf("error %v", err)
	}
}
