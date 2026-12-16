package apiclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/model"
)

func recordingPath(node, id, rec string) string {
	return denPath(node, id) + "/recordings/" + url.PathEscape(rec)
}

func localRecordingPath(id string) string {
	return "/api/v1/local/recordings/" + url.PathEscape(id)
}

// DenLocalRecordings lists the local recordings of a den, or nil when
// the target is no local hub.
func (t *Target) DenLocalRecordings(ctx context.Context, n *model.NodeSummary, b *model.Den) ([]model.Recording, error) {
	if !t.LocalHub(ctx) {
		return nil, nil
	}
	all, err := t.Client.LocalRecordings(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r model.Recording) bool {
		return r.DenID != b.ID || r.NodeID != n.ID && r.NodeRef != NodeRef(n)
	}), nil
}

// SaveScreenshot saves a PNG of a desktop den on the node host, in
// req.Dir (empty: the default folder of the den). It needs use on the
// den. A folder outside the allowed folders is a forbidden error.
func (c *Client) SaveScreenshot(ctx context.Context, node, id string, req model.ScreenshotSaveRequest) (model.SavedFile, error) {
	var out model.SavedFile
	err := c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/screenshot", nil, req, &out)
	return out, err
}

// Recordings lists the node recordings of a den, newest first.
func (c *Client) Recordings(ctx context.Context, node, id string) ([]model.Recording, error) {
	return list[model.Recording](ctx, c, denPath(node, id)+"/recordings")
}

// StartRecording starts a recording that the node writes on its host. It
// runs as a node job until StopRecording, a limit, or the end of the den.
func (c *Client) StartRecording(ctx context.Context, node, id string, req model.RecordingRequest) (*model.Recording, error) {
	return one[model.Recording](ctx, c, http.MethodPost, denPath(node, id)+"/recordings", req)
}

// Recording returns one node recording of a den.
func (c *Client) Recording(ctx context.Context, node, id, rec string) (*model.Recording, error) {
	return one[model.Recording](ctx, c, http.MethodGet, recordingPath(node, id, rec), nil)
}

// StopRecording stops a node recording and returns it when the file is
// complete. A recording that ended is returned as it is.
func (c *Client) StopRecording(ctx context.Context, node, id, rec string) (*model.Recording, error) {
	return one[model.Recording](ctx, c, http.MethodPost, recordingPath(node, id, rec)+"/stop", nil)
}

// DeleteRecording deletes the files of a node recording and forgets it. It
// is a conflict while the recording runs.
func (c *Client) DeleteRecording(ctx context.Context, node, id, rec string) error {
	return c.del(ctx, recordingPath(node, id, rec))
}

// RecordingFile streams the file of one part (1-based, 0: 1) of a node
// recording. The caller closes the reader.
func (c *Client) RecordingFile(ctx context.Context, node, id, rec string, part int) (io.ReadCloser, error) {
	if part < 1 {
		part = 1
	}
	resp, err := c.send(ctx, request{
		method: http.MethodGet,
		path:   recordingPath(node, id, rec) + "/file",
		query:  url.Values{"part": {strconv.Itoa(part)}},
	})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// RecordStream streams the encoded video of a den display, with no time
// limit: it ends with ctx, Close, StopStream of sid, or the den.
func (c *Client) RecordStream(ctx context.Context, node, id string, opts model.RecordOptions, sid string) (io.ReadCloser, error) {
	q := url.Values{}
	if opts.Format != "" {
		q.Set("format", opts.Format)
	}
	if opts.FPS > 0 {
		q.Set("fps", strconv.Itoa(opts.FPS))
	}
	if opts.Scale > 0 {
		q.Set("scale", strconv.FormatFloat(opts.Scale, 'f', -1, 64))
	}
	if sid != "" {
		q.Set("stream", sid)
	}
	resp, err := c.send(ctx, request{method: http.MethodGet, path: denPath(node, id) + "/record/stream", query: q})
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// StopStream makes the node finish the encoder of the stream sid: the stream
// then ends with EOF and its last frames.
func (c *Client) StopStream(ctx context.Context, node, id, sid string) error {
	return c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/record/stream/"+url.PathEscape(sid)+"/stop", nil, nil, nil)
}

// RecordFolders returns the folders where a node may write recordings and
// screenshots. It needs view on the node.
func (c *Client) RecordFolders(ctx context.Context, node string) (*model.RecordFolders, error) {
	return one[model.RecordFolders](ctx, c, http.MethodGet, nodePath(node)+"/record/folders", nil)
}

// SetRecordFolders replaces the allowed folders of a node (f.Default is
// ignored) and returns the saved list. It needs manage on the node.
func (c *Client) SetRecordFolders(ctx context.Context, node string, f model.RecordFolders) (*model.RecordFolders, error) {
	return one[model.RecordFolders](ctx, c, http.MethodPut, nodePath(node)+"/record/folders", model.RecordFolders{Allowed: f.Allowed})
}

// ListRecordFolders lists the node folders in path for a folder picker of a
// den. An empty path lists the roots.
func (c *Client) ListRecordFolders(ctx context.Context, node, id, path string) (*model.FolderList, error) {
	var q url.Values
	if path != "" {
		q = url.Values{"path": {path}}
	}
	var out model.FolderList
	if err := c.doJSON(ctx, http.MethodGet, denPath(node, id)+"/record/folders", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MkdirRecordFolder makes a node folder inside the allowed folders.
func (c *Client) MkdirRecordFolder(ctx context.Context, node, id, path string) (*model.FolderEntry, error) {
	return one[model.FolderEntry](ctx, c, http.MethodPost, denPath(node, id)+"/record/folders", model.MkdirRequest{Path: path})
}

// LocalRecordings lists the recordings that the local hub writes on this
// machine, newest first (local hub only).
func (c *Client) LocalRecordings(ctx context.Context) ([]model.Recording, error) {
	return list[model.Recording](ctx, c, "/api/v1/local/recordings")
}

// StartLocalRecording makes the local hub record a den into a file on
// this machine. The hub keeps writing after the call returns (local hub only).
func (c *Client) StartLocalRecording(ctx context.Context, req model.LocalRecordingRequest) (*model.Recording, error) {
	return one[model.Recording](ctx, c, http.MethodPost, "/api/v1/local/recordings", req)
}

// StopLocalRecording stops a local recording and returns it when the file is
// complete (local hub only).
func (c *Client) StopLocalRecording(ctx context.Context, id string) (*model.Recording, error) {
	return one[model.Recording](ctx, c, http.MethodPost, localRecordingPath(id)+"/stop", nil)
}

// DeleteLocalRecording deletes the file of a local recording and forgets it
// (local hub only).
func (c *Client) DeleteLocalRecording(ctx context.Context, id string) error {
	return c.del(ctx, localRecordingPath(id))
}

// RevealLocalRecording shows the file of a local recording in the file
// manager of this machine (local hub only).
func (c *Client) RevealLocalRecording(ctx context.Context, id string) error {
	return c.doJSON(ctx, http.MethodPost, localRecordingPath(id)+"/reveal", nil, nil, nil)
}

// LocalScreenshot saves a PNG of a den display on this machine (local hub only).
func (c *Client) LocalScreenshot(ctx context.Context, req model.LocalScreenshotRequest) (model.SavedFile, error) {
	var out model.SavedFile
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/local/screenshot", nil, req, &out)
	return out, err
}

// LocalDownload copies a part of a node recording to this machine (local hub only).
func (c *Client) LocalDownload(ctx context.Context, req model.LocalDownloadRequest) (model.SavedFile, error) {
	var out model.SavedFile
	err := c.doJSON(ctx, http.MethodPost, "/api/v1/local/downloads", nil, req, &out)
	return out, err
}

// LocalFolders lists the folders in path on this machine for a folder
// picker. An empty path lists the roots (local hub only).
func (c *Client) LocalFolders(ctx context.Context, path string) (*model.FolderList, error) {
	var q url.Values
	if path != "" {
		q = url.Values{"path": {path}}
	}
	var out model.FolderList
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/local/folders", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
