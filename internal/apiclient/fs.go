package apiclient

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The file calls take asRoot: true runs the operation as root instead of the
// den user (query as=root). Through a relay it needs manage on the den.

// fileQuery returns query values for a file call, with as=root when asRoot is set.
func fileQuery(asRoot bool, kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Add(kv[i], kv[i+1])
	}
	if asRoot {
		q.Set("as", model.AsRoot)
	}
	return q
}

// ListFiles lists a folder of a den. Without hidden, names that start with "." are left out.
func (c *Client) ListFiles(ctx context.Context, node, id, path string, hidden, asRoot bool) (*model.FileList, error) {
	q := fileQuery(asRoot, "path", path)
	if hidden {
		q.Set("hidden", "1")
	}
	var out model.FileList
	if err := c.doJSON(ctx, http.MethodGet, denPath(node, id)+"/fs/list", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StatFile returns one path of a den. A link is shown as a link (lstat).
func (c *Client) StatFile(ctx context.Context, node, id, path string, asRoot bool) (*model.FileStat, error) {
	var out model.FileStat
	if err := c.doJSON(ctx, http.MethodGet, denPath(node, id)+"/fs/stat", fileQuery(asRoot, "path", path), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// fsAction posts in to an fs endpoint and decodes the FileStat answer.
func (c *Client) fsAction(ctx context.Context, node, id, action string, in any, asRoot bool) (*model.FileStat, error) {
	var out model.FileStat
	if err := c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/fs/"+action, fileQuery(asRoot), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Mkdir makes a folder and its missing parents. An existing path is a
// conflict error with detail exists (see IsExists).
func (c *Client) Mkdir(ctx context.Context, node, id, path string, asRoot bool) (*model.FileStat, error) {
	return c.fsAction(ctx, node, id, "mkdir", model.MkdirRequest{Path: path}, asRoot)
}

// MovePath moves or renames req.From to req.To (the full new path).
func (c *Client) MovePath(ctx context.Context, node, id string, req model.MoveRequest, asRoot bool) (*model.FileStat, error) {
	return c.fsAction(ctx, node, id, "move", req, asRoot)
}

// CopyPath copies req.From to req.To in the den, folders with their content.
func (c *Client) CopyPath(ctx context.Context, node, id string, req model.MoveRequest, asRoot bool) (*model.FileStat, error) {
	return c.fsAction(ctx, node, id, "copy", req, asRoot)
}

// Chmod sets the permission bits of a path. mode is octal text, for example "644".
func (c *Client) Chmod(ctx context.Context, node, id, path, mode string, asRoot bool) (*model.FileStat, error) {
	return c.fsAction(ctx, node, id, "chmod", model.ChmodRequest{Path: path, Mode: mode}, asRoot)
}

// DeletePaths deletes paths of a den. A folder with content needs
// req.Recursive, else the error has detail not_empty (see IsNotEmpty).
func (c *Client) DeletePaths(ctx context.Context, node, id string, req model.DeleteRequest, asRoot bool) error {
	return c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/fs/delete", fileQuery(asRoot), req, nil)
}

// DiskUsage returns the disk usage of a path. It can take seconds.
func (c *Client) DiskUsage(ctx context.Context, node, id, path string, asRoot bool) (*model.DiskUsage, error) {
	var out model.DiskUsage
	if err := c.doJSON(ctx, http.MethodGet, denPath(node, id)+"/fs/du", fileQuery(asRoot, "path", path), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OpenArchive streams an archive of paths of one folder (format "" is tar.gz) and returns the server file name.
// The archive holds the base names of the paths. The caller closes the reader.
func (c *Client) OpenArchive(ctx context.Context, node, id string, paths []string, format string, asRoot bool) (io.ReadCloser, string, error) {
	if format == "" {
		format = model.ArchiveTarGz
	}
	q := fileQuery(asRoot, "format", format)
	for _, p := range paths {
		q.Add("path", p)
	}
	resp, err := c.send(ctx, request{method: http.MethodGet, path: denPath(node, id) + "/fs/archive", query: q})
	if err != nil {
		return nil, "", err
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	return resp.Body, name, nil
}

// PutArchive unpacks a tar or tar.gz stream into the folder dir of a den.
// The folder is made when it is missing.
func (c *Client) PutArchive(ctx context.Context, node, id, dir string, r io.Reader, asRoot bool) error {
	return c.sendDiscard(ctx, request{
		method:      http.MethodPut,
		path:        denPath(node, id) + "/fs/archive",
		query:       fileQuery(asRoot, "path", dir),
		body:        r,
		contentType: "application/octet-stream",
	})
}

// FileReader is the content of a den file, or a part of it.
type FileReader struct {
	io.ReadCloser
	// MTime is the modification time of the file (X-Knoll-Mtime), the same
	// value as FileEntry.MTime. Zero when the server does not send it.
	MTime time.Time
	// Size is the size of the whole file, or -1 when unknown.
	Size int64
	// Partial is true when the body holds only the asked range (HTTP 206).
	Partial bool
}

// OpenFile streams a file out of a den. The caller closes the reader.
func (c *Client) OpenFile(ctx context.Context, node, id, path string, asRoot bool) (io.ReadCloser, error) {
	return c.OpenFileRange(ctx, node, id, path, 0, -1, asRoot)
}

// OpenFileRange streams length bytes of a file from offset. A length below
// zero reads to the end. The caller closes the reader.
func (c *Client) OpenFileRange(ctx context.Context, node, id, path string, offset, length int64, asRoot bool) (*FileReader, error) {
	if offset < 0 {
		return nil, fmt.Errorf("negative offset %d", offset)
	}
	r := request{method: http.MethodGet, path: denPath(node, id) + "/files", query: fileQuery(asRoot, "path", path)}
	switch {
	case length == 0:
		return nil, fmt.Errorf("empty range of %s", path)
	case length > 0:
		r.header = http.Header{"Range": {fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)}}
	case offset > 0:
		r.header = http.Header{"Range": {fmt.Sprintf("bytes=%d-", offset)}}
	}
	resp, err := c.send(ctx, r)
	if err != nil {
		return nil, err
	}
	out := &FileReader{ReadCloser: resp.Body, Size: resp.ContentLength, Partial: resp.StatusCode == http.StatusPartialContent}
	if out.Partial {
		out.Size = -1
		if _, total, ok := strings.Cut(resp.Header.Get("Content-Range"), "/"); ok {
			if n, err := strconv.ParseInt(total, 10, 64); err == nil {
				out.Size = n
			}
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, resp.Header.Get("X-Knoll-Mtime")); err == nil {
		out.MTime = t
	}
	return out, nil
}

// ReadFile returns the whole content of a file in a den.
func (c *Client) ReadFile(ctx context.Context, node, id, path string, asRoot bool) ([]byte, error) {
	return c.doBytes(ctx, request{
		method: http.MethodGet,
		path:   denPath(node, id) + "/files",
		query:  fileQuery(asRoot, "path", path),
	})
}

// WriteFile writes r to path in a den; parent directories are created.
// size is the content length when known, else -1.
func (c *Client) WriteFile(ctx context.Context, node, id, path string, r io.Reader, size int64, asRoot bool) error {
	return c.WriteFileIf(ctx, node, id, path, r, size, nil, asRoot)
}

// WriteFileIf is WriteFile that writes only when the file still has the
// modification time ifMTime (nil: always). When the file changed or is gone,
// the error has detail modified (see IsModified).
func (c *Client) WriteFileIf(ctx context.Context, node, id, path string, r io.Reader, size int64, ifMTime *time.Time, asRoot bool) error {
	q := fileQuery(asRoot, "path", path)
	if ifMTime != nil {
		q.Set("if_mtime", ifMTime.Format(time.RFC3339Nano))
	}
	req := request{
		method:      http.MethodPut,
		path:        denPath(node, id) + "/files",
		query:       q,
		body:        r,
		contentType: "application/octet-stream",
	}
	if size > 0 {
		req.length = size
	} else if size == 0 {
		req.body = http.NoBody
	}
	return c.sendDiscard(ctx, req)
}

// sendDiscard sends r and drops the response body.
func (c *Client) sendDiscard(ctx context.Context, r request) error {
	resp, err := c.send(ctx, r)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}
