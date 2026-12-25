package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Nodes lists the nodes the hub can reach (on a local hub, only those of the
// --profile and --team the target selects).
func (c *Client) Nodes(ctx context.Context) ([]model.NodeSummary, error) {
	l, err := c.NodeList(ctx)
	return l.Nodes, err
}

// nodeList is Nodes of every profile and team, with what is not in the list.
// Missing is nil when the server does not tell (see missingNodes).
func (c *Client) nodeList(ctx context.Context) (model.NodeList, error) {
	if c.nodes != nil {
		if l := c.nodes.Swap(nil); l != nil {
			return *l, nil
		}
	}
	var raw json.RawMessage
	var out model.NodeList
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/nodes", url.Values{"missing": {"true"}}, nil, &raw); err != nil {
		return out, err
	}
	var err error
	if bytes.HasPrefix(raw, []byte("[")) {
		err = json.Unmarshal(raw, &out.Nodes)
	} else {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return out, fmt.Errorf("decode GET /api/v1/nodes response: %w", err)
	}
	return out, nil
}

// missingNodes returns the profiles and teams of the --profile and --team of c whose
// nodes a list does not have. told is what the server said. A hub before 0.3.2 says
// nothing: then the profiles that are not valid are missing, and a team whose node
// list failed stays unknown. onHub is false for the list of a relay, which has no profiles.
func (c *Client) missingNodes(ctx context.Context, told []model.MissingNodes, onHub bool) []model.MissingNodes {
	if told == nil && onHub {
		ps, err := c.profiles, error(nil)
		if ps == nil {
			ps, err = c.Profiles(ctx)
		}
		if err != nil && !IsNotFound(err) {
			told = append(told, model.MissingNodes{Ref: model.AllProfiles, Profile: model.AllProfiles})
		}
		for _, p := range ps {
			if !p.Valid {
				told = append(told, model.MissingNodes{Ref: p.Name, Profile: p.Name})
			}
		}
	}
	if c.filter == nil {
		return told
	}
	return slices.DeleteFunc(slices.Clone(told), func(m model.MissingNodes) bool { return !c.keeps(m) })
}

// keeps reports whether m can have nodes of the --profile and --team of c.
func (c *Client) keeps(m model.MissingNodes) bool {
	if m.Profile == model.AllProfiles || c.missing != nil {
		return m.Profile == model.AllProfiles || c.missing(m)
	}
	return c.filter(model.NodeSummary{Profile: m.Profile, TeamID: m.TeamID, TeamName: m.TeamName})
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
