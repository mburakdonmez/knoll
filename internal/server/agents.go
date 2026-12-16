package server

import (
	"time"

	"github.com/mburakdonmez/knoll/internal/agents"
	"github.com/mburakdonmez/knoll/internal/buildinfo"
	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
)

// agentManager returns the agents manager of this machine and home.
func (s *Server) agentManager() (*agents.Manager, error) {
	env, err := agents.DetectEnv()
	if err != nil {
		return nil, err
	}
	if s.agentCommand == nil {
		return &agents.Manager{Env: env, Home: s.home, Version: buildinfo.Version, Command: agents.DefaultCommand(env)}, nil
	}
	command := s.agentCommand()
	if command == "" {
		return nil, hub.Conflict("the app is still looking for its knoll command: try again in a few seconds")
	}
	return &agents.Manager{Env: env, Home: s.home, Version: buildinfo.Version, Command: command}, nil
}

// AgentList implements hub.AgentsBackend.
func (s *Server) AgentList() (model.AgentList, error) {
	s.agentsMu.Lock()
	defer s.agentsMu.Unlock()
	return s.agentListLocked()
}

func (s *Server) agentListLocked() (model.AgentList, error) {
	m, err := s.agentManager()
	if err != nil {
		return model.AgentList{}, err
	}
	l, err := m.List()
	if err != nil {
		return l, err
	}
	fc, err := ReadFileConfig(s.home)
	if err != nil {
		return l, err
	}
	l.AutoUpdate = fc.AgentsAutoUpdateOn()
	return l, nil
}

// AgentInstall implements hub.AgentsBackend.
func (s *Server) AgentInstall(id string, req model.AgentInstallRequest) (model.AgentResult, error) {
	if _, ok := agents.HarnessByID(id); !ok {
		return model.AgentResult{}, hub.NotFound("no agent %q", id)
	}
	o := agents.Options{Skills: req.Skills == nil || *req.Skills, MCP: req.MCP == nil || *req.MCP}
	return s.agentRun(func(m *agents.Manager) ([]model.AgentChange, error) { return m.Install([]string{id}, o) })
}

// AgentRemove implements hub.AgentsBackend.
func (s *Server) AgentRemove(id string) (model.AgentResult, error) {
	if _, ok := agents.HarnessByID(id); !ok {
		return model.AgentResult{}, hub.NotFound("no agent %q", id)
	}
	return s.agentRun(func(m *agents.Manager) ([]model.AgentChange, error) {
		return m.Remove([]string{id}, agents.Options{Skills: true, MCP: true})
	})
}

// AgentUpdate implements hub.AgentsBackend.
func (s *Server) AgentUpdate() (model.AgentResult, error) {
	return s.agentRun(func(m *agents.Manager) ([]model.AgentChange, error) { return m.Update(false) })
}

func (s *Server) agentRun(fn func(m *agents.Manager) ([]model.AgentChange, error)) (model.AgentResult, error) {
	s.agentsMu.Lock()
	defer s.agentsMu.Unlock()
	m, err := s.agentManager()
	if err != nil {
		return model.AgentResult{}, err
	}
	changes, runErr := fn(m)
	if runErr != nil {
		return model.AgentResult{}, hub.Conflict("%v", runErr)
	}
	l, err := s.agentListLocked()
	if err != nil {
		return model.AgentResult{}, err
	}
	if changes == nil {
		changes = []model.AgentChange{}
	}
	return model.AgentResult{Changes: changes, List: l}, nil
}

// updateAgents refreshes the skills and MCP entries that Knoll installed,
// when agents_auto_update is on (start of `knoll serve` and the app).
func (s *Server) updateAgents() {
	fc, err := ReadFileConfig(s.home)
	if err != nil || !fc.AgentsAutoUpdateOn() {
		return
	}
	// The desktop app locates its knoll command a few seconds after the start.
	for i := 0; s.agentCommand != nil && s.agentCommand() == "" && i < 60; i++ {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	s.agentsMu.Lock()
	defer s.agentsMu.Unlock()
	m, err := s.agentManager()
	if err != nil {
		s.log.Warn("agents: update", "err", err)
		return
	}
	changes, err := m.Update(false)
	for _, c := range changes {
		s.log.Info("agents: updated", "agent", c.Harness, "action", c.Action, "path", c.Path)
	}
	if err != nil {
		s.log.Warn("agents: update", "err", err)
	}
}
