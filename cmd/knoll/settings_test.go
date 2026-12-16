package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/server"
	"github.com/mburakdonmez/knoll/internal/update"
)

func runSettings(t *testing.T, home string, args ...string) result {
	t.Helper()
	t.Setenv("KNOLL_LISTEN", "")
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(settingsCommand())
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"settings", "--home", home}, args...))
	err := root.Execute()
	return result{stdout: out.String(), stderr: errOut.String(), err: err}
}

func TestSettingsWithoutHub(t *testing.T) {
	home := tempDir(t)
	r := runSettings(t, home, "set", "image_update_mode", "auto")
	if r.err != nil || !strings.Contains(r.stdout, "Set image_update_mode to auto in "+configfile.Path(home)) {
		t.Fatalf("set: %+v", r)
	}
	var mode string
	if ok, err := configfile.Get(home, "image_update_mode", &mode); !ok || err != nil || mode != "auto" {
		t.Fatalf("config.json: %q %v %v", mode, ok, err)
	}
	if r = runSettings(t, home, "set", "update_channel", "beta"); r.err != nil {
		t.Fatal(r.err)
	}
	if s, _ := update.LoadSettings(home); s.Channel != model.UpdateChannelBeta {
		t.Fatalf("update settings: %+v", s)
	}
	if r = runSettings(t, home, "set", "node_name", " desk "); r.err != nil {
		t.Fatal(r.err)
	}
	if r = runSettings(t, home, "set", "start_at_login", "on"); r.err != nil {
		t.Fatal(r.err)
	}
	if r = runSettings(t, home, "set", "engine_auto_update", "off"); r.err != nil {
		t.Fatal(r.err)
	}
	if fc, err := server.ReadFileConfig(home); err != nil || !fc.StartAtLoginOn() || fc.EngineAutoUpdateOn() {
		t.Fatalf("start_at_login and engine_auto_update in config.json: %+v %v", fc, err)
	}
	r = runSettings(t, home)
	for _, want := range []string{"node_name           desk", "image_source        release", "image_update_mode   auto", "update_channel      beta", "agents_auto_update  on", "engine_auto_update  off", "start_at_login      on"} {
		if r.err != nil || !strings.Contains(r.stdout, want) {
			t.Fatalf("print: want %q in %+v", want, r)
		}
	}
	if !strings.Contains(r.stderr, "No knoll serve runs") {
		t.Fatalf("print says where the values come from: %+v", r)
	}

	for _, args := range [][]string{
		{"set", "image_update_mode", "sometimes"},
		{"set", "image_source", "pull"},
		{"set", "update_mode", "never"},
		{"set", "node_name", ""},
		{"set", "theme", "dark"},
		{"set", "start_at_login", "sometimes"},
	} {
		if r = runSettings(t, home, args...); r.err == nil {
			t.Fatalf("%v must be refused", args)
		}
	}
	if ok, _ := configfile.Get(home, "image_source", new(string)); ok {
		t.Fatal("a refused value is not written")
	}
}

func TestSettingsWithHub(t *testing.T) {
	hub := apiclienttest.New(t, "tok")
	u, _ := url.Parse(hub.URL())
	home := tempDir(t)
	if err := os.WriteFile(filepath.Join(home, "local-token"), []byte(hub.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := configfile.Set(home, "listen", u.Host); err != nil {
		t.Fatal(err)
	}

	r := runSettings(t, home, "set", "image_update_mode", "auto")
	if r.err != nil || r.stdout != "Set image_update_mode to auto.\n" {
		t.Fatalf("set: %+v", r)
	}
	if puts := hub.SettingsPuts(); len(puts) != 1 || puts[0].ImageUpdateMode != model.UpdateModeAuto || puts[0].ImageSource != "" {
		t.Fatalf("PUT %+v", puts)
	}
	if ok, _ := configfile.Get(home, "image_update_mode", new(string)); ok {
		t.Fatal("with a hub the CLI does not write config.json")
	}
	if r = runSettings(t, home, "set", "image_source", "pull"); r.err == nil || len(hub.SettingsPuts()) != 1 {
		t.Fatalf("invalid value: %+v", r)
	}
	if r = runSettings(t, home, "set", "start_at_login", "on"); r.err != nil || r.stdout != "Set start_at_login to on.\n" {
		t.Fatalf("set start_at_login: %+v", r)
	}
	if puts := hub.SettingsPuts(); len(puts) != 2 || puts[1].StartAtLogin == nil || !*puts[1].StartAtLogin || puts[1].AgentsAutoUpdate != nil {
		t.Fatalf("PUT %+v", puts)
	}
	r = runSettings(t, home, "--json")
	if r.err != nil || !strings.Contains(r.stdout, `"image_update_mode": "auto"`) || strings.Contains(r.stderr, "No knoll serve") {
		t.Fatalf("print: %+v", r)
	}
}
