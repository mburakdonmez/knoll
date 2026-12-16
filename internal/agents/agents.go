// Package agents installs the Knoll skills and the Knoll MCP server into
// the AI agent harnesses of this machine (Claude Code, Codex, omp, ...), and
// removes them again. It edits only the knoll entry of a config file and
// only the skill folders with its marker.
package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Manager installs and removes Knoll in the harnesses of Env.
type Manager struct {
	Env     Env
	Home    string // $KNOLL_HOME: agents.json remembers what Knoll wrote
	Version string // the version written into the skill markers
	Command string // the knoll binary of the MCP entries

	mu sync.Mutex
}

// Options select what Install and Remove change.
type Options struct {
	Skills bool
	MCP    bool
	DryRun bool // plan only: return the changes, write nothing
}

// state is $KNOLL_HOME/agents.json.
type harnessState struct {
	SkillsDir string          `json:"skills_dir,omitempty"` // Knoll installed the skills here
	MCPFile   string          `json:"mcp_file,omitempty"`
	MCPValue  json.RawMessage `json:"mcp_value,omitempty"` // the entry Knoll wrote
}

type state map[string]harnessState

const stateKey = "harnesses"

func (m *Manager) statePath() string { return filepath.Join(m.Home, "agents.json") }

func (m *Manager) loadState() (state, error) {
	raw, err := configfile.ReadFile(m.statePath())
	if err != nil {
		return nil, err
	}
	st := state{}
	if b, ok := raw[stateKey]; ok {
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, fmt.Errorf("%s: %w", m.statePath(), err)
		}
	}
	return st, nil
}

func (m *Manager) updateState(fn func(st state)) error {
	return configfile.UpdateFile(m.statePath(), func(raw map[string]json.RawMessage) error {
		st := state{}
		if b, ok := raw[stateKey]; ok {
			if err := json.Unmarshal(b, &st); err != nil {
				return err
			}
		}
		fn(st)
		b, err := json.Marshal(st)
		if err != nil {
			return err
		}
		raw[stateKey] = b
		return nil
	})
}

// List returns the state of every harness.
func (m *Manager) List() (model.AgentList, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, err := m.loadState()
	if err != nil {
		return model.AgentList{}, err
	}
	out := model.AgentList{Version: m.Version, Command: m.Command, Skills: []model.AgentSkill{}, Harnesses: []model.AgentHarness{}}
	for _, s := range Skills() {
		out.Skills = append(out.Skills, model.AgentSkill{Name: s.Name, Description: s.Description})
	}
	for _, h := range Harnesses {
		out.Harnesses = append(out.Harnesses, m.status(h, st))
	}
	return out, nil
}

func (m *Manager) status(h Harness, st state) model.AgentHarness {
	out := model.AgentHarness{ID: h.ID, Name: h.Name}
	out.FoundAt = h.detect(m.Env)
	out.Found = out.FoundAt != ""
	hs := st[h.ID]
	if h.SkillsDir != nil {
		dir := h.SkillsDir(m.Env)
		sk := &model.AgentSkills{Dir: dir, Total: len(Skills()), Owned: hs.SkillsDir == dir}
		names := map[string]bool{}
		for _, s := range Skills() {
			names[s.Name] = true
		}
		outdated := false
		for _, is := range scanSkills(dir) {
			sk.Paths = append(sk.Paths, is.Dir)
			if !names[is.Name] {
				outdated = true
				continue
			}
			sk.Installed++
			if is.Version != m.Version {
				outdated = true
			}
			if sk.Version == "" || is.Version < sk.Version {
				sk.Version = is.Version
			}
		}
		switch {
		case sk.Installed == 0:
			sk.State = model.AgentSkillsNone
		case sk.Installed < sk.Total:
			sk.State = model.AgentSkillsPartial
		case outdated:
			sk.State = model.AgentSkillsOutdated
		default:
			sk.State = model.AgentSkillsInstalled
		}
		for _, o := range Harnesses {
			if o.ID != h.ID && o.SkillsDir != nil && o.SkillsDir(m.Env) == dir {
				sk.SharedWith = append(sk.SharedWith, o.ID)
			}
		}
		out.Skills = sk
	}
	if h.MCP != nil {
		file := h.MCP.File(m.Env)
		mc := &model.AgentMCP{File: file, Format: h.MCP.Format, Key: keyPath(h.MCP.Keys, ServerName), State: model.AgentMCPNone}
		cur, found, err := m.current(h)
		switch {
		case err != nil:
			mc.State, mc.Error = model.AgentMCPError, err.Error()
		case found:
			mc.Command = commandOf(cur)
			mc.State = model.AgentMCPDiffers
			if equalJSON(cur, m.want(h)) {
				mc.State = model.AgentMCPInstalled
			}
			mc.Owned = hs.MCPFile == file && equalRaw(cur, hs.MCPValue)
		}
		out.MCP = mc
	}
	return out
}

func (m *Manager) want(h Harness) entry { return h.MCP.Entry(m.Command) }

// current returns the normalized knoll entry of the harness config file.
func (m *Manager) current(h Harness) (any, bool, error) {
	src, _, err := readConfig(h.MCP.File(m.Env))
	if err != nil {
		return nil, false, err
	}
	v, ok, err := formatOf(h.MCP.Format).get(src, h.MCP.Keys, ServerName)
	if err != nil {
		return nil, false, fmt.Errorf("%s does not parse: %w", h.MCP.File(m.Env), err)
	}
	if !ok {
		return nil, false, nil
	}
	n, err := normalize(v)
	return n, true, err
}

func equalJSON(a any, b any) bool {
	na, err := normalize(a)
	if err != nil {
		return false
	}
	nb, err := normalize(b)
	return err == nil && reflect.DeepEqual(na, nb)
}

func equalRaw(a any, raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b any
	if err := json.Unmarshal(raw, &b); err != nil {
		return false
	}
	return equalJSON(a, b)
}

// op is one planned change and the function that makes it.
type op struct {
	change model.AgentChange
	apply  func() error
}

func (m *Manager) harnesses(ids []string) ([]Harness, error) {
	var out []Harness
	for _, id := range ids {
		h, ok := HarnessByID(id)
		if !ok {
			return nil, fmt.Errorf("unknown agent %q", id)
		}
		out = append(out, h)
	}
	return out, nil
}

// Found returns the ids of the harnesses found on this machine.
func (m *Manager) Found() []string {
	var out []string
	for _, h := range Harnesses {
		if h.detect(m.Env) != "" {
			out = append(out, h.ID)
		}
	}
	return out
}

// Install installs the skills and the MCP entry into the harnesses ids. It is
// idempotent: what is already current is not written again.
func (m *Manager) Install(ids []string, o Options) ([]model.AgentChange, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hs, err := m.harnesses(ids)
	if err != nil {
		return nil, err
	}
	var changes []model.AgentChange
	var errs []error
	planned := map[string]bool{} // skill folders already planned by an earlier harness
	for _, h := range hs {
		var ops []op
		if o.Skills && h.SkillsDir != nil {
			ops = append(ops, m.planSkills(h, planned)...)
		}
		var mcpOps []op
		var mcpErr error
		if o.MCP && h.MCP != nil {
			mcpOps, mcpErr = m.planSetMCP(h)
			ops = append(ops, mcpOps...)
		}
		if mcpErr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.Name, mcpErr))
		}
		cs, err := m.run(ops, o.DryRun)
		changes = append(changes, cs...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.Name, err))
			continue
		}
		if o.DryRun {
			continue
		}
		if err := m.updateState(func(st state) {
			s := st[h.ID]
			if o.Skills && h.SkillsDir != nil {
				s.SkillsDir = h.SkillsDir(m.Env)
			}
			if o.MCP && h.MCP != nil && mcpErr == nil {
				v, _ := json.Marshal(m.want(h))
				s.MCPFile, s.MCPValue = h.MCP.File(m.Env), v
			}
			st[h.ID] = s
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return changes, errors.Join(errs...)
}

func (m *Manager) run(ops []op, dry bool) ([]model.AgentChange, error) {
	var done []model.AgentChange
	for _, o := range ops {
		if !dry && o.apply != nil {
			if err := o.apply(); err != nil {
				return done, fmt.Errorf("%s %s: %w", o.change.Action, o.change.Path, err)
			}
		}
		done = append(done, o.change)
	}
	return done, nil
}

// planSkills plans the skill folders that are missing or from another
// version, and the removal of Knoll folders that are no longer shipped.
func (m *Manager) planSkills(h Harness, planned map[string]bool) []op {
	dir := h.SkillsDir(m.Env)
	have := map[string]installedSkill{}
	for _, is := range scanSkills(dir) {
		have[is.Name] = is
	}
	var ops []op
	for _, s := range Skills() {
		p := filepath.Join(dir, s.Name)
		if is, ok := have[s.Name]; (ok && is.Version == m.Version) || planned[p] {
			continue
		}
		planned[p] = true
		detail := "new"
		if is, ok := have[s.Name]; ok {
			detail = "from " + is.Version
		}
		ops = append(ops, op{
			change: model.AgentChange{Harness: h.ID, Action: model.AgentActionInstallSkill, Path: p, Detail: detail + " to " + m.Version},
			apply:  func() error { return installSkill(dir, s, m.Version) },
		})
	}
	names := map[string]bool{}
	for _, s := range Skills() {
		names[s.Name] = true
	}
	for name, is := range have {
		if names[name] || planned[is.Dir] {
			continue
		}
		planned[is.Dir] = true
		ops = append(ops, op{
			change: model.AgentChange{Harness: h.ID, Action: model.AgentActionRemoveSkill, Path: is.Dir, Detail: "no longer shipped"},
			apply:  func() error { return removeSkill(is.Dir) },
		})
	}
	slices.SortFunc(ops, func(a, b op) int {
		if a.change.Path < b.change.Path {
			return -1
		}
		return 1
	})
	return ops
}

// planSetMCP plans the knoll entry of h; nothing when it is current.
func (m *Manager) planSetMCP(h Harness) ([]op, error) {
	file := h.MCP.File(m.Env)
	src, exists, err := readConfig(file)
	if err != nil {
		return nil, err
	}
	f := formatOf(h.MCP.Format)
	want := m.want(h)
	cur, found, err := f.get(src, h.MCP.Keys, ServerName)
	if err != nil {
		return nil, fmt.Errorf("%s does not parse, so Knoll does not change it: %w", file, err)
	}
	if found && equalJSON(cur, want) {
		return nil, nil
	}
	out, err := f.set(src, h.MCP.Keys, ServerName, want)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := checkEdit(f, src, out, h.MCP.Keys, ServerName, want); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var ops []op
	if exists && !fileExists(file+backupSuffix) {
		ops = append(ops, op{change: model.AgentChange{Harness: h.ID, Action: model.AgentActionBackup, Path: file + backupSuffix}})
	}
	detail := "add " + keyPath(h.MCP.Keys, ServerName)
	if found {
		detail = "replace " + keyPath(h.MCP.Keys, ServerName)
	}
	ops = append(ops, op{
		change: model.AgentChange{Harness: h.ID, Action: model.AgentActionSetMCP, Path: file, Detail: detail + ": " + m.Command + " mcp"},
		apply:  func() error { return m.writeIfUnchanged(file, src, out) },
	})
	return ops, nil
}

// writeIfUnchanged writes out when the file still holds src.
func (m *Manager) writeIfUnchanged(file string, src, out []byte) error {
	now, _, err := readConfig(file)
	if err != nil {
		return err
	}
	if string(now) != string(src) {
		return fmt.Errorf("%s changed while Knoll edited it: try again", file)
	}
	return writeConfig(file, out)
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// Remove removes what Knoll installed in the harnesses ids: the skill
// folders with the marker (when no other harness that Knoll set up uses
// them) and the knoll entry when it is still the value Knoll wrote.
func (m *Manager) Remove(ids []string, o Options) ([]model.AgentChange, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hs, err := m.harnesses(ids)
	if err != nil {
		return nil, err
	}
	st, err := m.loadState()
	if err != nil {
		return nil, err
	}
	removing := map[string]bool{}
	for _, h := range hs {
		removing[h.ID] = true
	}
	var changes []model.AgentChange
	var errs []error
	planned := map[string]bool{}
	for _, h := range hs {
		var ops []op
		if o.Skills && h.SkillsDir != nil {
			ops = append(ops, m.planRemoveSkills(h, st, removing, planned)...)
		}
		if o.MCP && h.MCP != nil {
			mo, err := m.planRemoveMCP(h, st[h.ID])
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", h.Name, err))
			}
			ops = append(ops, mo...)
		}
		cs, err := m.run(ops, o.DryRun)
		changes = append(changes, cs...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", h.Name, err))
			continue
		}
		if o.DryRun {
			continue
		}
		if err := m.updateState(func(st state) {
			s := st[h.ID]
			if o.Skills {
				s.SkillsDir = ""
			}
			if o.MCP {
				s.MCPFile, s.MCPValue = "", nil
			}
			if s.SkillsDir == "" && s.MCPFile == "" {
				delete(st, h.ID)
			} else {
				st[h.ID] = s
			}
		}); err != nil {
			errs = append(errs, err)
		}
	}
	return changes, errors.Join(errs...)
}

func (m *Manager) planRemoveSkills(h Harness, st state, removing, planned map[string]bool) []op {
	dir := h.SkillsDir(m.Env)
	var users []string
	for id, s := range st {
		if !removing[id] && s.SkillsDir == dir {
			users = append(users, id)
		}
	}
	slices.Sort(users)
	installed := scanSkills(dir)
	if len(installed) == 0 {
		return nil
	}
	if len(users) > 0 {
		if planned[dir] {
			return nil
		}
		planned[dir] = true
		return []op{{change: model.AgentChange{Harness: h.ID, Action: model.AgentActionKeepSkills, Path: dir,
			Detail: fmt.Sprintf("also set up for %v", users)}}}
	}
	var ops []op
	for _, is := range installed {
		if planned[is.Dir] {
			continue
		}
		planned[is.Dir] = true
		ops = append(ops, op{
			change: model.AgentChange{Harness: h.ID, Action: model.AgentActionRemoveSkill, Path: is.Dir, Detail: is.Version},
			apply:  func() error { return removeSkill(is.Dir) },
		})
	}
	return ops
}

func (m *Manager) planRemoveMCP(h Harness, hs harnessState) ([]op, error) {
	file := h.MCP.File(m.Env)
	src, exists, err := readConfig(file)
	if err != nil || !exists {
		return nil, err
	}
	f := formatOf(h.MCP.Format)
	cur, found, err := f.get(src, h.MCP.Keys, ServerName)
	if err != nil {
		return nil, fmt.Errorf("%s does not parse, so Knoll does not change it: %w", file, err)
	}
	if !found {
		return nil, nil
	}
	ours := (hs.MCPFile == file && equalRaw(cur, hs.MCPValue)) || equalJSON(cur, m.want(h))
	if !ours {
		return []op{{change: model.AgentChange{Harness: h.ID, Action: model.AgentActionKeepMCP, Path: file,
			Detail: keyPath(h.MCP.Keys, ServerName) + " is not the entry Knoll wrote: edit it by hand"}}}, nil
	}
	out, err := f.remove(src, h.MCP.Keys, ServerName)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := checkEdit(f, src, out, h.MCP.Keys, ServerName, nil); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var ops []op
	if !fileExists(file + backupSuffix) {
		ops = append(ops, op{change: model.AgentChange{Harness: h.ID, Action: model.AgentActionBackup, Path: file + backupSuffix}})
	}
	return append(ops, op{
		change: model.AgentChange{Harness: h.ID, Action: model.AgentActionRemoveMCP, Path: file, Detail: "remove " + keyPath(h.MCP.Keys, ServerName)},
		apply:  func() error { return m.writeIfUnchanged(file, src, out) },
	}), nil
}

// Update refreshes what Knoll installed: skills from another version, and
// MCP entries that Knoll wrote with another command. It changes nothing in
// harnesses that Knoll did not set up, and leaves entries that someone
// else changed.
func (m *Manager) Update(dry bool) ([]model.AgentChange, error) {
	m.mu.Lock()
	st, err := m.loadState()
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var changes []model.AgentChange
	var errs []error
	ids := make([]string, 0, len(st))
	for id := range st {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		h, ok := HarnessByID(id)
		if !ok {
			continue
		}
		hs := st[id]
		o := Options{DryRun: dry}
		if h.SkillsDir != nil && hs.SkillsDir != "" && hs.SkillsDir == h.SkillsDir(m.Env) {
			o.Skills = true
		}
		if h.MCP != nil && hs.MCPFile != "" {
			cur, found, err := m.current(h)
			if err == nil && found && equalRaw(cur, hs.MCPValue) && !equalJSON(cur, m.want(h)) {
				o.MCP = true
			}
		}
		if !o.Skills && !o.MCP {
			continue
		}
		cs, err := m.Install([]string{id}, o)
		changes = append(changes, cs...)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return changes, errors.Join(errs...)
}

// DefaultCommand is the stable path of the running knoll binary: the
// knoll on the PATH or in a usual folder when it is this binary (a
// Homebrew or ~/.local/bin link stays valid after an update), else the
// binary itself.
func DefaultCommand(e Env) string {
	exe, err := os.Executable()
	if err != nil {
		return "knoll"
	}
	self, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	name := "knoll"
	if e.GOOS == "windows" {
		name = "knoll.exe"
	}
	var candidates []string
	if e.LookPath != nil {
		if p, err := e.LookPath("knoll"); err == nil {
			if abs, err := filepath.Abs(p); err == nil {
				candidates = append(candidates, abs)
			}
		}
	}
	candidates = append(candidates, e.home(".local", "bin", name), "/opt/homebrew/bin/knoll", "/usr/local/bin/knoll", "/usr/bin/knoll")
	if e.GOOS == "windows" {
		if la := e.env("LOCALAPPDATA"); la != "" {
			candidates = append(candidates, filepath.Join(la, "Knoll", "bin", name))
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && os.SameFile(st, self) {
			return c
		}
	}
	return exe
}
