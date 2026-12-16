package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

// sendTimeout bounds the download and the sending of the release files for one upgrade.
const sendTimeout = time.Hour

// handleReleases is GET /api/v1/updates/releases.
func (h *Hub) handleReleases(w http.ResponseWriter, r *http.Request) {
	rel := h.b.Releases()
	if rel == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "this process does not update itself")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, rel.Latest(ctx))
}

// remote is a Knoll that this hub upgrades through a profile: a relay node (Node API, action upgrade)
// or the relay host of the profile (relay operator). Both take the same requests on their own paths.
type remote struct {
	ref     string // for the logs
	hubPath string // the path of this hub that forwards to it in the process ("/api/v1/nodes/{ref}")
	upgrade string // POST: model.UpgradeRequest -> model.UpgradeResponse
	files   string // PUT <files><name>?version=: a release file for its upgrade job
	// call sends one request to it with the session of the profile and records the answer.
	call func(r *http.Request, method, path string, body []byte) *recorder
	// status is its update status (nil when it does not answer).
	status func(r *http.Request) *model.UpdateStatus
}

// nodeRemote is the relay node with the unescaped ref <profile>:<team>:<node>.
func (h *Hub) nodeRemote(e profiles.Entry, team, node, ref string) remote {
	return remote{
		ref: ref, hubPath: "/api/v1/nodes/" + url.PathEscape(ref),
		upgrade: "/api/v1/upgrade", files: "/api/v1/upgrade/files/",
		call: func(r *http.Request, method, path string, body []byte) *recorder {
			return h.record(r, method, body, func(w http.ResponseWriter, r *http.Request) {
				h.proxyRelay(w, r, e, team, "/api/v1/nodes/"+url.PathEscape(node)+path)
			})
		},
		status: func(r *http.Request) *model.UpdateStatus {
			var info model.NodeInfo
			if !h.getJSON(r, func(w http.ResponseWriter, r *http.Request) {
				h.proxyRelay(w, r, e, team, "/api/v1/nodes/"+url.PathEscape(node)+"/api/v1/node")
			}, &info) {
				return nil
			}
			return info.Update
		},
	}
}

// relayRemote is the relay host of profile e; only its operator may upgrade it.
func (h *Hub) relayRemote(e profiles.Entry) remote {
	proxy := func(path string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { h.proxyRelay(w, r, e, "", path) }
	}
	return remote{
		ref: "relay " + e.Name, hubPath: "/api/v1/profiles/" + url.PathEscape(e.Name) + "/relay",
		upgrade: "/api/v1/admin/upgrade", files: "/api/v1/admin/upgrade/files/",
		call: func(r *http.Request, method, path string, body []byte) *recorder {
			return h.record(r, method, body, proxy(path))
		},
		status: func(r *http.Request) *model.UpdateStatus {
			var st model.UpdateStatus
			if !h.getJSON(r, proxy("/api/v1/admin/update"), &st) {
				return nil
			}
			return &st
		},
	}
}

// upgradeRemote is the upgrade request of a relay node or a relay host. The hub offers the newest
// release of its channel. When it cannot read the releases itself, it asks for the files, and the hub
// sends them in the background. Its answers, a refusal with needs_token too, pass through.
func (h *Hub) upgradeRemote(w http.ResponseWriter, r *http.Request, rel Releases, t remote) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "read the request: "+err.Error())
		return
	}
	var req model.UpgradeRequest
	var files ReleaseFiles
	// A body that is not JSON goes to the target as it is: it answers it.
	if len(bytes.TrimSpace(body)) == 0 || json.Unmarshal(body, &req) == nil {
		if !req.FromHub {
			if files, req.Version = h.offer(r, rel, t); files != nil {
				req.FromHub = true
				body, _ = json.Marshal(req)
			}
		}
	}
	rec := t.call(r, http.MethodPost, t.upgrade, body)
	if files != nil && rec.status == http.StatusAccepted {
		var res model.UpgradeResponse
		if json.Unmarshal(rec.body.Bytes(), &res) == nil && len(res.HubFiles) > 0 {
			h.log.Info("upgrade with release files from this hub", "target", t.ref, "version", req.Version)
			go h.sendFiles(t, req.Version, files, res.HubFiles)
		}
	}
	rec.copyTo(w)
}

// record sends one request through serve and records the answer.
func (h *Hub) record(r *http.Request, method string, body []byte, serve http.HandlerFunc) *recorder {
	r2 := r.Clone(r.Context())
	r2.Method = method
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	r2.Header.Del("Content-Length")
	if len(body) > 0 {
		r2.Header.Set("Content-Type", "application/json")
	}
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	serve(rec, r2)
	return rec
}

// getJSON is a GET through serve that decodes a 200 answer into v, within 30 seconds.
func (h *Hub) getJSON(r *http.Request, serve http.HandlerFunc, v any) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	get, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
	if err != nil {
		return false
	}
	get.Header = r.Header.Clone()
	rec := h.record(get, http.MethodGet, nil, serve)
	return rec.status == http.StatusOK && json.Unmarshal(rec.body.Bytes(), v) == nil
}

// offer is the release that the hub offers t: the newest of its channel, with its signed SHA256SUMS.
// nil when t checks for itself, runs that version, or the hub cannot read it either.
func (h *Hub) offer(r *http.Request, rel Releases, t remote) (ReleaseFiles, string) {
	u := t.status(r)
	if u == nil {
		return nil, ""
	}
	if u.Latest != "" && u.Error == "" {
		return nil, "" // it reads the releases itself
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	latest := rel.Latest(ctx)
	v := latest.Stable
	if u.Channel == model.UpdateChannelBeta {
		v = latest.Beta
	}
	if v == "" || v == u.Current {
		return nil, ""
	}
	files, err := rel.Files(ctx, v)
	if err != nil {
		h.log.Warn("the hub cannot offer a release", "version", v, "err", err)
		return nil, ""
	}
	return files, v
}

// sendFiles sends the release files that the upgrade job of t waits for, in order.
func (h *Hub) sendFiles(t remote, version string, files ReleaseFiles, names []string) {
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	for _, name := range names {
		if err := h.sendFile(ctx, t, version, files, name); err != nil {
			h.log.Warn("send a release file", "target", t.ref, "file", name, "err", err)
			return
		}
	}
	h.log.Info("sent the release files", "target", t.ref, "version", version)
}

// sendFile sends one file, again after a failed transfer. When the hub cannot
// get the file, it tells t, so that the job stops at once.
func (h *Hub) sendFile(ctx context.Context, t remote, version string, files ReleaseFiles, name string) error {
	path := t.hubPath + t.files + url.PathEscape(name) + "?version=" + url.QueryEscape(version)
	var last error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		rc, size, err := files.Open(ctx, name)
		if err != nil {
			if perr := h.putFile(ctx, path+"&error="+url.QueryEscape(err.Error()), http.NoBody, 0); perr != nil {
				h.log.Warn("tell the target about a failed release file", "target", t.ref, "file", name, "err", perr)
			}
			return err
		}
		err = h.putFile(ctx, path, rc, size)
		rc.Close()
		var se *sendError
		if err == nil || (errors.As(err, &se) && se.status < 500) {
			return err
		}
		last = err
	}
	return last
}

// sendError is a PUT that the target or the relay refused.
type sendError struct {
	status int
	msg    string
}

func (e *sendError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.msg) }

// putFile sends one PUT through this hub (path of this hub, in the process).
func (h *Hub) putFile(ctx context.Context, path string, body io.Reader, size int64) error {
	resp, err := h.selfSend(ctx, http.MethodPut, path, body, size)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	var eb model.ErrorBody
	if json.Unmarshal(msg, &eb) == nil && eb.Error.Message != "" {
		return &sendError{status: resp.StatusCode, msg: eb.Error.Message}
	}
	return &sendError{status: resp.StatusCode, msg: strings.TrimSpace(string(msg))}
}
