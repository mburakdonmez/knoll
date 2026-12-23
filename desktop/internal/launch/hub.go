package launch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Hub is the small part of the local hub API the desktop shell needs.
type Hub struct {
	base  string
	token string
	http  *http.Client
}

// NewHub returns a client of the hub at base (http://127.0.0.1:7777).
func NewHub(base, token string) *Hub {
	return &Hub{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 10 * time.Second}}
}

// Base is the base URL of the hub.
func (h *Hub) Base() string { return h.base }

// Token is the local token.
func (h *Hub) Token() string { return h.token }

// Settings is GET /api/v1/settings.
func (h *Hub) Settings(ctx context.Context) (model.Settings, error) {
	var s model.Settings
	err := h.do(ctx, http.MethodGet, "/api/v1/settings", nil, &s)
	return s, err
}

// PutSettings is PUT /api/v1/settings.
func (h *Hub) PutSettings(ctx context.Context, s model.Settings) (model.Settings, error) {
	var out model.Settings
	err := h.do(ctx, http.MethodPut, "/api/v1/settings", s, &out)
	return out, err
}

// Nodes is GET /api/v1/nodes.
func (h *Hub) Nodes(ctx context.Context) ([]model.NodeSummary, error) {
	var n []model.NodeSummary
	err := h.do(ctx, http.MethodGet, "/api/v1/nodes", nil, &n)
	return n, err
}

// Profiles is GET /api/v1/profiles.
func (h *Hub) Profiles(ctx context.Context) ([]model.Profile, error) {
	var p []model.Profile
	err := h.do(ctx, http.MethodGet, "/api/v1/profiles", nil, &p)
	return p, err
}

// UseProfile is POST /api/v1/profiles/{name}/use.
func (h *Hub) UseProfile(ctx context.Context, name string) error {
	return h.do(ctx, http.MethodPost, "/api/v1/profiles/"+url.PathEscape(name)+"/use", nil, nil)
}

// Links is GET /api/v1/links.
func (h *Hub) Links(ctx context.Context) ([]model.NodeLink, error) {
	var l []model.NodeLink
	err := h.do(ctx, http.MethodGet, "/api/v1/links", nil, &l)
	return l, err
}

// NotchData reads the dens and counts the running and queued jobs of every online node;
// a node that does not answer is left out. A node can come twice (this machine as "local" and
// "self", a team node through two profiles): each den and job counts once, local view first.
func (h *Hub) NotchData(ctx context.Context) (dens []NodeDen, jobs NotchJobs, err error) {
	nodes, err := h.Nodes(ctx)
	if err != nil {
		return nil, NotchJobs{}, err
	}
	nodes = localFirst(nodes)
	type view struct {
		dens []model.Den
		jobs []model.Job
	}
	views := make([]view, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		if !n.Online {
			continue
		}
		base := "/api/v1/nodes/" + url.PathEscape(cmp.Or(n.Ref, n.ID)) + "/api/v1"
		wg.Go(func() {
			if h.do(ctx, http.MethodGet, base+"/dens", nil, &views[i].dens) != nil {
				views[i].dens = nil
			}
			if h.do(ctx, http.MethodGet, base+"/jobs", nil, &views[i].jobs) != nil {
				views[i].jobs = nil
			}
		})
	}
	wg.Wait()
	seenDen, seenJob := map[[2]string]bool{}, map[[2]string]bool{}
	for i, n := range nodes {
		for _, b := range views[i].dens {
			if k := [2]string{n.ID, b.ID}; !seenDen[k] {
				seenDen[k] = true
				dens = append(dens, NodeDen{Den: b, NodeRef: cmp.Or(n.Ref, n.ID), NodeName: n.Name})
			}
		}
		for _, j := range views[i].jobs {
			if k := [2]string{n.ID, j.ID}; !seenJob[k] {
				seenJob[k] = true
				switch j.State {
				case model.JobRunning:
					jobs.Running++
				case model.JobQueued:
					jobs.Queued++
				}
			}
		}
	}
	return dens, jobs, nil
}

// Snapshot is one read of the hub state the tray and the notch view show.
type Snapshot struct {
	Settings model.Settings
	Nodes    []model.NodeSummary
	Profiles []model.Profile
	Links    []model.NodeLink
	Updates  *model.UpdateStatus // nil when the server has no updater
}

// Snapshot reads settings, nodes, profiles, links and the update status.
func (h *Hub) Snapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	var err error
	if snap.Settings, err = h.Settings(ctx); err != nil {
		return Snapshot{}, err
	}
	if snap.Nodes, err = h.Nodes(ctx); err != nil {
		return Snapshot{}, err
	}
	if snap.Profiles, err = h.Profiles(ctx); err != nil {
		return Snapshot{}, err
	}
	if snap.Links, err = h.Links(ctx); err != nil {
		return Snapshot{}, err
	}
	var u model.UpdateStatus
	if err := h.do(ctx, http.MethodGet, "/api/v1/updates", nil, &u); err == nil {
		snap.Updates = &u
	}
	return snap, nil
}

// CheckUpdates is POST /api/v1/updates/check.
func (h *Hub) CheckUpdates(ctx context.Context) (model.UpdateStatus, error) {
	var u model.UpdateStatus
	err := h.do(ctx, http.MethodPost, "/api/v1/updates/check", nil, &u)
	return u, err
}

// APIError is a non-2xx answer of the hub.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("hub answered %d", e.Status)
	}
	return fmt.Sprintf("hub answered %d %s: %s", e.Status, e.Code, e.Message)
}

func (h *Hub) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		e := &APIError{Status: resp.StatusCode}
		var eb model.ErrorBody
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&eb) == nil {
			e.Code, e.Message = eb.Error.Code, eb.Error.Message
		}
		return e
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	return nil
}

// Attach returns a client of a Knoll server that already listens on
// listen and accepts the local token of home. The desktop app uses it when
// its own server cannot start because `knoll serve` already runs.
func Attach(ctx context.Context, home, listen string) (*Hub, error) {
	base, err := LoopbackURL(listen)
	if err != nil {
		return nil, err
	}
	token, err := ReadToken(home)
	if err != nil {
		return nil, err
	}
	h := NewHub(base, token)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, err := h.Settings(ctx); err != nil {
		return nil, fmt.Errorf("no Knoll server with this home answers on %s: %w", base, err)
	}
	return h, nil
}

// ProfileItem is one profile line of the tray menu.
type ProfileItem struct {
	Name    string // profile name, for POST /api/v1/profiles/{name}/use
	Label   string
	Current bool
}

// Status is what the tray menu shows.
type Status struct {
	Relay         string        // "Relay: hosting on …", or "" when this process hosts no relay
	Links         []string      // one line per node link
	Engine        string        // one line about the local runtime
	EngineReady   bool          // the local node is up
	RunnerEnabled bool          // this process should run dens
	Profiles      []ProfileItem // in the hub's order
	Updates       bool          // the server has an updater: show "Check for updates…"
	UpdateTo      string        // "Update to v0.3.0…" when one is available, else ""
}

// Equal reports whether the tray shows the same thing for a and b.
func (a Status) Equal(b Status) bool {
	return a.Relay == b.Relay && a.Engine == b.Engine && a.EngineReady == b.EngineReady &&
		a.RunnerEnabled == b.RunnerEnabled && slices.Equal(a.Links, b.Links) && slices.Equal(a.Profiles, b.Profiles) &&
		a.Updates == b.Updates && a.UpdateTo == b.UpdateTo
}

// Describe turns hub answers into tray lines.
func Describe(snap Snapshot) Status {
	s, nodes := snap.Settings, snap.Nodes
	st := Status{RunnerEnabled: s.RunnerEnabled == nil || *s.RunnerEnabled}
	if s.RelayHost != nil && *s.RelayHost {
		st.Relay = "Relay: hosting on " + s.RelayListen
	}
	for _, l := range snap.Links {
		line := "Shared with " + l.TeamName + " on " + relayHost(l.RelayURL)
		switch {
		case l.Connected:
			line += ": connected"
		case l.Error != "":
			line += ": not connected (" + l.Error + ")"
		default:
			line += ": not connected"
		}
		st.Links = append(st.Links, line)
	}
	for _, p := range snap.Profiles {
		label := p.Name
		if !p.Valid {
			label += " (signed out)"
		}
		st.Profiles = append(st.Profiles, ProfileItem{Name: p.Name, Label: label, Current: p.Current})
	}

	var local *model.NodeSummary
	for i := range nodes {
		if nodes[i].Local {
			local = &nodes[i]
			break
		}
	}
	switch {
	case !st.RunnerEnabled:
		st.Engine = "Dens: off on this machine"
	case local == nil:
		st.Engine = "Runtime: not set up"
	case !local.Online:
		st.Engine = "Runtime: node offline"
	case readyEngines(local) == "":
		// The runner keeps the local node listed and retries while no engine answers.
		st.Engine = "Runtime: not set up"
	default:
		st.EngineReady = true
		st.Engine = fmt.Sprintf("Runtime: ready, %d of %d dens running (%s)", local.Dens.Running, local.Dens.Total, readyEngines(local))
		if !local.Ready {
			st.Engine += ", not prepared"
		}
	}
	if u := snap.Updates; u != nil && u.State != model.UpdateUnsupported {
		st.Updates = true
		if u.Latest != "" && (u.State == model.UpdateAvailable || u.State == model.UpdateReady || u.State == model.UpdateError && u.WaitsUntil != nil) {
			st.UpdateTo = "Update to v" + u.Latest + "…"
		}
	}
	return st
}

// readyEngines names the engines of n that answer, the default first.
func readyEngines(n *model.NodeSummary) string {
	var names []string
	for _, e := range n.Engines {
		if e.Ready {
			names = append(names, e.Name)
		}
	}
	return strings.Join(names, ", ")
}

func relayHost(raw string) string {
	if raw == "" {
		return "(no relay URL)"
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}
