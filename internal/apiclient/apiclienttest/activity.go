package apiclienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ActivityEstimate is what the fake status reports as the detailed estimate.
var ActivityEstimate = model.ActivityEstimate{DesktopMBPerHour: 40, TerminalMBPerHour: 1}

// activityState keeps the activity logs of the fake dens.
type activityState struct {
	events   map[string][]model.ActivityEvent  // den id -> oldest first
	settings map[string]model.ActivitySettings // den id
	defaults map[string]model.ActivitySettings // node id
	puts     []model.ActivitySettingsRequest   // settings and defaults puts
	callers  []string                          // "client/agent" of every activity call
	changed  chan struct{}                     // closed and replaced by AddActivity
}

func (h *Hub) activity() *activityState {
	if h.act.events == nil {
		h.act = activityState{events: map[string][]model.ActivityEvent{}, settings: map[string]model.ActivitySettings{},
			defaults: map[string]model.ActivitySettings{}, changed: make(chan struct{})}
	}
	return &h.act
}

func defaultActivity() model.ActivitySettings {
	return model.ActivitySettings{Mode: model.ActivityBasic, BasicRetentionDays: 30, BasicMaxMB: 50, DetailedRetentionDays: 7, DetailedMaxMB: 1024}
}

// AddActivity appends entries to the log of a den. Seq, den, hash,
// result and a zero time get values.
func (h *Hub) AddActivity(den string, events ...model.ActivityEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.activity()
	for _, e := range events {
		e.Seq = int64(len(a.events[den]) + 1)
		e.Den = den
		if e.Time.IsZero() {
			e.Time = time.Now().UTC()
		}
		if e.Result == "" {
			e.Result = model.ActivityOK
		}
		e.Hash = fmt.Sprintf("%064x", e.Seq)
		a.events[den] = append(a.events[den], e)
	}
	close(a.changed)
	a.changed = make(chan struct{})
}

// ActivityCallers returns "client/agent" (the X-Knoll-Client and
// X-Knoll-Agent headers) of every activity call so far.
func (h *Hub) ActivityCallers() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.activity().callers)
}

// ActivityEvents returns the log of a den, oldest first.
func (h *Hub) ActivityEvents(den string) []model.ActivityEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.activity().events[den])
}

// ActivityPuts returns the bodies of the settings and defaults puts so far.
func (h *Hub) ActivityPuts() []model.ActivitySettingsRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.activity().puts)
}

// noActivity answers like a node older than the activity feature (set with
// SetNodeVersion) and reports whether it did. It also records the caller.
func (h *Hub) noActivity(w http.ResponseWriter, r *http.Request) bool {
	a := h.activity()
	a.callers = append(a.callers, r.Header.Get(model.HeaderClient)+"/"+r.Header.Get(model.HeaderAgent))
	node, _ := h.nodeID(r.PathValue("node"))
	v, ok := h.rec.versions[node]
	if !ok || model.HasFeature(v, nil, model.FeatureActivity) {
		return false
	}
	_, nodePath, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/")
	writeError(w, 404, model.ErrNotFound, "no such endpoint: "+r.Method+" /"+nodePath)
	return true
}

// activityDenied answers 403 when a relay caller below manager asks for
// detailed entries or a change.
func activityDenied(w http.ResponseWriter, r *http.Request) bool {
	if c := callerOf(r); c != nil && rank(c.role) < rank(model.RoleManager) {
		writeError(w, 403, model.ErrForbidden, "you need manage on this den")
		return true
	}
	return false
}

func (h *Hub) activityStatus(b *model.Den) model.ActivityStatus {
	a := h.activity()
	st := model.ActivityStatus{Den: b.ID, Settings: defaultActivity(), Defaults: defaultActivity(), Estimate: ActivityEstimate, DiskFreePct: 50}
	if s, ok := a.settings[b.ID]; ok {
		st.Settings = s
	}
	if s, ok := a.defaults[b.NodeID]; ok {
		st.Defaults = s
	}
	st.Capturing = st.Settings.Mode == model.ActivityDetailed
	ev := a.events[b.ID]
	st.Events = int64(len(ev))
	if len(ev) > 0 {
		st.Latest, st.Head, st.Oldest = ev[len(ev)-1].Seq, ev[len(ev)-1].Hash, &ev[0].Time
	}
	return st
}

func applySettings(s *model.ActivitySettings, req model.ActivitySettingsRequest) {
	if req.Mode != nil {
		s.Mode = *req.Mode
	}
	if req.ClipboardText != nil {
		s.ClipboardText = *req.ClipboardText
	}
	for _, f := range []struct {
		v   *int
		dst *int
	}{{req.BasicRetentionDays, &s.BasicRetentionDays}, {req.BasicMaxMB, &s.BasicMaxMB},
		{req.DetailedRetentionDays, &s.DetailedRetentionDays}, {req.DetailedMaxMB, &s.DetailedMaxMB}} {
		if f.v != nil {
			*f.dst = *f.v
		}
	}
}

// activityMatch reports whether e passes the filters of GET activity.
func activityMatch(e model.ActivityEvent, q map[string][]string) bool {
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	if e.Detailed && get("detailed") == "" {
		return false
	}
	if g := get("group"); g != "" && !slices.Contains(strings.Split(g, ","), e.Group) {
		return false
	}
	if s := get("actor"); s != "" && !strings.Contains(e.Actor.Label+e.Actor.Email+e.Actor.ID, s) {
		return false
	}
	if s := get("q"); s != "" && !strings.Contains(e.Action+e.Target+e.Text, s) {
		return false
	}
	if s := get("session"); s != "" && e.Session != s {
		return false
	}
	if t, err := time.Parse(time.RFC3339, get("since")); err == nil && e.Time.Before(t) {
		return false
	}
	if t, err := time.Parse(time.RFC3339, get("until")); err == nil && e.Time.After(t) {
		return false
	}
	return true
}

func (h *Hub) activityRoutes(mux *http.ServeMux) {
	const base = "/api/v1/nodes/{node}/api/v1/dens/{id}/activity"
	mux.HandleFunc("GET "+base, h.activityList)
	mux.HandleFunc("GET "+base+"/status", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if !h.noActivity(w, r) {
			writeJSON(w, 200, h.activityStatus(b))
		}
	}))
	mux.HandleFunc("PUT "+base+"/settings", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		var req model.ActivitySettingsRequest
		if h.noActivity(w, r) || activityDenied(w, r) || !decode(w, r, &req) {
			return
		}
		a := h.activity()
		a.puts = append(a.puts, req)
		s := h.activityStatus(b).Settings
		applySettings(&s, req)
		a.settings[b.ID] = s
		writeJSON(w, 200, h.activityStatus(b))
	}))
	mux.HandleFunc("GET "+base+"/export", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		q := r.URL.Query()
		if h.noActivity(w, r) || q.Get("detailed") != "" && activityDenied(w, r) {
			return
		}
		ext := q.Get("format")
		if ext == "" {
			ext = "jsonl"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+b.Name+`-activity.`+ext+`"`)
		enc := json.NewEncoder(w)
		for _, e := range h.activity().events[b.ID] {
			if !activityMatch(e, q) {
				continue
			}
			if ext == "csv" {
				fmt.Fprintf(w, "%d,%s,%s\n", e.Seq, e.Action, e.Text)
			} else {
				_ = enc.Encode(e)
			}
		}
	}))
	mux.HandleFunc("GET "+base+"/verify", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if h.noActivity(w, r) {
			return
		}
		ev := h.activity().events[b.ID]
		out := model.ActivityVerify{OK: true, Checked: int64(len(ev)), Chains: []model.ActivityChain{}}
		if len(ev) > 0 {
			last := ev[len(ev)-1]
			out.Latest = last.Seq
			out.Chains = append(out.Chains, model.ActivityChain{Name: model.ActivityBasic, First: 1, Last: last.Seq, Head: last.Hash})
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+base+"/delete", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		var req model.ActivityDeleteRequest
		if h.noActivity(w, r) || activityDenied(w, r) || !decode(w, r, &req) {
			return
		}
		if req.Confirm != b.Name {
			writeError(w, 400, model.ErrBadRequest, "confirm must be the den name "+b.Name)
			return
		}
		a := h.activity()
		a.events[b.ID] = slices.DeleteFunc(a.events[b.ID], func(e model.ActivityEvent) bool { return e.Group != model.ActivityGroupLog })
		writeJSON(w, 200, h.activityStatus(b))
	}))
	mux.HandleFunc("POST "+base+"/events", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		var rep model.ActivityReport
		if h.noActivity(w, r) || !decode(w, r, &rep) {
			return
		}
		a := h.activity()
		e := model.ActivityEvent{Seq: int64(len(a.events[b.ID]) + 1), Den: b.ID, Time: time.Now().UTC(), Action: rep.Action,
			Target: rep.Target, Text: rep.Text, Details: rep.Details, Result: model.ActivityOK}
		e.Hash = fmt.Sprintf("%064x", e.Seq)
		a.events[b.ID] = append(a.events[b.ID], e)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/activity/defaults", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.noActivity(w, r) {
			return
		}
		node, _ := h.nodeID(r.PathValue("node"))
		s, ok := h.activity().defaults[node]
		if !ok {
			s = defaultActivity()
		}
		writeJSON(w, 200, s)
	})
	mux.HandleFunc("PUT /api/v1/nodes/{node}/api/v1/activity/defaults", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		var req model.ActivitySettingsRequest
		if h.noActivity(w, r) || activityDenied(w, r) || !decode(w, r, &req) {
			return
		}
		node, _ := h.nodeID(r.PathValue("node"))
		a := h.activity()
		a.puts = append(a.puts, req)
		s, ok := a.defaults[node]
		if !ok {
			s = defaultActivity()
		}
		applySettings(&s, req)
		a.defaults[node] = s
		writeJSON(w, 200, s)
	})
}

// activityList is GET activity: newest first; with after and wait it waits
// for newer entries like the node.
func (h *Hub) activityList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	wait, _ := strconv.Atoi(q.Get("wait"))
	deadline := time.After(time.Duration(min(wait, 30)) * time.Second)
	for first := true; ; first = false {
		h.mu.Lock()
		b, known := h.lookup(r.PathValue("node"), r.PathValue("id"))
		if b == nil {
			h.mu.Unlock()
			msg := "den " + r.PathValue("id") + " not found"
			if !known {
				msg = "node " + r.PathValue("node") + " not found"
			}
			writeError(w, 404, model.ErrNotFound, msg)
			return
		}
		if first && (h.noActivity(w, r) || q.Get("detailed") != "" && activityDenied(w, r)) {
			h.mu.Unlock()
			return
		}
		a := h.activity()
		ev := a.events[b.ID]
		page := model.ActivityPage{Events: []model.ActivityEvent{}}
		if len(ev) > 0 {
			page.Latest = ev[len(ev)-1].Seq
		}
		for i := len(ev) - 1; i >= 0; i-- {
			e := ev[i]
			if e.Seq <= after || before > 0 && e.Seq >= before || !activityMatch(e, q) {
				continue
			}
			if len(page.Events) == limit {
				page.Before = page.Events[limit-1].Seq
				break
			}
			page.Events = append(page.Events, e)
		}
		changed := a.changed
		h.mu.Unlock()
		if len(page.Events) > 0 || wait <= 0 || !q.Has("after") {
			writeJSON(w, 200, page)
			return
		}
		select {
		case <-changed:
		case <-deadline:
			writeJSON(w, 200, page)
			return
		case <-r.Context().Done():
			return
		}
	}
}
