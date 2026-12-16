package apiclienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/mburakdonmez/knoll/internal/model"
)

// FakeImageSize is SizeBytes of an image the fake prepared.
const FakeImageSize = 900 << 20

// SetImages sets the knoll images of an engine of a node. Once a node
// engine has images, creating a den of a kind whose image is not ready
// (or outdated) on it answers 409 image_missing. Actions are computed from the status.
func (h *Hub) SetImages(node, engine string, images []model.ImageStatus) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.images[node] == nil {
		h.images[node] = map[string][]*model.ImageStatus{}
	}
	list := make([]*model.ImageStatus, len(images))
	for i := range images {
		img := images[i]
		img.Engine = engine
		setImageActions(&img)
		list[i] = &img
	}
	h.images[node][engine] = list
}

// Images returns the images of an engine of a node.
func (h *Hub) Images(node, engine string) []model.ImageStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []model.ImageStatus
	for _, img := range h.images[node][engine] {
		out = append(out, *img)
	}
	return out
}

// ImageActions returns the image action requests received so far.
func (h *Hub) ImageActions() []model.ImageActionRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.imageReqs)
}

// PrepareRequests returns the prepare requests received so far.
func (h *Hub) PrepareRequests() []model.PrepareRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.prepareReqs)
}

func (h *Hub) nodeIndex(id string) int {
	return slices.IndexFunc(h.nodes, func(n model.NodeSummary) bool { return n.ID == id })
}

// defaultEngine is the default engine of a node: the node summary field,
// else the engine marked default, else docker.
func (h *Hub) defaultEngine(node string) string {
	if i := h.nodeIndex(node); i >= 0 && h.nodes[i].DefaultEngine != "" {
		return h.nodes[i].DefaultEngine
	}
	for _, e := range h.engines[node] {
		if e.Default {
			return e.ID
		}
	}
	return model.EngineDocker
}

func (h *Hub) image(node, engine string, kind model.DenKind) *model.ImageStatus {
	for _, img := range h.images[node][engine] {
		if img.Kind == kind {
			return img
		}
	}
	return nil
}

func setImageActions(img *model.ImageStatus) {
	free := len(img.UsedBy) == 0
	switch img.Status {
	case model.ImageQueued, model.ImageDownloading, model.ImageLoading, model.ImageBuilding:
		img.Actions = []string{model.ImageActionCancel}
	case model.ImageReady:
		img.Actions = []string{}
		if free {
			img.Actions = append(img.Actions, model.ImageActionRemove)
		}
	default:
		img.Actions = []string{model.ImageActionPrepare}
		if img.Status == model.ImageOutdated && free {
			img.Actions = append(img.Actions, model.ImageActionRemove)
		}
	}
}

func readyImage(img *model.ImageStatus) {
	img.Status, img.Progress, img.Error, img.OldVersions, img.JobID = model.ImageReady, nil, "", nil, ""
	if img.SizeBytes == 0 {
		img.SizeBytes = FakeImageSize
	}
	setImageActions(img)
}

// releaseMissing is the reason the release source cannot prepare img, or "".
func releaseMissing(img *model.ImageStatus) string {
	if img == nil || img.Status == model.ImageReady || slices.Contains(img.AvailableSources, model.ImageSourceRelease) {
		return ""
	}
	if img.ReleaseDetail != "" {
		return img.ReleaseDetail
	}
	return "no release images"
}

// source is the request source, else the image_source setting, else release.
func (h *Hub) source(s string) string {
	switch {
	case s != "":
		return s
	case h.settings.ImageSource != "":
		return h.settings.ImageSource
	}
	return model.ImageSourceRelease
}

// activeJobs are the queued and running jobs of an image row.
func (h *Hub) activeJobs(node string, img *model.ImageStatus) []model.Job {
	var out []model.Job
	for _, j := range h.jobs[node] {
		if j.img == img && (j.job.State == model.JobQueued || j.job.State == model.JobRunning) {
			out = append(out, j.job)
		}
	}
	return out
}

// queueImage queues the jobs that prepare img from source, after the jobs of after.
func (h *Hub) queueImage(node string, img *model.ImageStatus, source string, after []string) []model.Job {
	prev := img.Status
	if prev == model.ImageError {
		prev = model.ImageMissing
	}
	img.Source, img.Error = source, ""
	base := fakeJob{img: img, prev: prev, job: model.Job{Engine: img.Engine, Target: string(img.Kind)}}
	var out []*fakeJob
	if source == model.ImageSourceBuild {
		j := base
		j.after, j.job.Kind, j.job.Title = after, model.JobImageBuild, "Build "+kindLabel(img.Kind)+" image"
		out = append(out, h.enqueue(node, &j))
	} else {
		dl := base
		dl.after, dl.job.Kind, dl.job.Title = after, model.JobImageDownload, "Download "+kindLabel(img.Kind)+" image"
		out = append(out, h.enqueue(node, &dl))
		ld := base
		ld.after, ld.job.Kind, ld.job.Title = []string{dl.job.ID}, model.JobImageLoad, "Load "+kindLabel(img.Kind)+" image"
		out = append(out, h.enqueue(node, &ld))
	}
	jobs := make([]model.Job, len(out))
	for i, j := range out {
		jobs[i] = j.job
	}
	return jobs
}

func (h *Hub) imageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/images", h.listImages)
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/images/{kind}", h.imageAction)
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/prepare", h.prepare)
}

func (h *Hub) listImages(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	engine := r.URL.Query().Get("engine")
	if engine == "" {
		engine = h.defaultEngine(node)
	}
	out := []model.ImageStatus{}
	for _, img := range h.images[node][engine] {
		out = append(out, *img)
	}
	writeJSON(w, 200, out)
}

func (h *Hub) imageAction(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	var req model.ImageActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	engine := req.Engine
	if engine == "" {
		engine = h.defaultEngine(node)
	}
	kind := model.DenKind(r.PathValue("kind"))
	img := h.image(node, engine, kind)
	if img == nil {
		writeError(w, 404, model.ErrNotFound, fmt.Sprintf("no %s image on runtime %s", kind, engine))
		return
	}
	if !slices.Contains(img.Actions, req.Action) {
		writeError(w, 409, model.ErrConflict, fmt.Sprintf("%s is not possible while the %s image is %s", req.Action, kind, img.Status))
		return
	}
	h.imageReqs = append(h.imageReqs, req)
	switch req.Action {
	case model.ImageActionPrepare:
		source := h.source(req.Source)
		if !slices.Contains(img.AvailableSources, source) {
			msg := "source " + source + " is not available"
			if source == model.ImageSourceRelease {
				msg = "release images are not available: " + releaseMissing(img) + ". Use source build"
			}
			writeError(w, 400, model.ErrBadRequest, msg)
			return
		}
		h.queueImage(node, img, source, nil)
	case model.ImageActionCancel:
		for _, j := range h.jobs[node] {
			if j.img == img && (j.job.State == model.JobQueued || j.job.State == model.JobRunning) {
				h.end(j, model.JobCanceled, "")
			}
		}
		h.advance(node, false)
	case model.ImageActionRemove:
		img.Status, img.SizeBytes, img.OldVersions = model.ImageMissing, 0, nil
		setImageActions(img)
	}
	writeJSON(w, 200, img)
}

// prepare is POST /prepare: a runtime job when the engine is not running, then download+load or build per image.
func (h *Hub) prepare(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	var req model.PrepareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, 400, model.ErrBadRequest, err.Error())
		return
	}
	engine := h.defaultEngine(node)
	makeDefault := false
	if req.Engine != nil {
		engine, makeDefault = req.Engine.ID, req.Engine.MakeDefault
	}
	source := h.source(req.Source)
	if source != model.ImageSourceRelease && source != model.ImageSourceBuild {
		writeError(w, 400, model.ErrBadRequest, fmt.Sprintf("unknown source %q", source))
		return
	}
	for _, kind := range req.Images {
		if kind != model.KindDesktop && kind != model.KindShell {
			writeError(w, 400, model.ErrBadRequest, fmt.Sprintf("unknown image %q", kind))
			return
		}
		if source == model.ImageSourceRelease {
			if why := releaseMissing(h.image(node, engine, kind)); why != "" {
				writeError(w, 400, model.ErrBadRequest, "release images are not available: "+why+". Use source build")
				return
			}
		}
	}
	h.prepareReqs = append(h.prepareReqs, req)

	out := model.PrepareResponse{Jobs: []model.Job{}}
	var after []string
	var engineRow *model.Engine
	for _, e := range h.engines[node] {
		if e.ID == engine {
			engineRow = e
		}
	}
	var runtimeJob *fakeJob
	if engineRow != nil && engineRow.JobID != "" {
		if j := h.findJob(node, engineRow.JobID); j != nil && !jobEnded(j.job.State) {
			runtimeJob = j
		}
	}
	switch {
	case runtimeJob != nil:
		after = []string{runtimeJob.job.ID}
		out.Jobs = append(out.Jobs, runtimeJob.job)
	case engineRow != nil && engineRow.Status != model.EngineRunning:
		action, title := model.EngineActionStart, "Start "
		switch {
		case makeDefault:
			action, title = model.EngineActionSetDefault, "Set up "
		case engineRow.Status == model.EngineNotInstalled:
			action, title = model.EngineActionInstall, "Install "
		}
		j := h.enqueue(node, &fakeJob{makeDefault: makeDefault, job: model.Job{
			Kind: model.JobRuntime, Title: title + engineLabel(engine) + " runtime", Engine: engine, Target: action,
		}})
		engineRow.JobID = j.job.ID
		after = []string{j.job.ID}
		out.Jobs = append(out.Jobs, j.job)
	case makeDefault:
		for _, e := range h.engines[node] {
			e.Default = e.ID == engine
		}
		if i := h.nodeIndex(node); i >= 0 {
			h.nodes[i].DefaultEngine = engine
		}
	}
	if h.images[node] == nil {
		h.images[node] = map[string][]*model.ImageStatus{}
	}
	for _, kind := range req.Images {
		img := h.image(node, engine, kind)
		if img == nil {
			img = &model.ImageStatus{Engine: engine, Kind: kind, Status: model.ImageMissing, Ref: "knoll/" + string(kind) + ":test", AvailableSources: []string{model.ImageSourceRelease, model.ImageSourceBuild}}
			h.images[node][engine] = append(h.images[node][engine], img)
		}
		if img.Status == model.ImageReady {
			continue
		}
		if active := h.activeJobs(node, img); len(active) > 0 {
			out.Jobs = append(out.Jobs, active...)
			continue
		}
		out.Jobs = append(out.Jobs, h.queueImage(node, img, source, after)...)
	}
	// Return the jobs as they are now: a later enqueue can start an earlier job.
	for i := range out.Jobs {
		out.Jobs[i] = h.findJob(node, out.Jobs[i].ID).job
	}
	h.updateNodeReady(node)
	writeJSON(w, 202, out)
}
