package apiclienttest

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Sizes the fake GET clone/source reports unless SetCloneSource says else.
const (
	CloneRootFSBytes = 300 << 20
	CloneImageBytes  = 1 << 30
	CloneHomeBytes   = 200 << 20
)

// cloneState keeps the clone facts of the fake nodes.
type cloneState struct {
	sources map[string]model.CloneSource // den id -> GET clone/source (SetCloneSource)
	reqs    []model.CloneRequest         // bodies of POST dens/{id}/clone
}

// fakeClone ties a den_clone job to its two dens.
type fakeClone struct {
	srcNode, dstNode string
	src, clone       *model.Den
}

func (h *Hub) clone() *cloneState {
	if h.cl.sources == nil {
		h.cl.sources = map[string]model.CloneSource{}
	}
	return &h.cl
}

// SetCloneSource sets the answer of GET clone/source of a den (Den and Ports are filled in).
func (h *Hub) SetCloneSource(den string, s model.CloneSource) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clone().sources[den] = s
}

// CloneRequests returns the bodies of the clone calls so far.
func (h *Hub) CloneRequests() []model.CloneRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.clone().reqs)
}

func (h *Hub) cloneSource(b *model.Den) model.CloneSource {
	s, ok := h.clone().sources[b.ID]
	if !ok {
		s = model.CloneSource{HomeVolume: true, RootFSBytes: CloneRootFSBytes, ImageBytes: CloneImageBytes, HomeBytes: CloneHomeBytes}
		if i := h.nodeIndex(b.NodeID); i >= 0 {
			s.LinkScoped, s.Arch = h.nodes[i].TeamID != "", h.nodes[i].Arch
		}
	}
	s.Den = *b
	s.Ports = []model.Port{}
	for _, m := range []map[int]*model.Port{h.ports.ports[b.ID], h.ports.udpPorts[b.ID]} {
		for _, p := range m {
			s.Ports = append(s.Ports, *p)
		}
	}
	slices.SortFunc(s.Ports, func(a, b model.Port) int { return a.Port - b.Port })
	return s
}

// noClone answers 404 "no such endpoint" like a node older than the clone feature (SetNodeVersion).
func (h *Hub) noClone(w http.ResponseWriter, r *http.Request, node string) bool {
	v, ok := h.rec.versions[node]
	if !ok || model.HasFeature(v, nil, model.FeatureClone) {
		return false
	}
	writeError(w, 404, model.ErrNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	return true
}

func (h *Hub) cloneRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/dens/{id}/clone/source", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if !h.noClone(w, r, b.NodeID) {
			writeJSON(w, 200, h.cloneSource(b))
		}
	}))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/clones/check", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
			return
		}
		var req model.CloneCheckRequest
		if !h.noClone(w, r, node) && decode(w, r, &req) {
			writeJSON(w, 200, h.clonePlan(node, req.Source, req.Request))
		}
	})
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/dens/{id}/clone", h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if !h.noClone(w, r, b.NodeID) {
			h.startClone(w, r, b)
		}
	}))
}

// clonePlan is the check of target node dst: a short form of the runner's rules.
func (h *Hub) clonePlan(dst string, s model.CloneSource, req model.CloneRequest) model.ClonePlan {
	b := s.Den
	same := req.Node == "" || req.Node == b.NodeID
	p := model.ClonePlan{Engine: req.Engine, Isolation: req.Isolation, Name: req.Name, Steps: []string{}, Blockers: []model.CloneProblem{}, Warnings: []model.CloneProblem{}}
	block := func(code, msg string) { p.Blockers = append(p.Blockers, model.CloneProblem{Code: code, Message: msg}) }
	warn := func(code, msg string) { p.Warnings = append(p.Warnings, model.CloneProblem{Code: code, Message: msg}) }
	if p.Engine == "" {
		p.Engine = h.defaultEngine(dst)
		if same {
			p.Engine = cmp.Or(b.Engine, p.Engine)
		}
	}
	if p.Isolation == "" || p.Isolation == model.RuntimeAuto {
		p.Isolation = b.Isolation
	}
	taken := func(name string) bool {
		return slices.ContainsFunc(h.dens[dst], func(x *model.Den) bool { return x.Name == name })
	}
	if p.Name == "" {
		p.Name = b.Name + "-copy"
		for i := 2; taken(p.Name); i++ {
			p.Name = fmt.Sprintf("%s-copy-%d", b.Name, i)
		}
	} else if taken(p.Name) {
		block(model.CloneProblemNameTaken, fmt.Sprintf("node already has a den %s", p.Name))
	}
	keep := req.RootFS != model.RootFSDrop
	var arch string
	if i := h.nodeIndex(dst); i >= 0 {
		arch = h.nodes[i].Arch
		if e := h.nodes[i].Engine(p.Engine); e != nil && !e.Ready {
			p.Blockers = append(p.Blockers, model.CloneProblem{Code: model.CloneProblemEngineNotReady, Message: "runtime " + p.Engine + " is not ready", Engine: p.Engine})
		}
	}
	switch {
	case b.State == model.StateCreating || b.Clone != nil:
		block(model.CloneProblemState, fmt.Sprintf("den %s is %s", b.Name, map[bool]string{true: "being copied", false: "still being created"}[b.Clone != nil]))
	case !same && !s.LinkScoped:
		block(model.CloneProblemNeedsRelay, "This den is local to this machine. Clone it on this machine, or create it through a team.")
	}
	if keep && s.Arch != "" && arch != "" && s.Arch != arch {
		block(model.CloneProblemArchMismatch, fmt.Sprintf("the files outside /home/knoll are for %s; this runtime runs %s. Do not copy them", s.Arch, arch))
	}
	if !keep {
		if img := h.image(dst, p.Engine, b.Kind); img != nil && img.Status != model.ImageReady && img.Status != model.ImageOutdated {
			p.Blockers = append(p.Blockers, model.CloneProblem{Code: model.CloneProblemImageMissing,
				Message: fmt.Sprintf("the %s image is not ready on runtime %s", b.Kind, p.Engine), Kind: b.Kind, Engine: p.Engine})
		}
		if !s.HomeVolume {
			block(model.CloneProblemNothingToClone, "this den has no home volume: without its other files a clone is a new den. Create one instead")
		}
		warn("root_fs_drop", "Files outside /home/knoll are not copied: the clone starts from the base image.")
	}
	live := req.Live || b.DeleteOnStop // a stop deletes a temporary source
	switch {
	case s.SecretFiles > 0 && b.DeleteOnStop:
		block(model.CloneProblemTemporary, "secret files are in the den and it has Delete when stopped: turn that off first")
	case s.SecretFiles > 0:
		block(model.CloneProblemSecretFiles, "secret files are still in the den: start it once, then clone")
	}
	home := max(s.HomeBytes, 0)
	switch {
	case same && p.Engine == b.Engine:
		p.TransferBytes = home
	case keep:
		p.TransferBytes = s.ImageBytes + s.RootFSBytes + home
	default:
		p.TransferBytes = home
	}
	if b.State == model.StateRunning && !live {
		boot := 10
		if b.Kind == model.KindDesktop {
			boot = 30
		}
		p.DowntimeSec = 10 + int((s.RootFSBytes+home)/(100<<20)) + boot
		p.Steps = append(p.Steps, "stop")
		warn("downtime", fmt.Sprintf("%s stops for about %d s while Knoll copies it.", b.Name, p.DowntimeSec))
	}
	if b.State == model.StateRunning && b.DeleteOnStop {
		warn(model.CloneWarnTemporary, b.Name+" has Delete when stopped: a stop would delete it, so Knoll copies it while it runs.")
	}
	if b.State == model.StateRunning && live {
		warn("live", "Files in /home/knoll can change during the copy: a browser profile or a database file can be damaged.")
	}
	if keep {
		p.Steps = append(p.Steps, "commit")
	}
	p.Steps = append(p.Steps, "home")
	if b.State == model.StateRunning && !live {
		p.Steps = append(p.Steps, "start-source")
	}
	switch {
	case !same:
		p.Steps = append(p.Steps, "prepare", "send-image", "send-home", "finish")
	case p.Engine != b.Engine:
		p.Steps = append(p.Steps, "image", "create")
	default:
		p.Steps = append(p.Steps, "create")
	}
	warn("not_copied", "The clone gets no forwards, entrances, routes or secrets. Port settings are copied.")
	return p
}

func (h *Hub) startClone(w http.ResponseWriter, r *http.Request, b *model.Den) {
	var req model.CloneRequest
	if !decode(w, r, &req) {
		return
	}
	cs := h.clone()
	cs.reqs = append(cs.reqs, req)
	dst := b.NodeID
	if req.Node != "" {
		id, known := h.nodeID(req.Node)
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+req.Node+" not found")
			return
		}
		dst = id
	}
	p := h.clonePlan(dst, h.cloneSource(b), req)
	if len(p.Blockers) > 0 {
		x := p.Blockers[0]
		status, code := 409, model.ErrConflict
		if x.Code == model.CloneProblemNeedsRelay || x.Code == model.CloneProblemOtherTeam {
			status, code = 400, model.ErrBadRequest
		}
		writeErrorDetail(w, status, model.ErrorDetail{Code: code, Message: x.Message, Detail: x.Code, Kind: x.Kind, Engine: x.Engine})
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
	h.nextID++
	c := *b
	c.ID, c.Name, c.NodeID, c.Engine, c.Isolation = fmt.Sprintf("%012x", h.nextID), p.Name, dst, p.Engine, p.Isolation
	c.State, c.CreatedAt, c.Tags, c.Secrets = model.StateCreating, time.Now().UTC(), slices.Clone(b.Tags), nil
	c.DeleteOnStop = req.DeleteOnStop // never the setting of the source
	if req.Resources.CPUs > 0 {
		c.Resources.CPUs = req.Resources.CPUs
	}
	if req.Resources.MemoryMB > 0 {
		c.Resources.MemoryMB = req.Resources.MemoryMB
	}
	clone := &c
	title := "Clone " + b.Name + " to " + c.Name
	if c.Engine != b.Engine {
		title += " on " + engineLabel(c.Engine)
	}
	j := h.enqueue(b.NodeID, &fakeJob{job: model.Job{Kind: model.JobDenClone, Title: title, Engine: c.Engine, Target: c.ID, DenID: b.ID},
		clone: &fakeClone{srcNode: b.NodeID, dstNode: dst, src: b, clone: clone}})
	other := ""
	if dst != b.NodeID {
		other = dst
	}
	c.Clone = &model.DenClone{Role: model.CloneRoleTarget, JobID: j.job.ID, Peer: b.ID}
	if other != "" {
		c.Clone.Node = b.NodeID
	}
	b.Clone = &model.DenClone{Role: model.CloneRoleSource, JobID: j.job.ID, Peer: c.ID, Node: other}
	h.dens[dst] = append(h.dens[dst], clone)
	h.pending[c.ID] = 1 << 30 // GET keeps it creating until the job ends
	writeJSON(w, 202, model.CloneResponse{Job: j.job, Clone: c})
}

// endClone settles the dens of a clone job that ended: a done clone runs,
// any other end removes the clone.
func (h *Hub) endClone(fc *fakeClone, state string) {
	fc.src.Clone = nil
	delete(h.pending, fc.clone.ID)
	if state == model.JobDone {
		fc.clone.State, fc.clone.Clone = model.StateRunning, nil
		return
	}
	h.dens[fc.dstNode] = slices.DeleteFunc(h.dens[fc.dstNode], func(b *model.Den) bool { return b == fc.clone })
}

// cloneProgress is the progress of a running fake clone job.
func cloneProgress(j *fakeJob) *model.Progress {
	step := "Copying /home/knoll"
	if j.clone.srcNode != j.clone.dstNode {
		step = "Sending /home/knoll"
	}
	return &model.Progress{Step: step, Percent: 60, BytesDone: 120 << 20, BytesTotal: CloneHomeBytes, BytesPerSec: 40 << 20, EtaSec: 2}
}
