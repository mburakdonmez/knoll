package apiclient

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/mburakdonmez/knoll/internal/model"
)

// CloneSource returns what a clone of a den would copy (GET dens/{id}/clone/source).
func (c *Client) CloneSource(ctx context.Context, node, id string) (*model.CloneSource, error) {
	var out model.CloneSource
	if err := c.doJSON(ctx, http.MethodGet, denPath(node, id)+"/clone/source", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckClone asks the target node of a clone for its plan (POST /api/v1/clones/check).
func (c *Client) CheckClone(ctx context.Context, node string, req model.CloneCheckRequest) (*model.ClonePlan, error) {
	var out model.ClonePlan
	if err := c.doJSON(ctx, http.MethodPost, nodePath(node)+"/clones/check", nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CloneDen starts a clone job on the source node. The clone is in state
// creating until the job ends.
func (c *Client) CloneDen(ctx context.Context, node, id string, req model.CloneRequest) (*model.CloneResponse, error) {
	var out model.CloneResponse
	if err := c.doJSON(ctx, http.MethodPost, denPath(node, id)+"/clone", nil, req, &out); err != nil {
		return nil, err
	}
	if _, err := validDen(&out.Clone); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlannedClone is the answer of PlanClone.
type PlannedClone struct {
	// Source is nil when the plan stopped before the source node answered.
	Source *model.CloneSource
	// Request is the request of the clone call: Node is "" for the source
	// node, else the relay id of the target node.
	Request model.CloneRequest
	Plan    model.ClonePlan
}

// SameNode reports whether a clone from src to dst stays on src.
func SameNode(src, dst *model.NodeSummary) bool {
	return src.ID == dst.ID
}

// CloneEnds finds den ref (on node nodeRef when set) and the target node to ("": the node of the
// den), both nodes as full summaries: the plan needs their versions, teams and runtimes. dryRun: the
// caller only shows the plan.
func (c *Client) CloneEnds(ctx context.Context, nodeRef, ref, to string, live, dryRun bool) (src *model.NodeSummary, b *model.Den, dst *model.NodeSummary, err error) {
	source, target := CopyEffect(live), EffectSend
	if dryRun {
		source, target = EffectOther, EffectOther
	}
	entry, b, err := c.FindDen(ctx, nodeRef, ref, source)
	if err != nil {
		return nil, nil, nil, err
	}
	l, err := c.nodeList(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	i := slices.IndexFunc(l.Nodes, func(n model.NodeSummary) bool { return NodeRef(&n) == NodeRef(entry) })
	if i < 0 {
		return nil, nil, nil, &Error{Status: http.StatusNotFound, Code: model.ErrNotFound, Message: fmt.Sprintf("node %s of den %s is not in the list of nodes now. Try again", NodeRef(entry), b.Name)}
	}
	src = &l.Nodes[i]
	dst = src
	if to != "" {
		if dst, err = c.nodeIn(ctx, l, to, target); err != nil {
			return nil, nil, nil, err
		}
	}
	return src, b, dst, nil
}

// PlanClone asks node src for the source of den b, then node dst for its plan, and adds the
// blockers only the client sees (old node or relay, other team, local den). The clone call decides.
func (t *Target) PlanClone(ctx context.Context, src *model.NodeSummary, b *model.Den, dst *model.NodeSummary, req model.CloneRequest) (*PlannedClone, error) {
	c := t.Client
	same := SameNode(src, dst)
	req.Node = ""
	if !same {
		req.Node = dst.ID
	}
	out := &PlannedClone{Request: req, Plan: model.ClonePlan{
		Engine: req.Engine, Isolation: req.Isolation, Name: req.Name, Steps: []string{}, Blockers: []model.CloneProblem{}, Warnings: []model.CloneProblem{},
	}}
	if out.Plan.Name == "" {
		out.Plan.Name = b.Name + "-copy"
	}
	block := func(p model.CloneProblem) { out.Plan.Blockers = append(out.Plan.Blockers, p) }

	if p, ok := nodeLacksClone(src); ok {
		block(p)
	}
	if !same {
		if p, ok := nodeLacksClone(dst); ok {
			block(p)
		}
		if src.Profile != dst.Profile || src.TeamID != dst.TeamID {
			block(model.CloneProblem{Code: model.CloneProblemOtherTeam, Message: fmt.Sprintf(
				"node %s is not in the team of den %s: a clone stays in the team of its den", dst.Name, b.Name)})
		} else if p, ok := t.relayLacksClone(ctx, src); ok {
			block(p)
		}
	}
	if req.DeleteOnStop {
		if p, ok := nodeLacksDeleteOnStop(dst); ok {
			block(p)
		}
	}
	if len(out.Plan.Blockers) > 0 {
		return out, nil
	}

	source, err := c.CloneSource(ctx, NodeRef(src), b.ID)
	if IsNeedsUpgrade(err) {
		block(model.CloneProblem{Code: model.CloneProblemNeedsUpgrade, Message: err.Error()})
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Source = source
	if !same && !source.LinkScoped {
		block(model.CloneProblem{Code: model.CloneProblemNeedsRelay, Message: fmt.Sprintf(
			"den %s is local to node %s. Clone it on this node, or create it through a team", b.Name, src.Name)})
		return out, nil
	}
	plan, err := c.CheckClone(ctx, NodeRef(dst), model.CloneCheckRequest{Source: *source, Request: req})
	if IsNeedsUpgrade(err) {
		block(model.CloneProblem{Code: model.CloneProblemNeedsUpgrade, Message: err.Error()})
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	plan.Steps = emptyIfNil(plan.Steps)
	plan.Blockers = emptyIfNil(plan.Blockers)
	plan.Warnings = emptyIfNil(plan.Warnings)
	out.Plan = *plan
	return out, nil
}

// nodeLacksClone is a needs_upgrade blocker when the summary of n shows a
// Knoll without the clone feature. A summary without a version (an offline
// relay node) says nothing: the calls then tell.
func nodeLacksClone(n *model.NodeSummary) (model.CloneProblem, bool) {
	if n.Version == "" && n.APIFeatures == nil || model.HasFeature(n.Version, n.APIFeatures, model.FeatureClone) {
		return model.CloneProblem{}, false
	}
	return model.CloneProblem{Code: model.CloneProblemNeedsUpgrade, Message: fmt.Sprintf(
		"node %s runs Knoll %s; clone needs Knoll v%s or newer. Upgrade it: %s",
		n.Name, displayVersion(n.Version), model.NodeFeatureSince[model.FeatureClone], UpgradeAdvice(NodeRef(n), n.Version, n.APIFeatures))}, true
}

// relayLacksClone is a needs_upgrade blocker when the relay of the team of n
// does not grant clones to other nodes. A relay that does not answer says nothing.
func (t *Target) relayLacksClone(ctx context.Context, n *model.NodeSummary) (model.CloneProblem, bool) {
	rc, err := t.RelayFor(n)
	if err != nil {
		return model.CloneProblem{}, false
	}
	info, err := rc.RelayInfo(ctx)
	if err != nil || slices.Contains(model.InferFeatures(info.Version, info.APIFeatures, model.RelayFeatureSince), model.RelayFeatureClone) {
		return model.CloneProblem{}, false
	}
	return model.CloneProblem{Code: model.CloneProblemNeedsUpgrade, Message: fmt.Sprintf(
		"relay %s runs Knoll %s; a clone to another node needs Knoll v%s or newer on the relay. The relay operator must update it",
		rc.BaseURL(), displayVersion(info.Version), model.RelayFeatureSince[model.RelayFeatureClone])}, true
}

func emptyIfNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// nodeLacksDeleteOnStop is the needs_upgrade blocker of a clone with
// DeleteOnStop to node n: as nodeLacksClone, for feature delete_on_stop.
func nodeLacksDeleteOnStop(n *model.NodeSummary) (model.CloneProblem, bool) {
	if n.Version == "" && n.APIFeatures == nil || model.HasFeature(n.Version, n.APIFeatures, model.FeatureDeleteOnStop) {
		return model.CloneProblem{}, false
	}
	return model.CloneProblem{Code: model.CloneProblemNeedsUpgrade, Message: fmt.Sprintf(
		"node %s runs Knoll %s; a clone with Delete when stopped needs Knoll v%s or newer. Upgrade it: %s",
		n.Name, displayVersion(n.Version), model.NodeFeatureSince[model.FeatureDeleteOnStop], UpgradeAdvice(NodeRef(n), n.Version, n.APIFeatures))}, true
}
