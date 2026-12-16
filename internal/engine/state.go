package engine

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// engineState is $KNOLL_HOME/engine/state/state.json.
type engineState struct {
	Installed bool                   `json:"installed"` // setup finished
	Versions  string                 `json:"versions,omitempty"`
	Resources *model.EngineResources `json:"resources,omitempty"` // macOS
	Port      int                    `json:"port,omitempty"`      // Windows
}

func statePath(engineDir string) string { return filepath.Join(engineDir, "state", "state.json") }

func loadState(engineDir string) (engineState, error) {
	var s engineState
	b, err := os.ReadFile(statePath(engineDir))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

func saveState(engineDir string, s engineState) error {
	p := statePath(engineDir)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Components of the engine in engineState.Versions.
const (
	componentDocker = "docker"
	componentGVisor = "gvisor"
	componentLima   = "lima"
)

var componentOrder = []string{componentDocker, componentGVisor, componentLima}

// pinnedVersions are the component versions that this Knoll installs.
func pinnedVersions() map[string]string {
	return map[string]string{componentDocker: dockerVersion, componentGVisor: gvisorRelease, componentLima: limaVersion}
}

func versionsString() string { return formatVersions(pinnedVersions()) }

// parseVersions reads engineState.Versions ("docker 29.9.2, gvisor 20261019.0, lima 2.2.1").
func parseVersions(s string) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(s, ",") {
		if name, v, ok := strings.Cut(strings.TrimSpace(part), " "); ok && v != "" {
			out[name] = strings.TrimSpace(v)
		}
	}
	return out
}

// formatVersions writes engineState.Versions in the order docker, gvisor, lima.
func formatVersions(m map[string]string) string {
	var parts []string
	for _, c := range componentOrder {
		if v := m[c]; v != "" {
			parts = append(parts, c+" "+v)
		}
	}
	return strings.Join(parts, ", ")
}

// recordGVisor notes in the engine state that the engine runs gVisor release.
func recordGVisor(engineDir, release string) error {
	st, err := loadState(engineDir)
	if err != nil {
		return err
	}
	m := parseVersions(st.Versions)
	m[componentGVisor] = release
	st.Versions = formatVersions(m)
	return saveState(engineDir, st)
}
