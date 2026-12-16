package nodeapi

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/recording"
)

func (a *api) recordRoutes(mux *http.ServeMux) {
	mux.Handle("/api/v1/record/folders", methods{http.MethodGet: a.recordFolders, http.MethodPut: a.setRecordFolders})
	mux.Handle("/api/v1/dens/{id}/screenshot", methods{http.MethodGet: a.screenshot, http.MethodPost: a.saveScreenshot})
	mux.Handle("/api/v1/dens/{id}/recordings", methods{http.MethodGet: a.recordings, http.MethodPost: a.startRecording})
	mux.Handle("/api/v1/dens/{id}/recordings/{rec}", methods{http.MethodGet: a.recording, http.MethodDelete: a.deleteRecording})
	mux.Handle("/api/v1/dens/{id}/recordings/{rec}/stop", methods{http.MethodPost: a.stopRecording})
	mux.Handle("/api/v1/dens/{id}/recordings/{rec}/file", methods{http.MethodGet: a.recordingFile})
	mux.Handle("/api/v1/dens/{id}/record/stream", methods{http.MethodGet: a.recordStream})
	mux.Handle("/api/v1/dens/{id}/record/stream/{sid}/stop", methods{http.MethodPost: a.stopStream})
	mux.Handle("/api/v1/dens/{id}/record/folders", methods{http.MethodGet: a.listRecordFolders, http.MethodPost: a.mkdirRecordFolder})
}

func (a *api) recordFolders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.r.RecordFolders())
}

func (a *api) setRecordFolders(w http.ResponseWriter, req *http.Request) {
	var body model.RecordFolders
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	f, err := a.r.SetRecordFolders(body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (a *api) saveScreenshot(w http.ResponseWriter, req *http.Request) {
	var body model.ScreenshotSaveRequest
	if req.ContentLength != 0 {
		if err := decode(w, req, &body); err != nil {
			a.fail(w, req, err)
			return
		}
	}
	f, err := a.r.SaveScreenshot(req.Context(), req.PathValue("id"), body)
	e := event(req, req.PathValue("id"), model.ActivityGroupDisplay, "screenshot.save")
	e.Target, e.Text, e.Details = f.Path, "Saved a screenshot on the node: "+f.Path, map[string]any{"path": f.Path, "bytes": f.Bytes}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (a *api) recordings(w http.ResponseWriter, req *http.Request) {
	rs, err := a.r.Recordings(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, rs)
}

func (a *api) startRecording(w http.ResponseWriter, req *http.Request) {
	var body model.RecordingRequest
	if req.ContentLength != 0 {
		if err := decode(w, req, &body); err != nil {
			a.fail(w, req, err)
			return
		}
	}
	rc, err := a.r.StartRecording(req.Context(), req.PathValue("id"), body, req.Header.Get("X-Knoll-User"))
	e := event(req, req.PathValue("id"), model.ActivityGroupDisplay, "recording.start")
	e.Target, e.Text = rc.ID, "Started a recording on the node"
	e.Details = map[string]any{"recording": rc.ID, "path": rc.Path, "format": rc.Format}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusCreated, rc)
}

func (a *api) recording(w http.ResponseWriter, req *http.Request) {
	rc, err := a.r.Recording(req.Context(), req.PathValue("id"), req.PathValue("rec"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, rc)
}

func (a *api) stopRecording(w http.ResponseWriter, req *http.Request) {
	rc, err := a.r.StopRecording(req.Context(), req.PathValue("id"), req.PathValue("rec"))
	e := event(req, req.PathValue("id"), model.ActivityGroupDisplay, "recording.stop")
	e.Target, e.Text = req.PathValue("rec"), "Stopped a recording"
	e.Details = map[string]any{"recording": req.PathValue("rec"), "bytes": rc.Bytes, "duration_sec": rc.DurationSec}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, rc)
}

func (a *api) deleteRecording(w http.ResponseWriter, req *http.Request) {
	err := a.r.DeleteRecording(req.Context(), req.PathValue("id"), req.PathValue("rec"))
	e := event(req, req.PathValue("id"), model.ActivityGroupDisplay, "recording.delete")
	e.Target, e.Text = req.PathValue("rec"), "Deleted a recording"
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) recordingFile(w http.ResponseWriter, req *http.Request) {
	part := 0
	if s := req.URL.Query().Get("part"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "part must be a number")
			return
		}
		part = n
	}
	f, rc, err := a.r.RecordingFile(req.Context(), req.PathValue("id"), req.PathValue("rec"), part)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.Header().Set("Content-Type", recording.ContentType(rc.Format))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(f.Name())))
	http.ServeContent(w, req, "", st.ModTime(), f)
}

func (a *api) recordStream(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	var o model.RecordOptions
	o.Format = q.Get("format")
	if s := q.Get("fps"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "fps must be a number")
			return
		}
		o.FPS = n
	}
	if s := q.Get("scale"); s != "" {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "scale must be a number")
			return
		}
		o.Scale = f
	}
	rc := http.NewResponseController(w)
	started := false
	out := flushWriter{w: w, rc: rc}
	err := a.r.StreamRecording(req.Context(), req.PathValue("id"), q.Get("stream"), o, out, func(vw, vh int) {
		started = true
		norm, _ := recording.Normalize(o)
		w.Header().Set("Content-Type", recording.ContentType(norm.Format))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Knoll-Video-Size", fmt.Sprintf("%dx%d", vw, vh))
		w.WriteHeader(http.StatusOK)
		_ = rc.Flush()
	})
	if err != nil && !started {
		a.fail(w, req, err)
		return
	}
	if err != nil {
		a.log.Warn("record stream ended", "den", req.PathValue("id"), "err", err)
	}
}

// flushWriter sends each write to the client at once.
type flushWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

func (a *api) stopStream(w http.ResponseWriter, req *http.Request) {
	if err := a.r.StopStream(req.Context(), req.PathValue("id"), req.PathValue("sid")); err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) listRecordFolders(w http.ResponseWriter, req *http.Request) {
	l, err := a.r.ListRecordFolders(req.Context(), req.PathValue("id"), req.URL.Query().Get("path"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *api) mkdirRecordFolder(w http.ResponseWriter, req *http.Request) {
	var body model.MkdirRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	e, err := a.r.MkdirRecordFolder(req.Context(), req.PathValue("id"), body.Path)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}
