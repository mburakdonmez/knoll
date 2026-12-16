package apiclient

import (
	"context"
	"net/http"
	"net/url"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ListImages returns the knoll images of a node on engine (empty: the
// default engine), one row per den kind.
func (c *Client) ListImages(ctx context.Context, node, engine string) ([]model.ImageStatus, error) {
	var q url.Values
	if engine != "" {
		q = url.Values{"engine": {engine}}
	}
	var out []model.ImageStatus
	if err := c.doJSON(ctx, http.MethodGet, nodePath(node)+"/images", q, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ImageAction runs an action on the knoll image of kind. Prepare queues the
// jobs and returns at once with the image status queued and its job_id.
func (c *Client) ImageAction(ctx context.Context, node string, kind model.DenKind, req model.ImageActionRequest) (*model.ImageStatus, error) {
	var out model.ImageStatus
	if err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/images/"+url.PathEscape(string(kind)), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ImageBusy reports whether an image has a queued or running job.
func ImageBusy(status string) bool {
	switch status {
	case model.ImageQueued, model.ImageDownloading, model.ImageLoading, model.ImageBuilding:
		return true
	}
	return false
}

// Prepare queues the jobs that set up a runtime and its knoll images and
// returns them in run order. Use WaitJobs to follow them.
func (c *Client) Prepare(ctx context.Context, node string, req model.PrepareRequest) (model.PrepareResponse, error) {
	var out model.PrepareResponse
	err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/prepare", nil, req, &out)
	return out, err
}
