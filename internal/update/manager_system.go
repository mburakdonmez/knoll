package update

import (
	"context"
	"os"

	"github.com/mburakdonmez/knoll/internal/model"
)

// systemRoot is the root step of a system install, with the way that works now. prompt allows the setup of
// the root helper with a password dialog (Update now). With prompt, the result is also kept for Status.
func (m *Manager) systemRoot(ctx context.Context, prompt bool) *RootStep {
	sys := HostRootSystem(m.rootHelper(), m.cfg.Plan.Target, false)
	if m.cfg.RootSystem != nil {
		sys = m.cfg.RootSystem()
	}
	units := m.cfg.Units
	if units == nil {
		units = HostUnits(m.runner())
	}
	s, err := NewRootStep(ctx, m.runner(), m.cfg.Plan, m.cfg.Home, sys, units, os.Getpid(), prompt)
	if err != nil {
		m.log.Warn("the root step of the system install", "err", err)
	}
	if prompt {
		m.mu.Lock()
		m.root = s
		m.mu.Unlock()
	}
	return s
}

// systemStatus fills the method, the detail and the command of a system install. Caller holds m.mu.
func (m *Manager) systemStatus(st *model.UpdateStatus) {
	s := m.root
	if s == nil {
		return // not known yet: the plan detail stays
	}
	st.Detail = systemDetail(s, s.Way)
	for _, u := range s.Units {
		st.Restarts = append(st.Restarts, u.Name)
		st.RestartsRelay = st.RestartsRelay || u.Relay != ""
	}
	st.RootSetup = s.Way == RootManual || s.Way == RootSetup && s.Prompt
	if s.Way == RootManual {
		st.Method, st.MethodLabel, st.Command = model.UpdateMethodNone, "Manual", ManualCommand
	}
}

// systemManual is the refusal of an upgrade of a system install whose root helper is not set up and cannot
// be set up now. ask: a password dialog on this machine may set it up.
func (m *Manager) systemManual(ctx context.Context, ask bool) error {
	s := m.systemRoot(ctx, ask)
	if s.Way != RootManual {
		return nil
	}
	return &ManualError{Msg: systemDetail(s, RootManual), Command: ManualCommand, RootSetup: true}
}

// rootHelper is the way of this manager to the root helper.
func (m *Manager) rootHelper() *Root {
	if m.cfg.Root != nil {
		return m.cfg.Root
	}
	return &Root{Exe: m.cfg.UpdaterExe}
}

// setupBinaries are the binaries that a setup of the root helper allows: the target of a system install.
func (m *Manager) setupBinaries() []string {
	if m.cfg.Plan.Method == model.UpdateMethodSystem && m.cfg.Plan.Target != "" {
		return []string{m.cfg.Plan.Target}
	}
	return nil
}

// SetupRoot is POST /api/v1/root-helper/setup: the one-time setup of the root helper of this machine.
// A password dialog opens on the desktop of this machine when nobody set it up without one.
func (m *Manager) SetupRoot(ctx context.Context) (model.RootHelperStatus, error) {
	r := m.rootHelper()
	if err := r.Run(ctx, m.setupBinaries(), true, false); err != nil {
		return *r.Status(ctx, m.setupBinaries()), &ManualError{Msg: err.Error(), Command: ManualCommand, RootSetup: true}
	}
	st := r.Status(ctx, m.setupBinaries())
	m.mu.Lock()
	m.helper = st
	m.mu.Unlock()
	if m.cfg.Plan.Method == model.UpdateMethodSystem {
		m.systemRoot(ctx, true)
	}
	if m.cfg.Plan.Method == model.UpdateMethodDeb {
		a := ChooseDebAccess(ctx, m.runner(), m.debSystem(), true)
		m.mu.Lock()
		m.debAccess = &a
		m.mu.Unlock()
	}
	return *st, nil
}

// setPlanned keeps the steps of the run that mode will start, so that the job shows them while it downloads.
func (m *Manager) setPlanned(mode runMode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rel == nil {
		m.planned = nil
		return
	}
	req := NewRequest(m.cfg.Plan, m.cfg.Home, "planned", m.current, m.rel.Version)
	req.Prepared, req.Start, req.Relaunch, req.PID = true, mode.start, mode.relaunch, os.Getpid()
	req.Installed = m.installed
	if mode.start == StartApp {
		req.Launch = &Launch{}
	}
	if m.cfg.Plan.Method == model.UpdateMethodSystem && m.root != nil {
		req.Root = m.root
	}
	steps := runSteps(req)
	for i := range steps {
		if steps[i].ID == StepFetch || steps[i].ID == StepStage {
			steps[i].State = model.StepPending
		}
	}
	m.planned = steps
}

// stepAt makes step id of the planned steps active in m.progress, and the steps before it done. Caller holds m.mu.
func (m *Manager) stepAt(id string) {
	if m.progress == nil || len(m.planned) == 0 {
		return
	}
	steps := append([]model.ProgressStep(nil), m.planned...)
	for i := range steps {
		if steps[i].ID == id {
			steps[i].State = model.StepActive
			m.progress.Steps = steps
			return
		}
		steps[i].State = model.StepDone
	}
}

// stepBytes puts the download sizes on the active step and sets the percent of the whole run. Caller holds m.mu.
func (m *Manager) stepBytes(done, total int64) {
	p := m.progress
	if p == nil || len(p.Steps) == 0 {
		return
	}
	var pct float64
	for i, s := range p.Steps {
		switch s.State {
		case model.StepDone:
			pct += s.Weight
		case model.StepActive:
			p.Steps[i].BytesDone, p.Steps[i].BytesTotal = done, total
			if total > 0 {
				pct += s.Weight * min(float64(done)/float64(total), 1)
			}
		}
	}
	p.Percent = min(pct, 100)
}
