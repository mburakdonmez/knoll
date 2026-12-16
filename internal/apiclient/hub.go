package apiclient

import (
	"context"
	"net/http"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Nodes lists the nodes the hub can reach (on a local hub, only those of the
// --profile and --team the target selects).
func (c *Client) Nodes(ctx context.Context) ([]model.NodeSummary, error) {
	out, err := list[model.NodeSummary](ctx, c, "/api/v1/nodes")
	if err != nil || c.filter == nil {
		return out, err
	}
	kept := out[:0]
	for _, n := range out {
		if c.filter(n) {
			kept = append(kept, n)
		}
	}
	return kept, nil
}

// NodeRef is the path segment of a node in /api/v1/nodes/{ref}/...
func NodeRef(n *model.NodeSummary) string {
	if n.Ref != "" {
		return n.Ref
	}
	return n.ID
}

// Me returns who is calling and, on a relay, their teams and current team.
func (c *Client) Me(ctx context.Context) (*model.Me, error) {
	var out model.Me
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/me", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Settings returns the settings of the local process (local hub only).
func (c *Client) Settings(ctx context.Context) (*model.Settings, error) {
	var out model.Settings
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/settings", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutSettings saves s and returns the applied settings (local hub only).
func (c *Client) PutSettings(ctx context.Context, s model.Settings) (*model.Settings, error) {
	var out model.Settings
	if err := c.doJSON(ctx, http.MethodPut, "/api/v1/settings", nil, s, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
