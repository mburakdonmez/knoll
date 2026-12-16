package agents

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func testManager(t *testing.T, version string) (*Manager, string) {
	t.Helper()
	home := t.TempDir()
	env := Env{GOOS: "linux", Home: home,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	return &Manager{Env: env, Home: filepath.Join(home, ".knoll"), Version: version, Command: "/usr/local/bin/knoll"}, home
}

func harness(t *testing.T, l model.AgentList, id string) model.AgentHarness {
	t.Helper()
	for _, h := range l.Harnesses {
		if h.ID == id {
			return h
		}
	}
	t.Fatalf("no harness %s", id)
	return model.AgentHarness{}
}

func list(t *testing.T, m *Manager) model.AgentList {
	t.Helper()
	l, err := m.List()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestSkillsAreEmbedded(t *testing.T) {
	var names []string
	for _, s := range Skills() {
		names = append(names, s.Name)
		if s.Description == "" || len(s.Description) > 1024 {
			t.Errorf("%s: description has %d characters", s.Name, len(s.Description))
		}
		if !strings.HasPrefix(s.Name, SkillPrefix) {
			t.Errorf("%s does not start with %s", s.Name, SkillPrefix)
		}
		for _, banned := range []string{"space", "computer", "cua"} {
			for f, b := range s.Files {
				if strings.Contains(strings.ToLower(string(b)), banned) {
					t.Errorf("%s/%s contains %q", s.Name, f, banned)
				}
			}
		}
	}
	want := []string{"knoll", "knoll-admin", "knoll-dens", "knoll-desktop", "knoll-secrets"}
	if !slices.Equal(names, want) {
		t.Errorf("skills %v, want %v", names, want)
	}
}

func TestInstallRemoveEveryHarness(t *testing.T) {
	m, home := testManager(t, "1.0.0")
	// Detection: a config folder shows a harness.
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := m.Found(); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("found %v", got)
	}
	var ids []string
	for _, h := range Harnesses {
		ids = append(ids, h.ID)
	}
	changes, err := m.Install(ids, Options{Skills: true, MCP: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) == 0 {
		t.Fatal("no changes")
	}
	l := list(t, m)
	for _, h := range l.Harnesses {
		if h.MCP != nil && (h.MCP.State != model.AgentMCPInstalled || !h.MCP.Owned || h.MCP.Command != m.Command) {
			t.Errorf("%s: mcp %+v", h.ID, h.MCP)
		}
		if h.Skills != nil && (h.Skills.State != model.AgentSkillsInstalled || h.Skills.Installed != 5 || !h.Skills.Owned) {
			t.Errorf("%s: skills %+v", h.ID, h.Skills)
		}
	}
	// Idempotent.
	again, err := m.Install(ids, Options{Skills: true, MCP: true})
	if err != nil || len(again) != 0 {
		t.Fatalf("second install: %v %v", again, err)
	}
	// Remove one harness of the shared folder: the skills stay.
	changes, err = m.Remove([]string{"codex"}, Options{Skills: true, MCP: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(changes, func(c model.AgentChange) bool { return c.Action == model.AgentActionKeepSkills }) {
		t.Errorf("shared skills not kept: %v", changes)
	}
	l = list(t, m)
	if c := harness(t, l, "codex"); c.MCP.State != model.AgentMCPNone || c.Skills.Installed != 5 || c.Skills.Owned {
		t.Errorf("codex after remove: %+v %+v", c.MCP, c.Skills)
	}
	if _, err := m.Remove(ids, Options{Skills: true, MCP: true}); err != nil {
		t.Fatal(err)
	}
	for _, h := range list(t, m).Harnesses {
		if h.MCP != nil && h.MCP.State != model.AgentMCPNone {
			t.Errorf("%s: mcp left: %+v", h.ID, h.MCP)
		}
		if h.Skills != nil && h.Skills.Installed != 0 {
			t.Errorf("%s: skills left", h.ID)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills")); err != nil {
		t.Errorf("the skills folder itself must stay: %v", err)
	}
}

func TestKeepsForeignThings(t *testing.T) {
	m, home := testManager(t, "1.0.0")
	skills := filepath.Join(home, ".claude", "skills")
	// A folder with a Knoll name but without the marker is the user's.
	mine := filepath.Join(skills, "knoll")
	if err := os.MkdirAll(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := m.Install([]string{"claude-code"}, Options{Skills: true})
	if err == nil || !strings.Contains(err.Error(), "did not install") {
		t.Fatalf("install over a foreign folder: %v", err)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	// An entry that someone changed after the install stays on remove.
	if _, err := m.Install([]string{"claude-code"}, Options{Skills: true, MCP: true}); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".claude.json")
	b, _ := os.ReadFile(file)
	edited := strings.Replace(string(b), `"mcp"`, `"mcp", "--profile", "work"`, 1)
	if err := os.WriteFile(file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := harness(t, list(t, m), "claude-code").MCP; st.State != model.AgentMCPDiffers || st.Owned {
		t.Errorf("edited entry: %+v", st)
	}
	changes, err := m.Remove([]string{"claude-code"}, Options{Skills: true, MCP: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(changes, func(c model.AgentChange) bool { return c.Action == model.AgentActionKeepMCP }) {
		t.Errorf("changed entry removed: %v", changes)
	}
	if b, _ := os.ReadFile(file); string(b) != edited {
		t.Errorf("file changed:\n%s", b)
	}
}

func TestBackupAndBadFile(t *testing.T) {
	m, home := testManager(t, "1.0.0")
	file := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "{\n  \"mcpServers\": {}\n}\n"
	if err := os.WriteFile(file, []byte(orig), 0o640); err != nil {
		t.Fatal(err)
	}
	plan, err := m.Install([]string{"cursor"}, Options{MCP: true, DryRun: true})
	if err != nil || len(plan) != 2 || plan[0].Action != model.AgentActionBackup || plan[1].Action != model.AgentActionSetMCP {
		t.Fatalf("plan %v %v", plan, err)
	}
	if b, _ := os.ReadFile(file); string(b) != orig {
		t.Fatal("dry run wrote the file")
	}
	if _, err := m.Install([]string{"cursor"}, Options{MCP: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file + backupSuffix); string(b) != orig {
		t.Errorf("backup %q", b)
	}
	if st, _ := os.Stat(file); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode())
	}
	if _, err := m.Remove([]string{"cursor"}, Options{MCP: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != orig {
		t.Errorf("after remove:\n%s", b)
	}

	bad := "{ \"mcpServers\": { oops } }"
	if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install([]string{"cursor"}, Options{MCP: true}); err == nil || !strings.Contains(err.Error(), "does not parse") {
		t.Errorf("bad file: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != bad {
		t.Error("bad file changed")
	}
	if st := harness(t, list(t, m), "cursor").MCP; st.State != model.AgentMCPError {
		t.Errorf("state %+v", st)
	}
}

func TestUpdate(t *testing.T) {
	m, home := testManager(t, "1.0.0")
	if _, err := m.Install([]string{"omp", "gemini"}, Options{Skills: true, MCP: true}); err != nil {
		t.Fatal(err)
	}
	// A skill that a later version no longer ships goes on update.
	old := filepath.Join(home, ".agents", "skills", "knoll-old")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, MarkerFile), []byte("1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The user removes the gemini entry by hand: update does not add it again.
	gem := filepath.Join(home, ".gemini", "settings.json")
	if err := os.WriteFile(gem, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Version, m.Command = "1.1.0", "/opt/homebrew/bin/knoll"
	if st := harness(t, list(t, m), "omp"); st.Skills.State != model.AgentSkillsOutdated || st.MCP.State != model.AgentMCPDiffers || !st.MCP.Owned {
		t.Errorf("before update: %+v %+v", st.Skills, st.MCP)
	}
	changes, err := m.Update(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) == 0 {
		t.Fatal("no changes")
	}
	st := harness(t, list(t, m), "omp")
	if st.Skills.State != model.AgentSkillsInstalled || st.Skills.Version != "1.1.0" || st.MCP.State != model.AgentMCPInstalled {
		t.Errorf("after update: %+v %+v", st.Skills, st.MCP)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old skill still there: %v", err)
	}
	if b, _ := os.ReadFile(gem); string(b) != "{}\n" {
		t.Errorf("gemini changed: %s", b)
	}
	// A harness that Knoll did not set up stays untouched.
	if st := harness(t, list(t, m), "claude-code"); st.Skills.Installed != 0 || st.MCP.State != model.AgentMCPNone {
		t.Errorf("claude touched: %+v", st)
	}
}

func TestPaths(t *testing.T) {
	cases := []struct {
		goos, id, skills, mcp string
		env                   map[string]string
	}{
		{"darwin", "vscode", "/h/.agents/skills", "/h/Library/Application Support/Code/User/mcp.json", nil},
		{"linux", "vscode", "/h/.agents/skills", "/x/Code/User/mcp.json", map[string]string{"XDG_CONFIG_HOME": "/x"}},
		{"windows", "vscode", "/h/.agents/skills", "/a/Code/User/mcp.json", map[string]string{"APPDATA": "/a"}},
		{"darwin", "zed", "/h/.agents/skills", "/h/.config/zed/settings.json", nil},
		{"windows", "zed", "/h/.agents/skills", "/a/Zed/settings.json", map[string]string{"APPDATA": "/a"}},
		{"linux", "claude-code", "/c/skills", "/c/.claude.json", map[string]string{"CLAUDE_CONFIG_DIR": "/c"}},
		{"darwin", "claude-code", "/h/.claude/skills", "/h/.claude.json", nil},
		{"linux", "codex", "/h/.agents/skills", "/cx/config.toml", map[string]string{"CODEX_HOME": "/cx"}},
		{"darwin", "omp", "/h/.agents/skills", "/h/.omp/agent/mcp.json", nil},
		{"windows", "goose", "/h/.agents/skills", "/a/Block/goose/config/config.yaml", map[string]string{"APPDATA": "/a"}},
		{"linux", "goose", "/h/.agents/skills", "/h/.config/goose/config.yaml", nil},
		{"windows", "windsurf", "/h/.agents/skills", "/a/devin/mcp_config.json", map[string]string{"APPDATA": "/a"}},
		{"darwin", "kiro", "/h/.kiro/skills", "/h/.kiro/settings/mcp.json", nil},
		{"darwin", "amp", "/h/.agents/skills", "/h/.config/amp/settings.json", nil},
		{"linux", "gemini", "/h/.agents/skills", "/g/.gemini/settings.json", map[string]string{"GEMINI_CLI_HOME": "/g"}},
	}
	for _, c := range cases {
		e := Env{GOOS: c.goos, Home: "/h", Getenv: func(k string) string { return c.env[k] }}
		h, _ := HarnessByID(c.id)
		if got := filepath.ToSlash(h.SkillsDir(e)); got != c.skills {
			t.Errorf("%s %s skills %s, want %s", c.goos, c.id, got, c.skills)
		}
		if got := filepath.ToSlash(h.MCP.File(e)); got != c.mcp {
			t.Errorf("%s %s mcp %s, want %s", c.goos, c.id, got, c.mcp)
		}
	}
}
