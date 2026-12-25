package apiclienttest

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Folders of the fake recordings.
const (
	RecordDefaultFolder = "/srv/knoll/recordings" // RecordFolders.Default of every node
	LocalHome           = "/Users/test"           // the home folder of the fake local machine
	LocalDefaultFolder  = LocalHome + "/Movies/Knoll"
)

// recordState keeps node recordings, local recordings and record folders.
type recordState struct {
	node      map[string][]*model.Recording // den id -> recordings, newest first
	local     []*model.Recording            // newest first
	allowed   []string
	versions  map[string]string // node id -> Knoll version (SetNodeVersion)
	reqs      []model.RecordingRequest
	localReqs []model.LocalRecordingRequest
	saves     []model.ScreenshotSaveRequest
	mkdirs    []string
	streams   int
	stops     []string                 // stream ids of record/stream/{sid}/stop calls that matched
	live      map[string]chan struct{} // den id/stream id -> closed by a stop
	next      int
}

func newRecordState() recordState {
	return recordState{node: map[string][]*model.Recording{}, versions: map[string]string{}, live: map[string]chan struct{}{}}
}

// SetNodeVersion makes a node report this Knoll version without a feature
// list. A version before 0.2.4 answers the record endpoints like an old node:
// 404 "no such endpoint", and 405 for POST screenshot.
func (h *Hub) SetNodeVersion(node, version string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rec.versions[node] = version
}

// SetRecordFolders sets the allowed record folders of every node.
func (h *Hub) SetRecordFolders(allowed []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rec.allowed = slices.Clone(allowed)
}

// Recordings returns the node recordings of a den, newest first.
func (h *Hub) Recordings(den string) []model.Recording {
	h.mu.Lock()
	defer h.mu.Unlock()
	return copyRecordings(h.rec.node[den])
}

// LocalRecordings returns the local recordings, newest first.
func (h *Hub) LocalRecordings() []model.Recording {
	h.mu.Lock()
	defer h.mu.Unlock()
	return copyRecordings(h.rec.local)
}

// RecordingRequests returns the POST .../recordings bodies received so far.
func (h *Hub) RecordingRequests() []model.RecordingRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rec.reqs)
}

// LocalRecordingRequests returns the POST /api/v1/local/recordings bodies received so far.
func (h *Hub) LocalRecordingRequests() []model.LocalRecordingRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rec.localReqs)
}

// ScreenshotSaves returns the POST .../screenshot bodies received so far.
func (h *Hub) ScreenshotSaves() []model.ScreenshotSaveRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rec.saves)
}

// Streams is the number of record/stream requests that started.
func (h *Hub) Streams() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rec.streams
}

// StreamStops returns the stream ids that a stop ended.
func (h *Hub) StreamStops() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.rec.stops)
}

// StreamChunk is one chunk of the fake record stream: an MP4 "free" box for
// mp4, "frame\n" for webm. A stop adds StreamLast before the end.
func StreamChunk(format string) []byte { return streamBox(format, "frame\n") }

// StreamLast is the last chunk of a stream that a stop ended.
func StreamLast(format string) []byte { return streamBox(format, "last\n") }

func streamBox(format, payload string) []byte {
	if format == model.RecordFormatWebM {
		return []byte(payload)
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(8+len(payload))), "free"+payload...)
}

// RecordingContent is the content of a part of a fake recording file.
func RecordingContent(rec string, part int) []byte {
	return fmt.Appendf(nil, "fake video %s part %d\n", rec, part)
}

func copyRecordings(list []*model.Recording) []model.Recording {
	out := make([]model.Recording, 0, len(list))
	for _, r := range list {
		out = append(out, *r)
	}
	return out
}

func (h *Hub) nodeVersion(node string) string {
	if v, ok := h.rec.versions[node]; ok {
		return v
	}
	return "test"
}

// oldNode answers like a node without the record feature and reports
// whether it did.
func (h *Hub) oldNode(w http.ResponseWriter, r *http.Request) bool {
	node, _ := h.nodeID(r.PathValue("node"))
	v, ok := h.rec.versions[node]
	if !ok || model.HasFeature(v, nil, model.FeatureRecord) {
		return false
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/screenshot") {
		writeError(w, 405, model.ErrBadRequest, "method POST is not allowed")
		return true
	}
	_, nodePath, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/"), "/")
	writeError(w, 404, model.ErrNotFound, "no such endpoint: "+r.Method+" /"+nodePath)
	return true
}

// recordDen runs f for a record call of a den: old nodes and viewers fail.
func (h *Hub) recordDen(f func(http.ResponseWriter, *http.Request, *model.Den)) http.HandlerFunc {
	return h.withDen(func(w http.ResponseWriter, r *http.Request, b *model.Den) {
		if h.oldNode(w, r) {
			return
		}
		if c := callerOf(r); c != nil && c.role == model.RoleViewer {
			writeError(w, 403, model.ErrForbidden, "you may not use den "+b.Name)
			return
		}
		f(w, r, b)
	})
}

// insideFolders reports whether dir is in the default or an allowed folder.
func (h *Hub) insideFolders(dir string) bool {
	if !path.IsAbs(dir) {
		return false
	}
	dir = path.Clean(dir)
	for _, root := range append([]string{RecordDefaultFolder}, h.rec.allowed...) {
		if dir == root || strings.HasPrefix(dir, root+"/") {
			return true
		}
	}
	return false
}

// nodeDir checks a requested node folder and returns the folder to write into.
func (h *Hub) nodeDir(w http.ResponseWriter, dir string, b *model.Den) (string, bool) {
	if dir == "" {
		return RecordDefaultFolder + "/" + b.Name, true
	}
	if !h.insideFolders(dir) {
		writeError(w, 403, model.ErrForbidden, fmt.Sprintf("folder %s is not inside the allowed record folders", dir))
		return "", false
	}
	return path.Clean(dir), true
}

func expandName(tmpl, den string, now time.Time) string {
	if tmpl == "" {
		tmpl = "{den}-{date}-{time}"
	}
	return strings.NewReplacer("{den}", den, "{date}", now.Format("2006-01-02"), "{time}", now.Format("150405")).Replace(tmpl)
}

// recordOptions fills the defaults of o, or writes a 400 and returns false.
func recordOptions(w http.ResponseWriter, o model.RecordOptions) (model.RecordOptions, bool) {
	if o.Format == "" {
		o.Format = model.RecordFormatMP4
	}
	if o.FPS == 0 {
		o.FPS = model.RecordFPSDefault
	}
	if o.Scale == 0 {
		o.Scale = 1
	}
	switch {
	case o.Format != model.RecordFormatMP4 && o.Format != model.RecordFormatWebM:
		writeError(w, 400, model.ErrBadRequest, "format must be mp4 or webm")
	case o.FPS < 1 || o.FPS > model.RecordFPSMax:
		writeError(w, 400, model.ErrBadRequest, "fps must be 1-30")
	case o.Scale < model.RecordScaleMin || o.Scale > 1:
		writeError(w, 400, model.ErrBadRequest, "scale must be 0.25-1")
	case o.MaxDurationSec < 0 || o.MaxBytes < 0:
		writeError(w, 400, model.ErrBadRequest, "limits must not be negative")
	default:
		return o, true
	}
	return o, false
}

// recordable writes a 409 unless b is a running desktop den.
func recordable(w http.ResponseWriter, b *model.Den) bool {
	switch {
	case b.Kind != model.KindDesktop:
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" has no display")
	case b.State != model.StateRunning:
		writeError(w, 409, model.ErrConflict, "den "+b.Name+" is "+string(b.State))
	default:
		return true
	}
	return false
}

func (h *Hub) newRecording(where string, b *model.Den, o model.RecordOptions, file string) *model.Recording {
	h.rec.next++
	now := time.Now().UTC()
	rec := &model.Recording{
		ID: fmt.Sprintf("%s%012x", model.RecordingIDPrefix, h.rec.next) + h.idSuffix, Where: where,
		NodeID: b.NodeID, DenID: b.ID, DenName: b.Name, State: model.RecordingRunning,
		RecordOptions: o, Path: file, Parts: []model.RecordingPart{{Path: file, StartedAt: now}},
		Width: ScreenWidth, Height: ScreenHeight, StartedAt: now,
	}
	if b.Display != nil {
		rec.Width, rec.Height = b.Display.Width, b.Display.Height
	}
	return rec
}

// finish ends a running recording as stopped by the user.
func finish(rec *model.Recording) {
	if rec.State != model.RecordingRunning {
		return
	}
	now := time.Now().UTC()
	rec.State, rec.StopReason, rec.EndedAt, rec.JobID = model.RecordingDone, model.StopUser, &now, ""
	rec.Bytes, rec.DurationSec = 0, 0
	for i := range rec.Parts {
		p := &rec.Parts[i]
		p.Bytes, p.DurationSec, p.EndedAt = int64(len(RecordingContent(rec.ID, i+1))), 2.5, &now
		rec.Bytes += p.Bytes
		rec.DurationSec += p.DurationSec
	}
}

func (h *Hub) syncRecordingFlag(b *model.Den) {
	b.Recording = slices.ContainsFunc(h.rec.node[b.ID], func(r *model.Recording) bool { return r.State == model.RecordingRunning })
}

func (h *Hub) findRecording(w http.ResponseWriter, r *http.Request, b *model.Den) (*model.Recording, int) {
	for i, rec := range h.rec.node[b.ID] {
		if rec.ID == r.PathValue("rec") {
			return rec, i
		}
	}
	writeError(w, 404, model.ErrNotFound, "recording "+r.PathValue("rec")+" not found")
	return nil, -1
}

func (h *Hub) findLocal(w http.ResponseWriter, id string) (*model.Recording, int) {
	for i, rec := range h.rec.local {
		if rec.ID == id {
			return rec, i
		}
	}
	writeError(w, 404, model.ErrNotFound, "recording "+id+" not found")
	return nil, -1
}

// localPath turns a LocalRecordingRequest.Path into a file path, or writes a 400.
func localPath(w http.ResponseWriter, p, name, ext string) (string, bool) {
	switch {
	case p == "":
		return LocalDefaultFolder + "/" + name + ext, true
	case strings.HasPrefix(p, "~/"):
		p = LocalHome + p[1:]
	case !path.IsAbs(p):
		writeError(w, 400, model.ErrBadRequest, "path "+p+" is not absolute")
		return "", false
	}
	if strings.HasSuffix(p, "/") {
		return p + name + ext, true
	}
	return p, true
}

func (h *Hub) recordRoutes(mux *http.ServeMux) {
	h.rec = newRecordState()
	const b = "/api/v1/nodes/{node}/api/v1/dens/{id}"

	mux.HandleFunc("POST "+b+"/screenshot", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		var req model.ScreenshotSaveRequest
		if !decode(w, r, &req) || !recordable(w, bu) {
			return
		}
		dir, ok := h.nodeDir(w, req.Dir, bu)
		if !ok {
			return
		}
		h.rec.saves = append(h.rec.saves, req)
		writeJSON(w, 200, model.SavedFile{Path: dir + "/" + expandName(req.Name, bu.Name, time.Now()) + ".png", Bytes: 1234})
	}))
	mux.HandleFunc("GET "+b+"/recordings", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		writeJSON(w, 200, copyRecordings(h.rec.node[bu.ID]))
	}))
	mux.HandleFunc("POST "+b+"/recordings", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		var req model.RecordingRequest
		if !decode(w, r, &req) || !recordable(w, bu) {
			return
		}
		o, ok := recordOptions(w, req.RecordOptions)
		if !ok {
			return
		}
		dir, ok := h.nodeDir(w, req.Dir, bu)
		if !ok {
			return
		}
		h.rec.reqs = append(h.rec.reqs, req)
		rec := h.newRecording(model.RecordOnNode, bu, o, dir+"/"+expandName(req.Name, bu.Name, time.Now())+"."+o.Format)
		rec.JobID = "job-" + rec.ID
		h.rec.node[bu.ID] = append([]*model.Recording{rec}, h.rec.node[bu.ID]...)
		h.syncRecordingFlag(bu)
		writeJSON(w, 201, rec)
	}))
	mux.HandleFunc("GET "+b+"/recordings/{rec}", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		if rec, _ := h.findRecording(w, r, bu); rec != nil {
			writeJSON(w, 200, rec)
		}
	}))
	mux.HandleFunc("POST "+b+"/recordings/{rec}/stop", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		if rec, _ := h.findRecording(w, r, bu); rec != nil {
			finish(rec)
			h.syncRecordingFlag(bu)
			writeJSON(w, 200, rec)
		}
	}))
	mux.HandleFunc("DELETE "+b+"/recordings/{rec}", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		rec, i := h.findRecording(w, r, bu)
		switch {
		case rec == nil:
		case rec.State == model.RecordingRunning:
			writeError(w, 409, model.ErrConflict, "recording "+rec.ID+" runs: stop it first")
		default:
			h.rec.node[bu.ID] = slices.Delete(h.rec.node[bu.ID], i, i+1)
			w.WriteHeader(204)
		}
	}))
	mux.HandleFunc("GET "+b+"/recordings/{rec}/file", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		rec, _ := h.findRecording(w, r, bu)
		if rec == nil {
			return
		}
		part := 1
		if p := r.URL.Query().Get("part"); p != "" {
			if _, err := fmt.Sscan(p, &part); err != nil {
				writeError(w, 400, model.ErrBadRequest, "bad part "+p)
				return
			}
		}
		if part < 1 || part > len(rec.Parts) {
			writeError(w, 404, model.ErrNotFound, fmt.Sprintf("recording %s has no part %d", rec.ID, part))
			return
		}
		w.Header().Set("Content-Type", "video/"+rec.Format)
		w.Header().Set("Content-Disposition", `attachment; filename="`+path.Base(rec.Parts[part-1].Path)+`"`)
		_, _ = w.Write(RecordingContent(rec.ID, part))
	}))
	mux.HandleFunc("GET "+b+"/record/stream", h.stream)
	mux.HandleFunc("POST "+b+"/record/stream/{sid}/stop", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		key := bu.ID + "/" + r.PathValue("sid")
		stop, ok := h.rec.live[key]
		if !ok {
			writeError(w, 404, model.ErrNotFound, "no stream "+r.PathValue("sid"))
			return
		}
		close(stop)
		delete(h.rec.live, key)
		h.rec.stops = append(h.rec.stops, r.PathValue("sid"))
		w.WriteHeader(204)
	}))
	mux.HandleFunc("GET "+b+"/record/folders", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		p := r.URL.Query().Get("path")
		out := model.FolderList{Path: p, Roots: append([]string{RecordDefaultFolder}, h.rec.allowed...), Default: RecordDefaultFolder + "/" + bu.Name, Folders: []model.FolderEntry{}}
		if p != "" {
			if !h.insideFolders(p) {
				writeError(w, 403, model.ErrForbidden, "folder "+p+" is not inside the allowed record folders")
				return
			}
			out.Path = path.Clean(p)
			if !slices.Contains(out.Roots, out.Path) {
				out.Parent = path.Dir(out.Path)
			}
			for _, d := range h.rec.mkdirs {
				if path.Dir(d) == out.Path {
					out.Folders = append(out.Folders, model.FolderEntry{Name: path.Base(d), Path: d})
				}
			}
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST "+b+"/record/folders", h.recordDen(func(w http.ResponseWriter, r *http.Request, bu *model.Den) {
		var req model.MkdirRequest
		if !decode(w, r, &req) {
			return
		}
		if !h.insideFolders(req.Path) {
			writeError(w, 403, model.ErrForbidden, "folder "+req.Path+" is not inside the allowed record folders")
			return
		}
		d := path.Clean(req.Path)
		h.rec.mkdirs = append(h.rec.mkdirs, d)
		writeJSON(w, 200, model.FolderEntry{Name: path.Base(d), Path: d})
	}))
	mux.HandleFunc("GET /api/v1/nodes/{node}/api/v1/record/folders", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.oldNode(w, r) {
			return
		}
		writeJSON(w, 200, model.RecordFolders{Default: RecordDefaultFolder, Allowed: append([]string{}, h.rec.allowed...)})
	})
	mux.HandleFunc("PUT /api/v1/nodes/{node}/api/v1/record/folders", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.oldNode(w, r) {
			return
		}
		if c := callerOf(r); c != nil && rank(c.role) < rank(model.RoleManager) {
			writeError(w, 403, model.ErrForbidden, "you may not manage this node")
			return
		}
		var req model.RecordFolders
		if !decode(w, r, &req) {
			return
		}
		allowed := []string{}
		for _, d := range req.Allowed {
			if !path.IsAbs(d) {
				writeError(w, 400, model.ErrBadRequest, "folder "+d+" is not absolute")
				return
			}
			allowed = append(allowed, path.Clean(d))
		}
		h.rec.allowed = allowed
		writeJSON(w, 200, model.RecordFolders{Default: RecordDefaultFolder, Allowed: slices.Clone(allowed)})
	})
	h.localRecordRoutes(mux)
}

// stream writes a chunk every 10 ms, an MP4 box in two halves, until the
// request ends, the den stops, or a stop of its stream id (then with
// StreamLast and EOF).
func (h *Hub) stream(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("stream")
	var stop chan struct{}
	h.mu.Lock()
	bu, _ := h.lookup(r.PathValue("node"), r.PathValue("id"))
	switch {
	case h.oldNode(w, r):
		bu = nil
	case bu == nil:
		writeError(w, 404, model.ErrNotFound, "den "+r.PathValue("id")+" not found")
	case callerOf(r) != nil && callerOf(r).role == model.RoleViewer:
		writeError(w, 403, model.ErrForbidden, "you may not use den "+bu.Name)
		bu = nil
	case !recordable(w, bu):
		bu = nil
	default:
		h.rec.streams++
		if sid != "" {
			stop = make(chan struct{})
			h.rec.live[bu.ID+"/"+sid] = stop
		}
	}
	h.mu.Unlock()
	if bu == nil {
		return
	}
	defer func() {
		h.mu.Lock()
		delete(h.rec.live, bu.ID+"/"+sid)
		h.mu.Unlock()
	}()
	format := r.URL.Query().Get("format")
	if format == "" {
		format = model.RecordFormatMP4
	}
	w.Header().Set("Content-Type", "video/"+format)
	w.Header().Set("X-Knoll-Video-Size", fmt.Sprintf("%dx%d", ScreenWidth, ScreenHeight))
	w.WriteHeader(200)
	flusher, _ := w.(http.Flusher)
	write := func(b []byte) bool {
		if _, err := w.Write(b); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	chunk := StreamChunk(format)
	for half := 0; ; half ^= 1 {
		h.mu.Lock()
		running := bu.State == model.StateRunning
		h.mu.Unlock()
		if !running {
			return
		}
		if !write(chunk[half*len(chunk)/2 : (half+1)*len(chunk)/2]) {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-stop:
			if half == 0 {
				write(chunk[len(chunk)/2:])
			}
			write(StreamLast(format))
			return
		case <-tick.C:
		}
	}
}

func (h *Hub) localRecordRoutes(mux *http.ServeMux) {
	locked := func(f http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			h.mu.Lock()
			defer h.mu.Unlock()
			f(w, r)
		}
	}
	denOf := func(w http.ResponseWriter, node, id string) *model.Den {
		b, _ := h.lookup(node, id)
		if b == nil {
			writeError(w, 404, model.ErrNotFound, "den "+id+" not found on node "+node)
		}
		return b
	}
	mux.HandleFunc("GET /api/v1/local/recordings", locked(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, copyRecordings(h.rec.local))
	}))
	mux.HandleFunc("POST /api/v1/local/recordings", locked(func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalRecordingRequest
		if !decode(w, r, &req) {
			return
		}
		b := denOf(w, req.Node, req.Den)
		if b == nil || !recordable(w, b) {
			return
		}
		o, ok := recordOptions(w, req.RecordOptions)
		if !ok {
			return
		}
		file, ok := localPath(w, req.Path, expandName("", b.Name, time.Now()), "."+o.Format)
		if !ok {
			return
		}
		h.rec.localReqs = append(h.rec.localReqs, req)
		rec := h.newRecording(model.RecordLocal, b, o, file)
		rec.NodeRef = req.Node
		h.rec.local = append([]*model.Recording{rec}, h.rec.local...)
		writeJSON(w, 201, rec)
	}))
	mux.HandleFunc("POST /api/v1/local/recordings/{rec}/stop", locked(func(w http.ResponseWriter, r *http.Request) {
		if rec, _ := h.findLocal(w, r.PathValue("rec")); rec != nil {
			finish(rec)
			writeJSON(w, 200, rec)
		}
	}))
	mux.HandleFunc("DELETE /api/v1/local/recordings/{rec}", locked(func(w http.ResponseWriter, r *http.Request) {
		rec, i := h.findLocal(w, r.PathValue("rec"))
		switch {
		case rec == nil:
		case rec.State == model.RecordingRunning:
			writeError(w, 409, model.ErrConflict, "recording "+rec.ID+" runs: stop it first")
		default:
			h.rec.local = slices.Delete(h.rec.local, i, i+1)
			w.WriteHeader(204)
		}
	}))
	mux.HandleFunc("POST /api/v1/local/recordings/{rec}/reveal", locked(func(w http.ResponseWriter, r *http.Request) {
		if rec, _ := h.findLocal(w, r.PathValue("rec")); rec != nil {
			w.WriteHeader(204)
		}
	}))
	mux.HandleFunc("GET /api/v1/local/folders", locked(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("path")
		out := model.FolderList{Path: p, Roots: []string{LocalHome}, Default: LocalDefaultFolder, Folders: []model.FolderEntry{}}
		if p == "" || p == LocalHome {
			out.Path = LocalHome
			out.Folders = append(out.Folders, model.FolderEntry{Name: "Movies", Path: LocalHome + "/Movies"})
		} else {
			out.Parent = path.Dir(p)
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("POST /api/v1/local/screenshot", locked(func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalScreenshotRequest
		if !decode(w, r, &req) {
			return
		}
		b := denOf(w, req.Node, req.Den)
		if b == nil || !recordable(w, b) {
			return
		}
		if file, ok := localPath(w, req.Path, expandName("", b.Name, time.Now()), ".png"); ok {
			writeJSON(w, 200, model.SavedFile{Path: file, Bytes: 1234})
		}
	}))
	mux.HandleFunc("POST /api/v1/local/downloads", locked(func(w http.ResponseWriter, r *http.Request) {
		var req model.LocalDownloadRequest
		if !decode(w, r, &req) {
			return
		}
		b := denOf(w, req.Node, req.Den)
		if b == nil {
			return
		}
		part := max(req.Part, 1)
		for _, rec := range h.rec.node[b.ID] {
			if rec.ID != req.Recording {
				continue
			}
			if part > len(rec.Parts) {
				writeError(w, 404, model.ErrNotFound, fmt.Sprintf("recording %s has no part %d", rec.ID, part))
				return
			}
			name := path.Base(rec.Parts[part-1].Path)
			if file, ok := localPath(w, req.Path, strings.TrimSuffix(name, path.Ext(name)), path.Ext(name)); ok {
				writeJSON(w, 200, model.SavedFile{Path: file, Bytes: int64(len(RecordingContent(rec.ID, part)))})
			}
			return
		}
		writeError(w, 404, model.ErrNotFound, "recording "+req.Recording+" not found")
	}))
}
