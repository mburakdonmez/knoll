package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ListEngines returns the engines (runtimes in the UI) of a node.
func (c *Client) ListEngines(ctx context.Context, node string) ([]model.Engine, error) {
	var out []model.Engine
	if err := c.doJSON(ctx, http.MethodGet, nodePath(node)+"/engines", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// EngineAction runs an action on an engine. Long actions return at once with
// status installing or starting; use WaitEngine to follow them.
func (c *Client) EngineAction(ctx context.Context, node, id string, req model.EngineActionRequest) (*model.Engine, error) {
	var out model.Engine
	if err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/engines/"+url.PathEscape(id), nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EngineBusy reports whether an engine status is a transition that ends by itself.
func EngineBusy(s model.EngineStatus) bool {
	switch s {
	case model.EngineInstalling, model.EngineStarting, model.EngineStopping:
		return true
	}
	return false
}

// WaitEngine polls the engines of a node every interval until engine id leaves
// a busy status. progress, when not nil, sees every polled state. An engine
// that ends in the error status is returned with an error.
func (c *Client) WaitEngine(ctx context.Context, node, id string, interval time.Duration, progress func(model.Engine)) (*model.Engine, error) {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		engines, err := c.ListEngines(ctx, node)
		if err != nil {
			return nil, err
		}
		var e *model.Engine
		for i := range engines {
			if engines[i].ID == id {
				e = &engines[i]
			}
		}
		if e == nil {
			return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: fmt.Sprintf("runtime %q not found on node %s", id, node)}
		}
		if progress != nil {
			progress(*e)
		}
		if e.Status == model.EngineError {
			msg := fmt.Sprintf("runtime %s failed", e.ID)
			if e.Detail != "" {
				msg += ": " + e.Detail
			}
			return e, errors.New(msg)
		}
		if !EngineBusy(e.Status) {
			return e, nil
		}
		select {
		case <-ctx.Done():
			return e, fmt.Errorf("runtime %s is still %s: %w", e.ID, e.Status, ctx.Err())
		case <-t.C:
		}
	}
}
