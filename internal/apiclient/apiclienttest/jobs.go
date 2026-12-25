package apiclienttest

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// jobPolls is how many GET /jobs a running job stays running.
const jobPolls = 1

type fakeJob struct {
	job         model.Job
	after       []string
	left        int
	img         *model.ImageStatus // image jobs: the row they prepare
	prev        string             // image status before the prepare
	makeDefault bool               // runtime jobs
	cause       string             // id of the dependency that failed or canceled this job
	static      bool               // set by SetJobs: never advances
	clone       *fakeClone         // den_clone jobs
}

// SetJobs replaces the jobs of a node. These jobs never advance; cancel and retry still work.
func (h *Hub) SetJobs(node string, jobs []model.Job) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := make([]*fakeJob, len(jobs))
	for i, j := range jobs {
		j.NodeID = node
		setJobActions(&j)
		list[i] = &fakeJob{job: j, static: true}
	}
	h.jobs[node] = list
}

// Jobs returns the jobs of a node in queue order, without advancing them.
func (h *Hub) Jobs(node string) []model.Job {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []model.Job{}
	for _, j := range h.jobs[node] {
		out = append(out, j.job)
	}
	return out
}

// FailNextJob makes the next job of kind (a model.Job* kind) that ends fail with msg.
func (h *Hub) FailNextJob(kind, msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobFail[kind] = msg
}

func setJobActions(j *model.Job) {
	switch j.State {
	case model.JobQueued, model.JobRunning:
		j.Actions = []string{model.JobActionCancel}
	case model.JobFailed, model.JobCanceled:
		j.Actions = []string{model.JobActionRetry}
		if j.Kind == model.JobDenClone || j.Kind == model.JobAppUpdate { // NoRetry: the user starts a new clone or update
			j.Actions = []string{}
		}
	default:
		j.Actions = []string{}
	}
}

func jobEnded(state string) bool {
	return state != model.JobQueued && state != model.JobRunning
}

func (h *Hub) findJob(node, id string) *fakeJob {
	for _, j := range h.jobs[node] {
		if j.job.ID == id {
			return j
		}
	}
	return nil
}

// enqueue adds a queued job and starts what can start.
func (h *Hub) enqueue(node string, j *fakeJob) *fakeJob {
	h.nextJob++
	j.job.ID = fmt.Sprintf("job%04d", h.nextJob) + h.idSuffix
	j.job.NodeID = node
	j.job.State = model.JobQueued
	j.job.CreatedAt = time.Now().UTC()
	setJobActions(&j.job)
	h.jobs[node] = append(h.jobs[node], j)
	h.advance(node, false)
	return j
}

// advance moves the jobs of a node on. tick counts one poll for running jobs;
// without it only queued jobs start, fail or cancel by their dependencies.
func (h *Hub) advance(node string, tick bool) {
	for _, j := range h.jobs[node] {
		if j.static {
			continue
		}
		switch j.job.State {
		case model.JobRunning:
			if tick {
				if j.left--; j.left <= 0 {
					h.finish(node, j)
				}
			}
		case model.JobQueued:
			h.resolve(node, j)
		}
	}
	h.refreshImages(node)
}

// resolve starts a queued job whose dependencies are done, or ends it by a failed or canceled one.
func (h *Hub) resolve(node string, j *fakeJob) {
	for _, id := range j.after {
		dep := h.findJob(node, id)
		if dep == nil {
			continue
		}
		switch dep.job.State {
		case model.JobFailed:
			h.end(j, model.JobFailed, dep.job.Title+" failed")
			j.cause = dep.job.ID
			return
		case model.JobCanceled:
			h.end(j, model.JobCanceled, "")
			j.cause = dep.job.ID
			return
		case model.JobDone:
		default:
			return
		}
	}
	now := time.Now().UTC()
	j.job.State, j.job.StartedAt, j.left = model.JobRunning, &now, jobPolls
	j.job.Progress = jobProgress(j)
	setJobActions(&j.job)
}

func (h *Hub) end(j *fakeJob, state, msg string) {
	now := time.Now().UTC()
	j.job.State, j.job.Error, j.job.FinishedAt = state, msg, &now
	setJobActions(&j.job)
	if j.clone != nil && jobEnded(state) {
		h.endClone(j.clone, state)
	}
}

func (h *Hub) finish(node string, j *fakeJob) {
	if msg, ok := h.jobFail[j.job.Kind]; ok {
		delete(h.jobFail, j.job.Kind)
		h.end(j, model.JobFailed, msg)
		return
	}
	j.job.Progress = &model.Progress{Step: "Done", Percent: 100}
	h.end(j, model.JobDone, "")
	switch j.job.Kind {
	case model.JobImageLoad, model.JobImageBuild:
		readyImage(j.img)
	case model.JobRuntime:
		engine := j.job.Engine
		for _, e := range h.engines[node] {
			if e.ID == engine {
				e.Status, e.Progress, e.JobID = model.EngineRunning, nil, ""
			}
			if j.makeDefault {
				e.Default = e.ID == engine
			}
		}
		if i := h.nodeIndex(node); i >= 0 {
			if j.makeDefault {
				h.nodes[i].DefaultEngine = engine
			}
			if ne := h.nodes[i].Engine(engine); ne != nil {
				ne.Ready = true
			}
		}
	}
	h.updateNodeReady(node)
}

// jobProgress is the progress a fake job shows while it runs.
func jobProgress(j *fakeJob) *model.Progress {
	kind := j.job.Target
	switch j.job.Kind {
	case model.JobImageDownload:
		total := j.img.DownloadBytes
		if total == 0 {
			total = 200 << 20
		}
		return &model.Progress{Step: "Downloading " + kind + " image", Percent: 40, BytesDone: total * 2 / 5, BytesTotal: total, BytesPerSec: 20 << 20, EtaSec: 6}
	case model.JobImageLoad:
		return &model.Progress{Step: "Loading " + kind + " image", Percent: 50}
	case model.JobImageBuild:
		return &model.Progress{Step: "Step 3/12 · RUN apt-get install -y xfce4", Percent: 25, EtaSec: 180}
	case model.JobDenClone:
		return cloneProgress(j)
	}
	return &model.Progress{Step: "Starting", Percent: 50}
}

// refreshImages sets the status, job and progress of every image row from its jobs.
func (h *Hub) refreshImages(node string) {
	rows := map[*model.ImageStatus]bool{}
	for _, j := range h.jobs[node] {
		if j.img != nil {
			rows[j.img] = true
		}
	}
	for img := range rows {
		h.refreshImage(node, img)
	}
}

func (h *Hub) refreshImage(node string, img *model.ImageStatus) {
	var active, last *fakeJob
	for _, j := range h.jobs[node] {
		if j.img != img {
			continue
		}
		last = j
		if active == nil && (j.job.State == model.JobRunning || j.job.State == model.JobQueued) {
			active = j
		}
		if j.job.State == model.JobRunning {
			active = j
			break
		}
	}
	img.JobID, img.Progress = "", nil
	switch {
	case active != nil:
		img.JobID, img.Error = active.job.ID, ""
		img.Status = model.ImageQueued
		if active.job.State == model.JobRunning {
			img.Progress = active.job.Progress
			img.Status = map[string]string{model.JobImageDownload: model.ImageDownloading, model.JobImageLoad: model.ImageLoading, model.JobImageBuild: model.ImageBuilding}[active.job.Kind]
		}
	case last == nil || last.job.State == model.JobDone:
	case last.job.State == model.JobFailed:
		img.Status, img.Error = model.ImageError, last.job.Error
	case last.job.State == model.JobCanceled:
		img.Status = last.prev
	}
	setImageActions(img)
}

// updateNodeReady sets Ready and Images of the node summary from the images of its default engine.
func (h *Hub) updateNodeReady(node string) {
	i := h.nodeIndex(node)
	if i < 0 {
		return
	}
	n := &h.nodes[i]
	imgs := h.images[node][n.DefaultEngine]
	if n.DefaultEngine == "" || len(imgs) == 0 {
		return
	}
	n.Ready, n.Images = true, nil
	for _, img := range imgs {
		n.Images = append(n.Images, model.NodeImage{Kind: img.Kind, Status: img.Status})
		n.Ready = n.Ready && (img.Status == model.ImageReady || img.Status == model.ImageOutdated)
	}
}

// cancelJob cancels a queued or running job and the queued jobs that wait for it.
func (h *Hub) cancelJob(node string, j *fakeJob) {
	h.end(j, model.JobCanceled, "")
	h.advance(node, false)
}

func (h *Hub) jobRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/jobs", h.listJobs)
	mux.HandleFunc("DELETE /api/v1/nodes/{node}/api/v1/jobs/{id}", h.jobAction(model.JobActionCancel))
	mux.HandleFunc("POST /api/v1/nodes/{node}/api/v1/jobs/{id}/retry", h.jobAction(model.JobActionRetry))
}

func (h *Hub) listJobs(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	node, known := h.nodeID(r.PathValue("node"))
	if !known {
		writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
		return
	}
	h.advance(node, true)
	var running, queued, ended []model.Job
	for _, j := range h.jobs[node] {
		switch j.job.State {
		case model.JobRunning:
			running = append(running, j.job)
		case model.JobQueued:
			queued = append(queued, j.job)
		default:
			ended = append(ended, j.job)
		}
	}
	slices.SortStableFunc(ended, func(a, b model.Job) int {
		return finished(b).Compare(finished(a))
	})
	out := append(append(append([]model.Job{}, running...), queued...), ended...)
	writeJSON(w, 200, out)
}

func finished(j model.Job) time.Time {
	if j.FinishedAt != nil {
		return *j.FinishedAt
	}
	return j.CreatedAt
}

func (h *Hub) jobAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		node, known := h.nodeID(r.PathValue("node"))
		if !known {
			writeError(w, 404, model.ErrNotFound, "node "+node+" not found")
			return
		}
		j := h.findJob(node, r.PathValue("id"))
		if j == nil {
			writeError(w, 404, model.ErrNotFound, "job "+r.PathValue("id")+" not found")
			return
		}
		if !slices.Contains(j.job.Actions, action) {
			writeError(w, 409, model.ErrConflict, fmt.Sprintf("%s is not possible while job %s is %s", action, j.job.ID, j.job.State))
			return
		}
		if action == model.JobActionCancel {
			h.cancelJob(node, j)
		} else {
			h.retryJob(node, j)
		}
		writeJSON(w, 200, j.job)
	}
}

// retryJob queues j again at the end of the queue, then the jobs it failed or canceled.
func (h *Hub) retryJob(node string, j *fakeJob) {
	requeue := []*fakeJob{j}
	for _, d := range h.jobs[node] {
		if d.cause == j.job.ID {
			requeue = append(requeue, d)
		}
	}
	list := slices.DeleteFunc(h.jobs[node], func(x *fakeJob) bool { return slices.Contains(requeue, x) })
	for _, d := range requeue {
		d.cause, d.job.State, d.job.Error, d.job.Progress, d.job.StartedAt, d.job.FinishedAt = "", model.JobQueued, "", nil, nil, nil
		setJobActions(&d.job)
	}
	h.jobs[node] = append(list, requeue...)
	h.advance(node, false)
}

// engineLabel is the runtime name in job titles.
func engineLabel(id string) string {
	if id == model.EngineBuiltin {
		return "Built-in"
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// kindLabel is the image name in job titles: "Desktop", "Shell".
func kindLabel(k model.DenKind) string {
	s := string(k)
	return strings.ToUpper(s[:1]) + s[1:]
}
