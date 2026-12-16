package apiclienttest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// SetSettings sets what GET /api/v1/settings returns. The image source also
// applies to prepares without a source.
func (h *Hub) SetSettings(s model.Settings) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settings = s
}

// Settings returns the current settings.
func (h *Hub) Settings() model.Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settings
}

// SettingsPuts returns the PUT /api/v1/settings bodies received so far.
func (h *Hub) SettingsPuts() []model.Settings {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.settingsPuts)
}

func (h *Hub) settingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		writeJSON(w, 200, h.settingsView())
	})
	mux.HandleFunc("PUT /api/v1/settings", h.putSettings)
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/node", h.nodeInfo)
}

// settingsView fills the defaults of the update and image settings.
func (h *Hub) settingsView() model.Settings {
	s := h.settings
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	def(&s.NodeName, "laptop")
	def(&s.UpdateMode, model.UpdateModeAsk)
	def(&s.UpdateChannel, model.UpdateChannelStable)
	def(&s.ImageUpdateMode, model.UpdateModeAsk)
	def(&s.ImageSource, model.ImageSourceRelease)
	if s.Links == nil {
		s.Links = []model.NodeLink{}
	}
	return s
}

func oneOf(v string, allowed ...string) bool { return v == "" || slices.Contains(allowed, v) }

func (h *Hub) putSettings(w http.ResponseWriter, r *http.Request) {
	var in model.Settings
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	modes := []string{model.UpdateModeAuto, model.UpdateModeAsk, model.UpdateModeOff}
	switch {
	case !oneOf(in.UpdateMode, modes...), !oneOf(in.ImageUpdateMode, modes...):
		writeError(w, 400, model.ErrBadRequest, "update modes must be auto, ask or off")
		return
	case !oneOf(in.UpdateChannel, model.UpdateChannelStable, model.UpdateChannelBeta):
		writeError(w, 400, model.ErrBadRequest, "update channel must be stable or beta")
		return
	case !oneOf(in.ImageSource, model.ImageSourceRelease, model.ImageSourceBuild):
		writeError(w, 400, model.ErrBadRequest, "image source must be release or build")
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.settingsPuts = append(h.settingsPuts, in)
	set := func(dst *string, v string) {
		if v = strings.TrimSpace(v); v != "" {
			*dst = v
		}
	}
	set(&h.settings.NodeName, in.NodeName)
	set(&h.settings.UpdateMode, in.UpdateMode)
	set(&h.settings.UpdateChannel, in.UpdateChannel)
	set(&h.settings.ImageUpdateMode, in.ImageUpdateMode)
	set(&h.settings.ImageSource, in.ImageSource)
	if in.AgentsAutoUpdate != nil {
		h.settings.AgentsAutoUpdate = in.AgentsAutoUpdate
	}
	if in.EngineAutoUpdate != nil {
		h.settings.EngineAutoUpdate = in.EngineAutoUpdate
	}
	if in.StartAtLogin != nil {
		h.settings.StartAtLogin = in.StartAtLogin
	}
	writeJSON(w, 200, h.settingsView())
}

func (h *Hub) nodeInfo(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	i := h.nodeIndex(node)
	if !known || i < 0 {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	n := h.nodes[i]
	s := h.settingsView()
	var features []string // SetNodeVersion: none, like an old node
	if _, old := h.rec.versions[node]; !old {
		features = model.NodeFeatures()
	}
	writeJSON(w, 200, model.NodeInfo{
		ID: n.ID, Name: n.Name, Version: h.nodeVersion(node), DefaultEngine: n.DefaultEngine, Engines: n.Engines,
		Ready: n.Ready, Images: n.Images, ImageUpdateMode: s.ImageUpdateMode, ImageSource: s.ImageSource, APIFeatures: features,
	})
}
