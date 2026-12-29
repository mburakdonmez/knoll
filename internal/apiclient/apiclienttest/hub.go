// Package apiclienttest runs an in-memory Knoll hub over httptest for tests
// of the API client, the CLI and the MCP server.
package apiclienttest

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Hub is a fake hub with nodes, dens and files kept in memory.
type Hub struct {
	Server *httptest.Server
	Token  string

	mu       sync.Mutex
	nodes    []model.NodeSummary
	dens     map[string][]*model.Den // by node id
	fs       map[string]*fakeEntry   // node/den/path
	fsCalls  []FSCall
	rootOnly map[string]bool // node/den/path: only as=root may touch it
	archive  []byte          // answer of GET fs/archive when set
	fsClock  int
	inputs   []model.InputRequest
	restarts []string          // den ids of POST restart
	denCalls []string          // "<start|stop|restart|delete> <den id>"
	denFail  map[string]string // den id -> error message of its calls
	denGets  []string          // den ids of GET of one den
	denHook  func(call string) // OnDenCall
	execs    []model.ExecRequest
	resizes  [][2]int
	nextID   int
	execFunc func(model.ExecRequest) model.ExecResult
	maxDens  int
	pending  map[string]int // den id -> GETs left in state creating

	noRuntime    bool
	engines      map[string][]*model.Engine // by node id
	engineTarget map[string]engineTarget    // engine id -> status after busy polls
	engineReqs   []model.EngineActionRequest
	enginesBusy  bool // KeepEnginesBusy
	cancelsBusy  bool // KeepCancelsBusy

	images       map[string]map[string][]*model.ImageStatus // node id -> engine -> rows
	imageReqs    []model.ImageActionRequest
	prepareReqs  []model.PrepareRequest
	jobs         map[string][]*fakeJob // by node id, in queue order
	jobFail      map[string]string     // job kind -> error of the next job of that kind that ends
	nextJob      int
	settings     model.Settings
	settingsPuts []model.Settings
	ports        portState
	rec          recordState
	met          metricState
	act          activityState
	ent          entranceState
	cl           cloneState
	imports      []ImportCall
	creates      []CreateCall
	allowed      map[[2]string][]string // user email, node id -> actions (SetAllowed)

	profiles []model.Profile      // SetProfiles; nil: no such endpoint, as a relay
	missing  []model.MissingNodes // SetMissing; nil: the answers of a hub before 0.3.2
	nodeFail map[string]string    // FailNode: node id -> error of its den list
	idSuffix string               // SetIDSuffix

	relay    relayState
	secrets  secretState
	connects []connectEntrance
	// teamPatches and teamReqs are the PATCH and POST /api/v1/entrances bodies of team entrances.
	teamPatches []model.EntrancePatch
	teamReqs    []model.EntranceRequest
	// relayFeatures is RelayInfo.api_features (SetRelayFeatures); nil reports none.
	relayFeatures []string
	// relayEntrances is RelayInfo.entrances (SetRelayEntrances); quickStatus (403 or 400) refuses a quick route.
	relayEntrances *model.RelayEntrances
	quickStatus    int
}

// New starts a hub that requires token (when not empty) and stops it at test end.
func New(t testing.TB, token string) *Hub {
	t.Helper()
	h := &Hub{
		Token:        token,
		dens:         map[string][]*model.Den{},
		fs:           map[string]*fakeEntry{},
		rootOnly:     map[string]bool{},
		pending:      map[string]int{},
		denFail:      map[string]string{},
		engines:      map[string][]*model.Engine{},
		engineTarget: map[string]engineTarget{},
		images:       map[string]map[string][]*model.ImageStatus{},
		jobs:         map[string][]*fakeJob{},
		jobFail:      map[string]string{},
		relay:        newRelayState(),
	}
	h.Server = httptest.NewServer(h.handler())
	t.Cleanup(h.Server.Close)
	return h
}

// URL is the base URL of the hub.
func (h *Hub) URL() string { return h.Server.URL }

// AddNode adds a node to GET /api/v1/nodes.
func (h *Hub) AddNode(n model.NodeSummary) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nodes = append(h.nodes, n)
}

// SetAllowed sets what one relay user may do on a node, over the Allowed of AddNode.
func (h *Hub) SetAllowed(email, node string, actions ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.allowed == nil {
		h.allowed = map[[2]string][]string{}
	}
	h.allowed[[2]string{email, node}] = actions
}

// SetProfiles sets GET /api/v1/profiles, which only a local hub has.
func (h *Hub) SetProfiles(ps ...model.Profile) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.profiles = ps
}

// SetMissing makes h answer as a local hub 0.3.2 or newer, which tells the profiles and
// teams whose nodes it could not list. Without it h answers as v0.3.1.
func (h *Hub) SetMissing(missing ...model.MissingNodes) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.missing = append([]model.MissingNodes{}, missing...)
}

// SetIDSuffix adds suffix to the id of each new job and recording, as a node that chooses its ids.
func (h *Hub) SetIDSuffix(suffix string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.idSuffix = suffix
}

// FailNode makes the den list of an online node fail with a text that the node chose.
func (h *Hub) FailNode(node, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.nodeFail == nil {
		h.nodeFail = map[string]string{}
	}
	h.nodeFail[node] = text
}

// AddDen adds a den to a node. A NodeID in b stays: a node can send any.
func (h *Hub) AddDen(node string, b model.Den) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if b.NodeID == "" {
		b.NodeID = node
	}
	h.dens[node] = append(h.dens[node], &b)
}

// UpdateDen changes den id of a node.
func (h *Hub) UpdateDen(node, id string, change func(*model.Den)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if b, _ := h.lookup(node, id); b != nil {
		change(b)
	}
}

// SetExec sets what exec returns. The default echoes the command on stdout with exit code 0.
func (h *Hub) SetExec(f func(model.ExecRequest) model.ExecResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.execFunc = f
}

// SetMaxDens makes creates past n dens (on all nodes) fail with quota_exceeded.
func (h *Hub) SetMaxDens(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.maxDens = n
}

// Inputs returns the input requests received so far.
func (h *Hub) Inputs() []model.InputRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]model.InputRequest(nil), h.inputs...)
}

// Restarts returns the den ids of the restart calls so far.
func (h *Hub) Restarts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.restarts)
}

// DenCalls returns the start, stop, restart and delete calls so far, as
// "stop <den id>". It has the calls that failed too.
func (h *Hub) DenCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.denCalls)
}

// FailDen makes start, stop, restart and delete of a den answer 409 with msg.
func (h *Hub) FailDen(id, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.denFail[id] = msg
}

// OnDenCall runs f before each start, stop, restart and delete call, with the
// text that DenCalls records for it.
func (h *Hub) OnDenCall(f func(call string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.denHook = f
}

// DenGets returns the den ids of the requests for one den so far.
func (h *Hub) DenGets() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.denGets)
}

// SetDeleteOnStop changes DeleteOnStop of a den, as another user can.
func (h *Hub) SetDeleteOnStop(node, id string, on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if b, _ := h.lookup(node, id); b != nil {
		b.DeleteOnStop = on
	}
}

// Execs returns the exec requests received so far.
func (h *Hub) Execs() []model.ExecRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]model.ExecRequest(nil), h.execs...)
}

// Resizes returns the terminal resize messages received so far.
func (h *Hub) Resizes() [][2]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][2]int(nil), h.resizes...)
}

// ScreenWidth and ScreenHeight are the size of fake screenshots.
const (
	ScreenWidth  = 64
	ScreenHeight = 40
)

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeErrorDetail(w, status, model.ErrorDetail{Code: code, Message: msg})
}

func writeErrorDetail(w http.ResponseWriter, status int, d model.ErrorDetail) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(model.ErrorBody{Error: d})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *Hub) authorized(r *http.Request) bool {
	if h.Token == "" {
		return true
	}
	return r.Header.Get("Authorization") == "Bearer "+h.Token || r.URL.Query().Get("token") == h.Token
}

// nodeID maps a node ref or id to the node id.
func (h *Hub) nodeID(ref string) (string, bool) {
	for _, n := range h.nodes {
		if n.Ref == ref || n.ID == ref {
			return n.ID, true
		}
	}
	return ref, false
}

// lookup returns the node's den and whether the node exists.
func (h *Hub) lookup(ref, id string) (*model.Den, bool) {
	node, known := h.nodeID(ref)
	for _, b := range h.dens[node] {
		if b.ID == id {
			return b, true
		}
	}
	return nil, known
}

func (h *Hub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/nodes", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := []model.NodeSummary{}
		c := callerOf(r)
		for _, n := range h.nodes {
			if c == nil || n.TeamID == "" || (c.team != nil && n.TeamID == c.team.ID) {
				if c != nil {
					if own, ok := h.allowed[[2]string{c.user.Email, n.ID}]; ok {
						n.Allowed = own
					}
				}
				out = append(out, n)
			}
		}
		if h.missing != nil && r.URL.Query().Get("missing") == "true" {
			writeJSON(w, 200, model.NodeList{Nodes: out, Missing: h.missing})
			return
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.profiles == nil {
			writeError(w, 404, model.ErrNotFound, "no such endpoint")
			return
		}
		writeJSON(w, 200, h.profiles)
	})
	mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		if c := callerOf(r); c != nil {
			h.mu.Lock()
			defer h.mu.Unlock()
			if team := r.Header.Get("X-Knoll-Team"); team != "" && h.teamByRef(team) == nil {
				writeError(w, 404, model.ErrNotFound, "no such team")
				return
			}
			writeJSON(w, 200, h.relayMe(c))
			return
		}
		writeJSON(w, 200, model.Me{Context: "local", Version: "test"})
	})
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
			return
		}
		out := []model.Den{}
		for _, b := range h.dens[node] {
			out = append(out, *b)
		}
		writeJSON(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/dens", h.listAll)
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens", h.create)
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens/{id}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		h.denGets = append(h.denGets, b.ID)
		if left := h.pending[b.ID]; left > 0 {
			h.pending[b.ID] = left - 1
		} else if b.State == model.StateCreating {
			b.State = model.StateRunning
		}
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("DELETE /api/v1/nodes/{node}/api/v1/dens/{id}", h.denCall("delete", func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		// An older node ignores forget and deletes the den.
		v, set := h.rec.versions[b.NodeID]
		if !set || model.HasFeature(v, nil, model.FeatureDenForget) {
			forget := r.URL.Query().Get("forget") == "true"
			if forget {
				h.denCalls[len(h.denCalls)-1] = "forget " + b.ID
			}
			if b.EngineOther && !forget {
				writeErrorDetail(w, 409, model.ErrorDetail{Code: model.ErrConflict, Detail: model.DetailEngineOther, Engine: b.Engine,
					Message: "den " + b.Name + ": " + b.Error})
				return
			}
			if forget && !b.EngineOther {
				writeError(w, 409, model.ErrConflict, "den "+b.Name+" is not in another engine")
				return
			}
		}
		list := h.dens[b.NodeID]
		for i := range list {
			if list[i] == b {
				h.dens[b.NodeID] = append(list[:i:i], list[i+1:]...)
				break
			}
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/start", h.denCall("start", func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		b.State = model.StateRunning
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/stop", h.denCall("stop", func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		b.State = model.StateStopped
		if b.DeleteOnStop {
			h.dens[b.NodeID] = slices.DeleteFunc(h.dens[b.NodeID], func(x *model.Den) bool { return x == b })
			out := *b
			out.Deleted = true
			writeJSON(w, 200, out)
			return
		}
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/restart", h.denCall("restart", func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		b.State = model.StateRunning
		h.restarts = append(h.restarts, b.ID)
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("PATCH /api/v1/nodes/{node}/api/v1/dens/{id}", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		var req model.UpdateDenRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		if req.DeleteOnStop != nil {
			if *req.DeleteOnStop && b.State != model.StateRunning {
				writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State)+": turn on Delete when stopped only while it runs")
				return
			}
			b.DeleteOnStop = *req.DeleteOnStop
		}
		writeJSON(w, 200, b)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/exec", h.withDen(h.exec))
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens/{id}/screenshot", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if b.Kind != model.KindDesktop {
			writeError(w, 409, model.ErrConflict, "den "+b.Name+" has no display")
			return
		}
		img := image.NewRGBA(image.Rect(0, 0, ScreenWidth, ScreenHeight))
		img.Set(1, 1, color.RGBA{R: 255, A: 255})
		w.Header().Set("Content-Type", "image/png")
		_ = png.Encode(w, img)
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/input", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if b.Kind != model.KindDesktop {
			writeError(w, 409, model.ErrConflict, "den "+b.Name+" has no display")
			return
		}
		var in model.InputRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeError(w, 400, model.ErrBadRequest, err.Error())
			return
		}
		h.inputs = append(h.inputs, in)
		node, _ := h.nodeID(r.PathValue("node"))
		v, old := h.rec.versions[node]
		if old && !model.HasFeature(v, nil, model.FeatureTyping) {
			w.WriteHeader(204)
			return
		}
		// A node before human_input knows and answers only the old mode names.
		oldNames := old && !model.HasFeature(v, nil, model.FeatureHumanInput)
		if oldNames && (in.Typing != nil && in.Typing.Mode == model.TypingHuman || in.Motion != nil && in.Motion.Mode == model.MotionHuman) {
			writeError(w, 400, model.ErrBadRequest, "unknown mode human")
			return
		}
		var res model.InputResult
		if typing, err := in.ResolveTyping(); err == nil && (in.Action == model.InputType || in.Action == model.InputKey) {
			res.Mode, res.Keys = typing.Mode, len(strings.Fields(in.Keys))+utf8.RuneCountInString(in.Text)
		}
		if motion, err := in.ResolveMotion(); err == nil && motion.Mode != model.MotionInstant {
			x, y := in.X, in.Y
			if in.Action == model.InputDrag {
				x, y = in.ToX, in.ToY
			}
			res.Mode, res.Steps, res.StepsPerSec = motion.Mode, motion.DurationMS*motion.StepsPerSec/1000, motion.StepsPerSec
			res.DurationMS, res.Final = int64(motion.DurationMS), &model.Position{X: x, Y: y}
		}
		if oldNames && res.Mode == model.TypingHuman {
			res.Mode = model.LegacyTypingHuman
			if in.Motion != nil {
				res.Mode = model.LegacyMotionHuman
			}
		}
		writeJSON(w, 200, res)
	}))
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens/{id}/logs", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, "logs of %s tail=%s\n", b.Name, r.URL.Query().Get("tail"))
	}))
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens/{id}/terminal", h.terminal)
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/engines", h.listEngines)
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/engines/{id}", h.engineAction)
	h.imageRoutes(mux)
	h.fsRoutes(mux)
	h.jobRoutes(mux)
	h.settingsRoutes(mux)
	h.portRoutes(mux)
	h.recordRoutes(mux)
	h.metricRoutes(mux)
	h.activityRoutes(mux)
	h.entranceRoutes(mux)
	h.cloneRoutes(mux)
	h.archiveRoutes(mux)

	h.relayRoutes(mux)
	h.secretRoutes(mux)
	h.connectRoutes(mux)

	return h.withCaller(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		down := h.noRuntime
		h.mu.Unlock()
		if down && r.URL.Path != "/api/v1/dens" && strings.Contains(r.URL.Path, "/api/v1/dens") {
			writeError(w, 503, model.ErrUnavailable, NoRuntimeMessage)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

// NoRuntimeMessage is what den calls answer when SetNoRuntime is on.
const NoRuntimeMessage = "No runtime on this node. Set one up in Runtimes."

// SetNoRuntime makes every den call answer 503 unavailable, like a node without a ready engine.
func (h *Hub) SetNoRuntime(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.noRuntime = on
}

// SetEngines sets the engines of a node.
func (h *Hub) SetEngines(node string, engines []model.Engine) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := make([]*model.Engine, len(engines))
	for i := range engines {
		e := engines[i]
		list[i] = &e
	}
	h.engines[node] = list
}

// KeepEnginesBusy keeps an install or a start busy until a cancel. A test that interrupts one needs it: else the
// polls of the command can end the install before the interrupt arrives.
func (h *Hub) KeepEnginesBusy() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enginesBusy = true
}

// KeepCancelsBusy makes the cancel of an install or a start never end. Its step is "Canceling".
func (h *Hub) KeepCancelsBusy() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enginesBusy, h.cancelsBusy = true, true
}

// EngineActions returns the engine actions received so far, as "id:action".
func (h *Hub) EngineActions() []model.EngineActionRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]model.EngineActionRequest(nil), h.engineReqs...)
}

// enginePolls is how many GET /engines a busy engine stays busy.
const enginePolls = 2

func (h *Hub) listEngines(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	out := []model.Engine{}
	for _, e := range h.engines[node] {
		if t, ok := h.engineTarget[e.ID]; ok && !h.enginesBusy {
			t.left--
			if t.left <= 0 {
				e.Status, e.Progress = t.status, nil
				delete(h.engineTarget, e.ID)
			} else {
				e.Progress = &model.Progress{Step: "Downloading", Percent: float64(100 * (enginePolls - t.left) / enginePolls)}
				h.engineTarget[e.ID] = t
			}
		}
		out = append(out, *e)
	}
	writeJSON(w, 200, out)
}

type engineTarget struct {
	status model.EngineStatus
	left   int
}

func (h *Hub) engineAction(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, _ := h.nodeID(r.PathValue("node"))
	id := r.PathValue("id")
	var e *model.Engine
	for _, x := range h.engines[node] {
		if x.ID == id {
			e = x
		}
	}
	if e == nil {
		writeError(w, 404, model.ErrNotFound, "runtime "+id+" not found")
		return
	}
	var req model.EngineActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	allowed := false
	for _, a := range e.Actions {
		allowed = allowed || a == req.Action
	}
	if !allowed {
		writeError(w, 409, model.ErrConflict, fmt.Sprintf("%s is not possible while runtime %s is %s", req.Action, id, e.Status))
		return
	}
	h.engineReqs = append(h.engineReqs, req)
	busy := func(now, then model.EngineStatus) {
		e.Status = now
		e.Progress = &model.Progress{Step: "Starting"}
		h.engineTarget[e.ID] = engineTarget{status: then, left: enginePolls}
	}
	switch req.Action {
	case model.EngineActionInstall:
		busy(model.EngineInstalling, model.EngineStopped)
	case model.EngineActionStart:
		busy(model.EngineStarting, model.EngineRunning)
	case model.EngineActionSetDefault:
		for _, x := range h.engines[node] {
			x.Default = x == e
		}
		if i := h.nodeIndex(node); i >= 0 {
			h.nodes[i].DefaultEngine = e.ID
		}
		if e.Status != model.EngineRunning {
			busy(model.EngineStarting, model.EngineRunning)
		}
	case model.EngineActionStop:
		e.Status = model.EngineStopped
	case model.EngineActionRemove:
		e.Status, e.Default = model.EngineNotInstalled, false
	case model.EngineActionCancel:
		if _, ok := h.engineTarget[e.ID]; ok && h.cancelsBusy {
			e.Progress = &model.Progress{Step: "Canceling"}
		} else if ok {
			delete(h.engineTarget, e.ID)
			e.Status, e.Progress = model.EngineNotInstalled, nil
		}
	case model.EngineActionRefresh:
	case model.EngineActionSetIsolation:
		e.DefaultIsolation = req.Isolation
	case model.EngineActionAddGVisor, model.EngineActionUpdateGVisor, model.EngineActionRemoveGVisor:
		j := h.enqueue(node, &fakeJob{job: model.Job{Kind: model.JobRuntime, Title: "gVisor", Engine: e.ID, Target: req.Action}})
		e.JobID = j.job.ID
	}
	if req.Endpoint != "" {
		e.Endpoint = req.Endpoint
	}
	if req.Resources != nil {
		e.Resources = req.Resources
	}
	writeJSON(w, 200, e)
}

func (h *Hub) withDen(f func(http.ResponseWriter, *http.Request, *model.Den)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		b, known := h.lookup(r.PathValue("node"), r.PathValue("id"))
		if b == nil {
			if !known {
				writeError(w, 404, model.ErrNotFound, "node "+r.PathValue("node")+" not found")
				return
			}
			writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
			return
		}
		f(w, r, b)
	}
}

// denCall is withDen for a call that DenCalls records and FailDen can fail.
func (h *Hub) denCall(name string, f func(http.ResponseWriter, *http.Request, *model.Den)) http.HandlerFunc {
	call := h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		h.denCalls = append(h.denCalls, name+" "+b.ID)
		if msg := h.denFail[b.ID]; msg != "" {
			writeError(w, 409, model.ErrConflict, msg)
			return
		}
		f(w, r, b)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		hook := h.denHook
		h.mu.Unlock()
		if hook != nil {
			hook(name + " " + r.PathValue("id"))
		}
		call(w, r)
	}
}

// listAll is GET /api/v1/dens over the nodes the caller sees; offline nodes add an error.
func (h *Hub) listAll(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	filter := r.URL.Query().Get("node")
	c := callerOf(r)
	out := model.DenList{Dens: []model.DenEntry{}, Errors: []model.DenListError{}}
	for _, n := range h.nodes {
		if c != nil && n.TeamID != "" && (c.team == nil || n.TeamID != c.team.ID) {
			continue
		}
		ref := n.Ref
		if ref == "" {
			ref = n.ID
		}
		if filter != "" && filter != ref {
			continue
		}
		switch {
		case !n.Online && !n.Local:
			out.Errors = append(out.Errors, model.DenListError{NodeRef: ref, NodeName: n.Name, Error: "node is offline"})
			continue
		case h.noRuntime:
			out.Errors = append(out.Errors, model.DenListError{NodeRef: ref, NodeName: n.Name, Error: NoRuntimeMessage})
			continue
		case h.nodeFail[n.ID] != "":
			out.Errors = append(out.Errors, model.DenListError{NodeRef: ref, NodeName: n.Name, Error: h.nodeFail[n.ID]})
			continue
		}
		via := n.Via
		if via == "" && n.Local {
			via = "local"
		}
		for _, b := range h.dens[n.ID] {
			out.Dens = append(out.Dens, model.DenEntry{
				Den: *b, NodeRef: ref, NodeID: n.ID, NodeName: n.Name,
				Profile: n.Profile, TeamID: n.TeamID, TeamName: n.TeamName, Via: via,
			})
		}
	}
	if h.missing != nil {
		out.Missing = h.missing
		for _, m := range h.missing {
			if filter == "" {
				out.Errors = append(out.Errors, model.DenListError{NodeRef: m.Ref, NodeName: m.Name(), Error: m.Error, Profile: m.Profile})
			}
		}
	}
	writeJSON(w, 200, out)
}

// CreateCall is a POST /api/v1/dens that made a den.
type CreateCall struct {
	Node string // node id
	Team string // X-Knoll-Team of a relay call
	model.CreateDenRequest
}

// Creates returns the calls that made a den so far.
func (h *Hub) Creates() []CreateCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.creates)
}

func (h *Hub) create(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	var req model.CreateDenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	if req.Kind != model.KindDesktop && req.Kind != model.KindShell {
		writeError(w, 400, model.ErrBadRequest, fmt.Sprintf("unknown kind %q", req.Kind))
		return
	}
	total := 0
	for _, list := range h.dens {
		total += len(list)
	}
	if h.maxDens > 0 && total >= h.maxDens {
		writeError(w, 403, model.ErrQuotaExceeded, fmt.Sprintf("your plan allows %d dens", h.maxDens))
		return
	}
	engine := req.Engine
	if engine == "" {
		engine = h.defaultEngine(node)
	}
	if img := h.image(node, engine, req.Kind); img != nil && req.Image == "" && img.Status != model.ImageReady && img.Status != model.ImageOutdated {
		writeErrorDetail(w, 409, model.ErrorDetail{
			Code: model.ErrConflict, Message: fmt.Sprintf("the %s image is not ready on runtime %s", req.Kind, engine),
			Detail: model.DetailImageMissing, Kind: req.Kind, Engine: engine,
		})
		return
	}
	h.nextID++
	b := &model.Den{
		ID:        fmt.Sprintf("%012x", h.nextID),
		Name:      req.Name,
		NodeID:    node,
		Kind:      req.Kind,
		Engine:    engine,
		Isolation: req.Isolation,
		Image:     "knoll/" + string(req.Kind) + ":test",
		State:     model.StateCreating,
		Resources: req.Resources,
		Secrets:   req.Secrets,
		CreatedAt: time.Now().UTC(),

		DeleteOnStop: req.DeleteOnStop,
	}
	if b.Name == "" {
		b.Name = fmt.Sprintf("quick-hare-%d", h.nextID)
	}
	if b.Isolation == "" || b.Isolation == model.RuntimeAuto {
		b.Isolation = model.RuntimeRunsc
	}
	if b.Kind == model.KindDesktop {
		b.Display = &model.Display{Width: ScreenWidth, Height: ScreenHeight}
		if req.Display != nil {
			b.Display = req.Display
		}
	}
	if i := h.nodeIndex(node); i >= 0 {
		if ne := h.nodes[i].Engine(engine); ne != nil && ne.DefaultResources != nil {
			def := ne.DefaultResources.Shell
			if b.Kind == model.KindDesktop {
				def = ne.DefaultResources.Desktop
			}
			if b.Resources.CPUs == 0 {
				b.Resources.CPUs = def.CPUs
			}
			if b.Resources.MemoryMB == 0 {
				b.Resources.MemoryMB = def.MemoryMB
			}
		}
	}
	h.dens[node] = append(h.dens[node], b)
	h.creates = append(h.creates, CreateCall{node, r.Header.Get("X-Knoll-Team"), req})
	h.pending[b.ID] = 1
	writeJSON(w, 201, b)
}

func (h *Hub) exec(w http.ResponseWriter, r *http.Request, b *model.Den) {
	var req model.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	if (len(req.Cmd) == 0) == (req.Shell == "") {
		writeError(w, 400, model.ErrBadRequest, "set exactly one of cmd or shell")
		return
	}
	if b.State != model.StateRunning {
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State))
		return
	}
	h.execs = append(h.execs, req)
	f := h.execFunc
	if f == nil {
		f = func(req model.ExecRequest) model.ExecResult {
			if req.Shell != "" {
				return model.ExecResult{Stdout: req.Shell + "\n"}
			}
			return model.ExecResult{Stdout: strings.Join(req.Cmd, " ") + "\n"}
		}
	}
	writeJSON(w, 200, f(req))
}

// terminal echoes binary frames back and answers resize text frames with
// a binary "resized CxR" line. Input "exit\r" closes the session normally.
func (h *Hub) terminal(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	b, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
	h.mu.Unlock()
	if b == nil {
		writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := r.Context()
	_ = c.Write(ctx, websocket.MessageBinary, []byte("size "+r.URL.Query().Get("cols")+"x"+r.URL.Query().Get("rows")+"\n"))
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			var msg struct {
				Type       string
				Cols, Rows int
			}
			if json.Unmarshal(data, &msg) == nil && msg.Type == "resize" {
				h.mu.Lock()
				h.resizes = append(h.resizes, [2]int{msg.Cols, msg.Rows})
				h.mu.Unlock()
				_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"ack"}`))
				_ = c.Write(ctx, websocket.MessageBinary, fmt.Appendf(nil, "resized %dx%d\n", msg.Cols, msg.Rows))
			}
			continue
		}
		if string(data) == "exit\r" {
			_ = c.Close(websocket.StatusNormalClosure, "")
			return
		}
		if err := c.Write(ctx, websocket.MessageBinary, data); err != nil {
			return
		}
	}
}
