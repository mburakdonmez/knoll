package agents

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

const goos = runtime.GOOS

// Env describes the machine: the OS, the home folder, env variables and the
// PATH. DetectEnv fills it; tests set it.
type Env struct {
	GOOS     string
	Home     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
}

// DetectEnv returns the Env of this process.
func DetectEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, err
	}
	return Env{GOOS: goos, Home: home, Getenv: os.Getenv, LookPath: exec.LookPath}, nil
}

func (e Env) env(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(k)
}

// envDir is the env variable k when it is an absolute path, else def.
func (e Env) envDir(k, def string) string {
	if v := e.env(k); v != "" && filepath.IsAbs(v) {
		return v
	}
	return def
}

func (e Env) home(parts ...string) string {
	return filepath.Join(append([]string{e.Home}, parts...)...)
}

// configHome is XDG_CONFIG_HOME, else ~/.config (also on macOS and Windows,
// for the tools that use it there).
func (e Env) configHome() string {
	if e.GOOS == "windows" {
		return e.home(".config")
	}
	return e.envDir("XDG_CONFIG_HOME", e.home(".config"))
}

// appData is %APPDATA% on Windows.
func (e Env) appData() string {
	return e.envDir("APPDATA", e.home("AppData", "Roaming"))
}

// sharedSkills is the folder that most harnesses read: ~/.agents/skills.
func (e Env) sharedSkills() string { return e.home(".agents", "skills") }

// Harness is one AI agent harness that Knoll can set up.
type Harness struct {
	ID       string
	Name     string
	Binaries []string
	// Dirs are folders and files that show the harness is installed.
	Dirs func(e Env) []string
	// SkillsDir is the global skills folder; nil: no skills support.
	SkillsDir func(e Env) string
	MCP       *MCPSpec // nil: no MCP support
}

// MCPSpec is where and how a harness keeps its MCP servers.
type MCPSpec struct {
	File   func(e Env) string
	Format string   // FormatJSON, FormatJSONC, FormatTOML or FormatYAML
	Keys   []string // the path of the server map, for example mcpServers
	Entry  func(command string) entry
}

// ServerName is the name of the Knoll MCP server in every harness.
const ServerName = "knoll"

func args() []string { return []string{"mcp"} }

// Entry shapes.
func stdioTyped(c string) entry {
	return entry{{"type", "stdio"}, {"command", c}, {"args", args()}}
}
func plain(c string) entry { return entry{{"command", c}, {"args", args()}} }
func notDisabled(c string) entry {
	return entry{{"command", c}, {"args", args()}, {"disabled", false}}
}

func apps(e Env, names ...string) []string {
	if e.GOOS != "darwin" {
		return nil
	}
	var out []string
	for _, n := range names {
		out = append(out, filepath.Join("/Applications", n+".app"), e.home("Applications", n+".app"))
	}
	return out
}

func claudeDir(e Env) string { return e.envDir("CLAUDE_CONFIG_DIR", e.home(".claude")) }
func codexDir(e Env) string  { return e.envDir("CODEX_HOME", e.home(".codex")) }
func copilotDir(e Env) string {
	return e.envDir("COPILOT_HOME", e.home(".copilot"))
}
func geminiDir(e Env) string {
	if v := e.envDir("GEMINI_CLI_HOME", ""); v != "" {
		return filepath.Join(v, ".gemini")
	}
	return e.home(".gemini")
}
func piDir(e Env) string { return e.envDir("PI_CODING_AGENT_DIR", e.home(".pi", "agent")) }

func vscodeUser(e Env) string {
	switch e.GOOS {
	case "darwin":
		return e.home("Library", "Application Support", "Code", "User")
	case "windows":
		return filepath.Join(e.appData(), "Code", "User")
	}
	return filepath.Join(e.configHome(), "Code", "User")
}

func zedDir(e Env) string {
	switch e.GOOS {
	case "darwin":
		return e.home(".config", "zed")
	case "windows":
		return filepath.Join(e.appData(), "Zed")
	}
	return filepath.Join(e.configHome(), "zed")
}

func devinDir(e Env) string {
	if e.GOOS == "windows" {
		return filepath.Join(e.appData(), "devin")
	}
	return filepath.Join(e.configHome(), "devin")
}

func gooseDir(e Env) string {
	if e.GOOS == "windows" {
		return filepath.Join(e.appData(), "Block", "goose", "config")
	}
	return filepath.Join(e.configHome(), "goose")
}

// openCodeFile is opencode.jsonc when it exists, else opencode.json.
func openCodeFile(e Env) string {
	dir := e.envDir("OPENCODE_CONFIG_DIR", filepath.Join(e.configHome(), "opencode"))
	if _, err := os.Stat(filepath.Join(dir, "opencode.jsonc")); err == nil {
		return filepath.Join(dir, "opencode.jsonc")
	}
	return filepath.Join(dir, "opencode.json")
}

// ampFile is settings.jsonc when it exists, else settings.json.
func ampFile(e Env) string {
	dir := filepath.Join(e.configHome(), "amp")
	if _, err := os.Stat(filepath.Join(dir, "settings.jsonc")); err == nil {
		return filepath.Join(dir, "settings.jsonc")
	}
	return filepath.Join(dir, "settings.json")
}

func shared(e Env) string { return e.sharedSkills() }

// Harnesses is the table of supported harnesses, in UI order.
var Harnesses = []Harness{
	{
		ID: "claude-code", Name: "Claude Code", Binaries: []string{"claude"},
		Dirs:      func(e Env) []string { return []string{claudeDir(e), e.home(".claude.json")} },
		SkillsDir: func(e Env) string { return filepath.Join(claudeDir(e), "skills") },
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: stdioTyped,
			File: func(e Env) string {
				if d := e.envDir("CLAUDE_CONFIG_DIR", ""); d != "" {
					return filepath.Join(d, ".claude.json")
				}
				return e.home(".claude.json")
			}},
	},
	{
		ID: "codex", Name: "OpenAI Codex", Binaries: []string{"codex"},
		Dirs:      func(e Env) []string { return []string{codexDir(e)} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatTOML, Keys: []string{"mcp_servers"}, Entry: plain,
			File: func(e Env) string { return filepath.Join(codexDir(e), "config.toml") }},
	},
	{
		ID: "omp", Name: "omp", Binaries: []string{"omp"},
		Dirs:      func(e Env) []string { return []string{e.home(".omp")} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: stdioTyped,
			File: func(e Env) string { return e.home(".omp", "agent", "mcp.json") }},
	},
	{
		ID: "cursor", Name: "Cursor", Binaries: []string{"cursor", "cursor-agent"},
		Dirs:      func(e Env) []string { return append([]string{e.home(".cursor")}, apps(e, "Cursor")...) },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: plain,
			File: func(e Env) string { return e.home(".cursor", "mcp.json") }},
	},
	{
		ID: "copilot-cli", Name: "GitHub Copilot CLI", Binaries: []string{"copilot"},
		Dirs:      func(e Env) []string { return []string{copilotDir(e)} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"},
			Entry: func(c string) entry {
				return entry{{"type", "local"}, {"command", c}, {"args", args()}, {"tools", []string{"*"}}}
			},
			File: func(e Env) string { return filepath.Join(copilotDir(e), "mcp-config.json") }},
	},
	{
		ID: "vscode", Name: "VS Code", Binaries: []string{"code"},
		Dirs:      func(e Env) []string { return append([]string{vscodeUser(e)}, apps(e, "Visual Studio Code")...) },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSONC, Keys: []string{"servers"}, Entry: stdioTyped,
			File: func(e Env) string { return filepath.Join(vscodeUser(e), "mcp.json") }},
	},
	{
		ID: "gemini", Name: "Gemini CLI", Binaries: []string{"gemini"},
		Dirs:      func(e Env) []string { return []string{filepath.Join(geminiDir(e), "settings.json")} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: plain,
			File: func(e Env) string { return filepath.Join(geminiDir(e), "settings.json") }},
	},
	{
		ID: "opencode", Name: "OpenCode", Binaries: []string{"opencode"},
		Dirs:      func(e Env) []string { return []string{filepath.Join(e.configHome(), "opencode")} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSONC, Keys: []string{"mcp"}, File: openCodeFile,
			Entry: func(c string) entry {
				return entry{{"type", "local"}, {"command", []string{c, "mcp"}}, {"enabled", true}}
			}},
	},
	{
		ID: "windsurf", Name: "Windsurf", Binaries: []string{"windsurf"},
		Dirs: func(e Env) []string {
			return append([]string{devinDir(e), e.home(".codeium", "windsurf")}, apps(e, "Windsurf", "Devin")...)
		},
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: plain,
			File: func(e Env) string { return filepath.Join(devinDir(e), "mcp_config.json") }},
	},
	{
		ID: "zed", Name: "Zed", Binaries: []string{"zed"},
		Dirs:      func(e Env) []string { return append([]string{zedDir(e)}, apps(e, "Zed")...) },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSONC, Keys: []string{"context_servers"}, Entry: plain,
			File: func(e Env) string { return filepath.Join(zedDir(e), "settings.json") }},
	},
	{
		ID: "cline", Name: "Cline", Binaries: []string{"cline"},
		Dirs:      func(e Env) []string { return []string{e.home(".cline")} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: notDisabled,
			File: func(e Env) string {
				return e.home(".cline", "data", "settings", "cline_mcp_settings.json")
			}},
	},
	{
		ID: "kiro", Name: "Kiro", Binaries: []string{"kiro-cli", "kiro"},
		Dirs:      func(e Env) []string { return append([]string{e.home(".kiro")}, apps(e, "Kiro")...) },
		SkillsDir: func(e Env) string { return e.home(".kiro", "skills") },
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: notDisabled,
			File: func(e Env) string { return e.home(".kiro", "settings", "mcp.json") }},
	},
	{
		ID: "amp", Name: "Amp", Binaries: []string{"amp"},
		Dirs:      func(e Env) []string { return []string{filepath.Join(e.configHome(), "amp")} },
		SkillsDir: shared,
		MCP:       &MCPSpec{Format: FormatJSONC, Keys: []string{"amp.mcpServers"}, Entry: plain, File: ampFile},
	},
	{
		ID: "goose", Name: "Goose", Binaries: []string{"goose"},
		Dirs:      func(e Env) []string { return append([]string{gooseDir(e)}, apps(e, "Goose")...) },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatYAML, Keys: []string{"extensions"},
			Entry: func(c string) entry {
				return entry{{"type", "stdio"}, {"name", ServerName}, {"description", "Knoll dens: isolated Linux environments"},
					{"cmd", c}, {"args", args()}, {"enabled", true}, {"envs", map[string]string{}}, {"timeout", 300}}
			},
			File: func(e Env) string { return filepath.Join(gooseDir(e), "config.yaml") }},
	},
	{
		ID: "pi", Name: "Pi", Binaries: []string{"pi"},
		Dirs:      func(e Env) []string { return []string{piDir(e)} },
		SkillsDir: shared,
		MCP: &MCPSpec{Format: FormatJSON, Keys: []string{"mcpServers"}, Entry: plain,
			File: func(e Env) string { return filepath.Join(piDir(e), "mcp.json") }},
	},
}

// HarnessByID returns the harness with id.
func HarnessByID(id string) (Harness, bool) {
	for _, h := range Harnesses {
		if h.ID == id {
			return h, true
		}
	}
	return Harness{}, false
}

// detect returns where the harness shows on this machine, "" when it does not.
func (h Harness) detect(e Env) string {
	if e.LookPath != nil {
		for _, b := range h.Binaries {
			if p, err := e.LookPath(b); err == nil {
				return p
			}
		}
	}
	for _, d := range h.Dirs(e) {
		if _, err := os.Stat(d); err == nil {
			return d
		}
	}
	return ""
}
