package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/model"
)

// agentHome makes a temporary HOME with no agent on the PATH.
func agentHome(t *testing.T) string {
	t.Helper()
	home := tempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", filepath.Join(home, "bin"))
	for _, k := range []string{"XDG_CONFIG_HOME", "APPDATA", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "COPILOT_HOME", "GEMINI_CLI_HOME", "PI_CODING_AGENT_DIR", "OPENCODE_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	return home
}

func runAgents(t *testing.T, home string, args ...string) result {
	t.Helper()
	root := &cobra.Command{Use: "knoll", SilenceUsage: true, SilenceErrors: true}
	root.AddCommand(agentsCommand())
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"agents", "--home", filepath.Join(home, ".knoll"), "--command", "/usr/local/bin/knoll"}, args...))
	err := root.Execute()
	return result{stdout: out.String(), stderr: errOut.String(), err: err}
}

func TestAgentsCLI(t *testing.T) {
	home := agentHome(t)
	// macOS apps in /Applications can show on this machine; nothing else does.
	r := runAgents(t, home, "detect", "--json")
	var found []model.AgentHarness
	if r.err != nil || json.Unmarshal([]byte(r.stdout), &found) != nil {
		t.Fatalf("detect: %+v", r)
	}
	for _, h := range found {
		if h.ID == "codex" {
			t.Fatalf("codex found in an empty home: %+v", h)
		}
	}
	if r := runAgents(t, home, "install"); r.err == nil || !strings.Contains(r.err.Error(), "--all") {
		t.Fatalf("install without agents: %+v", r)
	}
	if _, err := agentIDs(nil, true, func() []string { return nil }); err == nil || !strings.Contains(err.Error(), "no AI agents found") {
		t.Fatalf("--all with none found: %v", err)
	}
	if r := runAgents(t, home, "install", "nope"); r.err == nil || !strings.Contains(r.err.Error(), "claude-code") {
		t.Fatalf("unknown agent: %+v", r)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := runAgents(t, home, "detect"); r.err != nil || !strings.Contains(r.stdout, filepath.Join(home, ".codex")) {
		t.Fatalf("detect codex: %+v", r)
	}
	r = runAgents(t, home, "install", "--all", "--dry-run")
	if r.err != nil || !strings.Contains(r.stdout, "Planned changes") || !strings.Contains(r.stdout, "config.toml") {
		t.Fatalf("dry run: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote: %v", err)
	}
	r = runAgents(t, home, "install", "codex", "--json")
	var res model.AgentResult
	if r.err != nil || json.Unmarshal([]byte(r.stdout), &res) != nil || len(res.Changes) != 6 {
		t.Fatalf("install: %+v %+v", r, res)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if string(b) != "[mcp_servers.knoll]\ncommand = \"/usr/local/bin/knoll\"\nargs = [\"mcp\"]\n" {
		t.Fatalf("config.toml:\n%s", b)
	}
	r = runAgents(t, home, "status", "codex")
	if r.err != nil || !strings.Contains(r.stdout, "5/5") || !strings.Contains(r.stdout, "installed") || strings.Contains(r.stdout, "claude-code") {
		t.Fatalf("status: %+v", r)
	}
	if r = runAgents(t, home, "install", "codex", "--skills-only", "--mcp-only"); r.err == nil {
		t.Fatal("both only flags accepted")
	}
	r = runAgents(t, home, "remove", "codex", "--mcp-only")
	if r.err != nil || !strings.Contains(r.stdout, "remove_mcp") || strings.Contains(r.stdout, "remove_skill") {
		t.Fatalf("remove mcp: %+v", r)
	}
	r = runAgents(t, home, "remove", "--all")
	if r.err != nil || !strings.Contains(r.stdout, "remove_skill") {
		t.Fatalf("remove all: %+v", r)
	}
	if r = runAgents(t, home, "update"); r.err != nil || !strings.Contains(r.stdout, "Nothing to change") {
		t.Fatalf("update: %+v", r)
	}
}
