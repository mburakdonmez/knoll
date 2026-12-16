package model

// States of AgentSkills.State.
const (
	AgentSkillsNone      = "none"      // no Knoll skill in the folder
	AgentSkillsInstalled = "installed" // every skill, at this Knoll version
	AgentSkillsOutdated  = "outdated"  // every skill is there, some from another version
	AgentSkillsPartial   = "partial"   // some skills are missing
)

// States of AgentMCP.State.
const (
	AgentMCPNone      = "none"      // no knoll entry
	AgentMCPInstalled = "installed" // the entry is what Knoll writes now
	AgentMCPDiffers   = "differs"   // a knoll entry with another value
	AgentMCPError     = "error"     // the file cannot be read or parsed (Error)
)

// AgentList is GET /api/v1/agents and `knoll agents status --json`.
type AgentList struct {
	Version    string         `json:"version"`     // the Knoll version of the skills
	Command    string         `json:"command"`     // the knoll binary that MCP entries run
	AutoUpdate bool           `json:"auto_update"` // setting agents_auto_update
	Skills     []AgentSkill   `json:"skills"`
	Harnesses  []AgentHarness `json:"harnesses"`
}

// AgentSkill is one skill that Knoll ships.
type AgentSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// AgentHarness is the state of one AI agent harness on this machine.
type AgentHarness struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Found   bool   `json:"found"`
	FoundAt string `json:"found_at,omitempty"` // the binary or folder that shows it
	// Skills is nil when the harness has no skills support.
	Skills *AgentSkills `json:"skills,omitempty"`
	// MCP is nil when the harness has no MCP support.
	MCP *AgentMCP `json:"mcp,omitempty"`
}

// AgentSkills is the Knoll skills state of a harness.
type AgentSkills struct {
	Dir       string `json:"dir"`
	State     string `json:"state"` // AgentSkills*
	Installed int    `json:"installed"`
	Total     int    `json:"total"`
	Version   string `json:"version,omitempty"` // the oldest installed version
	// Owned: Knoll installed the skills for this harness.
	Owned bool `json:"owned"`
	// SharedWith are the other harnesses that read Dir.
	SharedWith []string `json:"shared_with,omitempty"`
	// Paths are the skill folders that Knoll installed (with its marker).
	Paths []string `json:"paths,omitempty"`
}

// AgentMCP is the Knoll MCP state of a harness.
type AgentMCP struct {
	File   string `json:"file"`
	Format string `json:"format"` // json, jsonc, toml or yaml
	Key    string `json:"key"`    // the path of the entry, for example mcpServers.knoll
	State  string `json:"state"`  // AgentMCP*
	Owned  bool   `json:"owned"`  // Knoll wrote the entry that is in the file
	// Command is the command of the entry in the file.
	Command string `json:"command,omitempty"`
	Error   string `json:"error,omitempty"`
}

// AgentInstallRequest is POST /api/v1/agents/{id}/install. Nil means true.
type AgentInstallRequest struct {
	Skills *bool `json:"skills,omitempty"`
	MCP    *bool `json:"mcp,omitempty"`
}

// AgentChange is one file change of an install, update or remove.
type AgentChange struct {
	Harness string `json:"harness"`
	Action  string `json:"action"` // AgentAction*
	Path    string `json:"path"`
	Detail  string `json:"detail,omitempty"`
}

// Actions of AgentChange.
const (
	AgentActionBackup       = "backup"        // copy the file to <file>.knoll-backup
	AgentActionSetMCP       = "set_mcp"       // add or replace the knoll entry
	AgentActionRemoveMCP    = "remove_mcp"    // remove the knoll entry
	AgentActionInstallSkill = "install_skill" // write a skill folder
	AgentActionRemoveSkill  = "remove_skill"  // delete a skill folder
	AgentActionKeepSkills   = "keep_skills"   // another harness still uses the folder
	AgentActionKeepMCP      = "keep_mcp"      // the knoll entry is not the one Knoll wrote
)

// AgentResult is the response of an install, update or remove.
type AgentResult struct {
	Changes []AgentChange `json:"changes"`
	List    AgentList     `json:"list"`
}
