package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

func nodePath(node string) string {
	return "/api/v1/nodes/" + url.PathEscape(node) + "/api/v1"
}

func denPath(node, id string) string {
	return nodePath(node) + "/dens/" + url.PathEscape(id)
}

// NodeInfo returns GET /api/v1/node of one node.
func (c *Client) NodeInfo(ctx context.Context, node string) (*model.NodeInfo, error) {
	var out model.NodeInfo
	if err := c.doJSON(ctx, http.MethodGet, nodePath(node)+"/node", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Dens lists the dens of a node, without those that are not valid (model.Den.Valid).
func (c *Client) Dens(ctx context.Context, node string) ([]model.Den, error) {
	var out []model.Den
	if err := c.doJSON(ctx, http.MethodGet, nodePath(node)+"/dens", nil, nil, &out); err != nil {
		return nil, err
	}
	out, _ = model.ValidDens(out)
	return out, nil
}

// oneDen is doJSON for a call that answers one den. A den that is not valid is an error.
func (c *Client) oneDen(ctx context.Context, method, path string, in any) (*model.Den, error) {
	var out model.Den
	if err := c.doJSON(ctx, method, path, nil, in, &out); err != nil {
		return nil, err
	}
	return validDen(&out)
}

func validDen(b *model.Den) (*model.Den, error) {
	if !b.Valid() {
		return nil, &Error{Status: http.StatusBadGateway, Code: model.ErrUnavailable, Message: model.InvalidDen}
	}
	return b, nil
}

// AllDens lists the dens of every node (GET /api/v1/dens), or of one
// node ref. Nodes that did not answer are in Errors. A den that is not valid is
// not in the list: Errors has an entry for its node.
func (c *Client) AllDens(ctx context.Context, node string) (model.DenList, error) {
	var q url.Values
	if node != "" {
		q = url.Values{"node": {node}}
	}
	var out model.DenList
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/dens", q, nil, &out); err != nil {
		return out, err
	}
	invalid := map[string]bool{} // node refs with an error entry
	out.Dens = slices.DeleteFunc(out.Dens, func(e model.DenEntry) bool {
		if e.Den.Valid() {
			return false
		}
		if !invalid[e.NodeRef] {
			invalid[e.NodeRef] = true
			out.Errors = append(out.Errors, model.DenListError{NodeRef: e.NodeRef, NodeName: e.NodeName, Error: model.InvalidDen, Listed: true})
		}
		return true
	})
	if c.filter == nil {
		return out, nil
	}
	// --profile/--team on a local hub: keep the dens and errors of those nodes.
	out.Dens = slices.DeleteFunc(out.Dens, func(e model.DenEntry) bool { return !c.filter(EntryNode(e)) })
	if len(out.Errors) == 0 {
		return out, nil
	}
	drop := map[string]bool{} // refs that are in no selected profile and team
	all, err := c.nodeList(ctx)
	if err != nil {
		return out, err
	}
	for _, n := range all.Nodes {
		drop[NodeRef(&n)] = !c.filter(n)
	}
	for _, m := range out.Missing {
		drop[m.Ref] = !c.keeps(m)
	}
	out.Missing = slices.DeleteFunc(out.Missing, func(m model.MissingNodes) bool { return drop[m.Ref] })
	// An error of a node that the hub no longer lists stays: the list has no dens of it.
	out.Errors = slices.DeleteFunc(out.Errors, func(e model.DenListError) bool { return drop[e.NodeRef] })
	return out, nil
}

// EntryNode is the node of a den entry, as far as the entry tells.
func EntryNode(e model.DenEntry) model.NodeSummary {
	return model.NodeSummary{
		ID: e.NodeID, Ref: e.NodeRef, Name: e.NodeName, Profile: e.Profile, TeamID: e.TeamID, TeamName: e.TeamName,
		Via: e.Via, Local: e.Via == "local", Online: true,
	}
}

// Den returns one den by id.
func (c *Client) Den(ctx context.Context, node, id string) (*model.Den, error) {
	return c.oneDen(ctx, http.MethodGet, denPath(node, id), nil)
}

// CreateDen creates a den. The returned state is creating or running.
// DeleteOnStop needs a node with feature delete_on_stop: an older node
// would keep the den when it stops.
func (c *Client) CreateDen(ctx context.Context, node string, req model.CreateDenRequest) (*model.Den, error) {
	if req.DeleteOnStop {
		if err := c.needsNodeFeature(ctx, node, model.FeatureDeleteOnStop, "Delete when stopped"); err != nil {
			return nil, err
		}
	}
	return c.oneDen(ctx, http.MethodPost, nodePath(node)+"/dens", req)
}

// DeleteDen removes a den and its container.
func (c *Client) DeleteDen(ctx context.Context, node, id string) error {
	return c.doJSON(ctx, http.MethodDelete, denPath(node, id), nil, nil, nil)
}

// ForgetDen removes a den whose container is in another engine from Knoll only: nothing in an engine is deleted.
// It needs a node with feature den_forget: an older node would delete the den.
func (c *Client) ForgetDen(ctx context.Context, node, id string) error {
	if err := c.needsNodeFeature(ctx, node, model.FeatureDenForget, "the removal of a den from Knoll only"); err != nil {
		return err
	}
	return c.doJSON(ctx, http.MethodDelete, denPath(node, id), url.Values{"forget": {"true"}}, nil, nil)
}

// StartDen starts a stopped den. In the state error the den can
// still run: then the node waits again until it is ready.
func (c *Client) StartDen(ctx context.Context, node, id string) (*model.Den, error) {
	return c.oneDen(ctx, http.MethodPost, denPath(node, id)+"/start", nil)
}

// StopDen stops a running den. A den with DeleteOnStop is
// deleted: the answer has Deleted set.
func (c *Client) StopDen(ctx context.Context, node, id string) (*model.Den, error) {
	return c.oneDen(ctx, http.MethodPost, denPath(node, id)+"/stop", nil)
}

// RestartDen stops a den and starts it again as one action, also in the
// state error. A den with DeleteOnStop stays if it starts again.
// Node feature delete_on_stop.
func (c *Client) RestartDen(ctx context.Context, node, id string) (*model.Den, error) {
	if err := c.needsNodeFeature(ctx, node, model.FeatureDeleteOnStop, "restart"); err != nil {
		return nil, err
	}
	return c.oneDen(ctx, http.MethodPost, denPath(node, id)+"/restart", nil)
}

// SetDeleteOnStop turns "delete when stopped" of a den on or off (PATCH
// of the den). On needs a running den, off only its container. Node feature delete_on_stop.
func (c *Client) SetDeleteOnStop(ctx context.Context, node, id string, on bool) (*model.Den, error) {
	if err := c.needsNodeFeature(ctx, node, model.FeatureDeleteOnStop, "Delete when stopped"); err != nil {
		return nil, err
	}
	return c.oneDen(ctx, http.MethodPatch, denPath(node, id), model.UpdateDenRequest{DeleteOnStop: &on})
}

// needsNodeFeature returns a needs_upgrade error when the node does not
// have feature. what names it in the message.
func (c *Client) needsNodeFeature(ctx context.Context, node, feature, what string) error {
	info, err := c.NodeInfo(ctx, node)
	if err != nil {
		return err
	}
	return checkNodeFeature(info, node, feature, what)
}

// checkNodeFeature is needsNodeFeature for a node whose info is known.
func checkNodeFeature(info *model.NodeInfo, node, feature, what string) error {
	if model.HasFeature(info.Version, info.APIFeatures, feature) {
		return nil
	}
	return &Error{
		Status: http.StatusNotFound, Code: model.ErrNotFound, Detail: model.DetailNeedsUpgrade,
		Message: fmt.Sprintf("node %s runs Knoll %s; %s needs Knoll v%s or newer. Upgrade it: %s",
			info.Name, displayVersion(info.Version), what, model.NodeFeatureSince[feature],
			UpgradeAdvice(node, info.Version, info.APIFeatures)),
	}
}

// WaitDen polls a den every interval until it leaves the creating
// state, then returns it. A den in the error state is returned with an error.
func (c *Client) WaitDen(ctx context.Context, node, id string, interval time.Duration) (*model.Den, error) {
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		b, err := c.Den(ctx, node, id)
		if err != nil {
			return nil, err
		}
		switch b.State {
		case model.StateError:
			if b.Error != "" {
				return b, fmt.Errorf("den %s failed: %s", b.Name, b.Error)
			}
			return b, fmt.Errorf("den %s failed", b.Name)
		case model.StateCreating:
		default:
			return b, nil
		}
		select {
		case <-ctx.Done():
			return b, fmt.Errorf("den %s is still %s: %w", b.Name, b.State, ctx.Err())
		case <-t.C:
		}
	}
}

// Exec runs a command in a den and waits for it to end. A non-zero exit
// code is not an error: read ExecResult.ExitCode.
func (c *Client) Exec(ctx context.Context, node, id string, req model.ExecRequest) (*model.ExecResult, error) {
	var out model.ExecResult
	if err := c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/exec", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Screenshot returns a PNG of the desktop of a den.
func (c *Client) Screenshot(ctx context.Context, node, id string) ([]byte, error) {
	return c.doBytes(ctx, request{method: http.MethodGet, path: denPath(node, id) + "/screenshot"})
}

// Input sends one mouse or keyboard action to the desktop of a den. It
// checks the typing and motion options first. A node before 0.2.4 returns an empty result.
// A node without feature human_input gets the old name of the mode human. The result always has the new name.
func (c *Client) Input(ctx context.Context, node, id string, req model.InputRequest) (model.InputResult, error) {
	var out model.InputResult
	typing, err := req.ResolveTyping()
	if err != nil {
		return out, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: err.Error()}
	}
	motion, err := req.ResolveMotion()
	if err != nil {
		return out, &Error{Status: http.StatusBadRequest, Code: model.ErrBadRequest, Message: err.Error()}
	}
	if typing.Mode != model.TypingImmediate || motion.Mode != model.MotionInstant {
		info, err := c.NodeInfo(ctx, node)
		if err != nil {
			return out, err
		}
		if typing.Mode != model.TypingImmediate {
			if err := checkNodeFeature(info, node, model.FeatureTyping, "typing mode "+typing.Mode); err != nil {
				return out, err
			}
		}
		if motion.Mode != model.MotionInstant {
			if err := checkNodeFeature(info, node, model.FeatureMotion, "motion mode "+motion.Mode); err != nil {
				return out, err
			}
		}
		typingName, motionName := model.TypingHuman, model.MotionHuman
		if !model.HasFeature(info.Version, info.APIFeatures, model.FeatureHumanInput) {
			typingName, motionName = model.LegacyTypingHuman, model.LegacyMotionHuman
		}
		// Copies: the caller keeps its options.
		if typing.Mode == model.TypingHuman {
			o := *req.Typing
			o.Mode, req.Typing = typingName, &o
		}
		if motion.Mode == model.MotionHuman {
			o := *req.Motion
			o.Mode, req.Motion = motionName, &o
		}
	}
	b, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	body, err := c.doBytes(ctx, request{method: http.MethodPost, path: denPath(node, id) + "/input", body: bytes.NewReader(b), contentType: "application/json"})
	if err != nil || len(bytes.TrimSpace(body)) == 0 {
		return out, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("decode input response: %w", err)
	}
	if out.Mode == model.LegacyTypingHuman || out.Mode == model.LegacyMotionHuman {
		out.Mode = model.TypingHuman
	}
	return out, nil
}

// Logs returns the last tail lines of the den container logs (tail <= 0: server default).
func (c *Client) Logs(ctx context.Context, node, id string, tail int) (string, error) {
	var q url.Values
	if tail > 0 {
		q = url.Values{"tail": {strconv.Itoa(tail)}}
	}
	b, err := c.doBytes(ctx, request{method: http.MethodGet, path: denPath(node, id) + "/logs", query: q})
	if err != nil {
		return "", err
	}
	return string(b), nil
}
