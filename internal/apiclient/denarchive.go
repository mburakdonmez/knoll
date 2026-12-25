package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ExportDen streams the archive of a den (GET dens/{id}/export) and returns the file name that
// the node suggests. The node copies the den before the first byte: a running den stops for that
// copy and starts again, unless live. The caller closes the reader. Node feature den_archive.
func (c *Client) ExportDen(ctx context.Context, node, id string, live bool) (io.ReadCloser, string, error) {
	if err := c.needsNodeFeature(ctx, node, model.FeatureDenArchive, "den export"); err != nil {
		return nil, "", err
	}
	q := url.Values{}
	if live {
		q.Set(model.ArchiveQueryLive, "true")
	}
	resp, err := c.send(ctx, request{method: http.MethodGet, path: denPath(node, id) + "/export", query: q})
	if err != nil {
		return nil, "", err
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	return resp.Body, name, nil
}

// ImportDen creates a den on node from the den archive r of size bytes (0: unknown). The answer
// comes when the den runs. Node feature den_archive.
func (c *Client) ImportDen(ctx context.Context, node string, r io.Reader, size int64, req model.ImportDenRequest) (*model.Den, error) {
	if err := c.needsNodeFeature(ctx, node, model.FeatureDenArchive, "den import"); err != nil {
		return nil, err
	}
	q := url.Values{}
	if req.Name != "" {
		q.Set(model.ArchiveQueryName, req.Name)
	}
	if req.Engine != "" {
		q.Set(model.ArchiveQueryRuntime, req.Engine)
	}
	resp, err := c.send(ctx, request{method: http.MethodPost, path: nodePath(node) + "/imports", query: q, body: r,
		length: size, contentType: "application/zstd"})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out model.Den
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode the import answer: %w", err)
	}
	return validDen(&out)
}
