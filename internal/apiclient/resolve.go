package apiclient

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ResolveNode picks a node by ref, id or name. An empty ref picks the local node
// when the hub has one, else the only node, else it fails and lists the nodes.
func (c *Client) ResolveNode(ctx context.Context, ref string) (*model.NodeSummary, error) {
	nodes, err := c.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	return SelectNode(nodes, ref)
}

// SelectNode applies the ResolveNode rules to a node list.
func SelectNode(nodes []model.NodeSummary, ref string) (*model.NodeSummary, error) {
	if ref == "" {
		for i := range nodes {
			if nodes[i].Local {
				return &nodes[i], nil
			}
		}
		switch len(nodes) {
		case 0:
			return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: "no nodes are available: start `knoll serve` with the runner on, or connect a node to your relay"}
		case 1:
			return &nodes[0], nil
		}
		return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "several nodes are available, choose one with --node: " + listNodes(nodes)}
	}
	for i := range nodes {
		if nodes[i].Ref == ref {
			return &nodes[i], nil
		}
	}
	var match []int
	for i := range nodes {
		if nodes[i].ID == ref {
			match = append(match, i)
		}
	}
	if len(match) == 1 {
		return &nodes[match[0]], nil
	}
	if len(match) > 1 {
		return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf("node %q is in several teams, use the node ref: %s", ref, listNodes(pick(nodes, match)))}
	}
	for i := range nodes {
		if nodes[i].Name == ref {
			match = append(match, i)
		}
	}
	switch len(match) {
	case 1:
		return &nodes[match[0]], nil
	case 0:
		msg := fmt.Sprintf("node %q not found", ref)
		if len(nodes) > 0 {
			msg += "; available: " + listNodes(nodes)
		}
		return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: msg}
	}
	return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf("several nodes are named %q, use the node ref: %s", ref, listNodes(pick(nodes, match)))}
}

func pick(nodes []model.NodeSummary, idx []int) []model.NodeSummary {
	out := make([]model.NodeSummary, 0, len(idx))
	for _, i := range idx {
		out = append(out, nodes[i])
	}
	return out
}

func nodeLabel(n model.NodeSummary) string {
	if n.Name != "" {
		return n.Name
	}
	return n.ID
}

func listNodes(nodes []model.NodeSummary) string {
	parts := make([]string, 0, len(nodes))
	for _, n := range nodes {
		s := NodeRef(&n)
		if n.Name != "" && n.Name != s {
			s += " (" + n.Name + ")"
		}
		if !n.Online {
			s += " [offline]"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// SelectDen finds a den by id, else by name, in a den list.
func SelectDen(dens []model.Den, ref string) (*model.Den, bool) {
	for i := range dens {
		if dens[i].ID == ref {
			return &dens[i], true
		}
	}
	for i := range dens {
		if dens[i].Name == ref {
			return &dens[i], true
		}
	}
	return nil, false
}

// ResolveDen finds a den by id or name on one node.
func (c *Client) ResolveDen(ctx context.Context, node, ref string) (*model.Den, error) {
	if ref == "" {
		return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "a den id or name is required"}
	}
	dens, err := c.Dens(ctx, node)
	if err != nil {
		return nil, err
	}
	if b, ok := SelectDen(dens, ref); ok {
		return b, nil
	}
	return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: fmt.Sprintf("den %q not found on node %s", ref, node)}
}

// FindDen locates a den by id, else by name, in GET /api/v1/dens:
// on one node when nodeRef is set, else on every node. Several matches fail
// with the refs of their nodes.
func (c *Client) FindDen(ctx context.Context, nodeRef, ref string) (*model.NodeSummary, *model.Den, error) {
	m := c.FindDens(ctx, nodeRef, []string{ref})[0]
	return m.Node, m.Den, m.Err
}

// DenMatch is the answer of FindDens for one ref: Node and Den, or Err.
type DenMatch struct {
	Ref  string
	Node *model.NodeSummary
	Den  *model.Den
	Err  error
}

// FindDens is FindDen for several refs with one den list. The answers are in
// the order of refs. An empty ref fails without the list.
func (c *Client) FindDens(ctx context.Context, nodeRef string, refs []string) []DenMatch {
	var list model.DenList
	var err error
	if slices.ContainsFunc(refs, func(ref string) bool { return ref != "" }) {
		list, err = c.densOn(ctx, nodeRef)
	}
	out := make([]DenMatch, len(refs))
	for i, ref := range refs {
		out[i] = DenMatch{Ref: ref, Err: err}
		if err == nil || ref == "" {
			out[i].Node, out[i].Den, out[i].Err = selectEntry(list, ref)
		}
	}
	return out
}

// densOn is AllDens of the node nodeRef names, or of every node when it is empty.
func (c *Client) densOn(ctx context.Context, nodeRef string) (model.DenList, error) {
	if nodeRef == "" {
		return c.AllDens(ctx, "")
	}
	n, err := c.ResolveNode(ctx, nodeRef)
	if err != nil {
		return model.DenList{}, err
	}
	return c.AllDens(ctx, NodeRef(n))
}

// selectEntry applies the FindDen rules to a den list.
func selectEntry(list model.DenList, ref string) (*model.NodeSummary, *model.Den, error) {
	if ref == "" {
		return nil, nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "a den id or name is required"}
	}
	var hits []model.DenEntry
	for _, e := range list.Dens {
		if e.Den.ID == ref {
			hits = append(hits, e)
		}
	}
	if len(hits) == 0 {
		for _, e := range list.Dens {
			if e.Den.Name == ref {
				hits = append(hits, e)
			}
		}
	}
	switch len(hits) {
	case 1:
		n := EntryNode(hits[0])
		return &n, &hits[0].Den, nil
	case 0:
		return nil, nil, notFoundIn(ref, list)
	}
	refs := make([]string, len(hits))
	for i, h := range hits {
		refs[i] = h.NodeRef
		if h.NodeName != "" && h.NodeName != h.NodeRef {
			refs[i] += " (" + h.NodeName + ")"
		}
	}
	return nil, nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf(
		"several nodes have a den %q, choose one with --node <ref> or use the den id: %s", ref, strings.Join(refs, ", "))}
}

// notFoundIn says that ref is in no list; nodes that did not answer may hide it.
func notFoundIn(ref string, list model.DenList) error {
	failed := make([]string, len(list.Errors))
	for i, e := range list.Errors {
		failed[i] = fmt.Sprintf("node %s: %s", e.NodeName, e.Error)
	}
	if len(list.Dens) == 0 && len(failed) > 0 {
		// No node could answer: their errors (for example no runtime) say more than not_found.
		return &Error{Status: 503, Code: model.ErrUnavailable, Message: strings.Join(failed, "; ")}
	}
	msg := fmt.Sprintf("den %q not found", ref)
	if len(failed) > 0 {
		msg += " (" + strings.Join(failed, "; ") + ")"
	}
	return &Error{Status: 404, Code: model.ErrNotFound, Message: msg}
}

// CreateNodes are the nodes that can take a new den now: online, with
// "create" allowed (a local node has no allowed list), the local node first.
func CreateNodes(nodes []model.NodeSummary) []model.NodeSummary {
	var out []model.NodeSummary
	for _, n := range nodes {
		if (n.Online || n.Local) && (n.Allowed == nil || slices.Contains(n.Allowed, model.ActionCreate)) {
			out = append(out, n)
		}
	}
	return out
}

// SelectCreateNode picks the node of a create: ref as in SelectNode, else the
// only node that can create. Several candidates need a ref.
func SelectCreateNode(nodes []model.NodeSummary, ref string) (*model.NodeSummary, error) {
	if ref != "" {
		return SelectNode(nodes, ref)
	}
	can := CreateNodes(nodes)
	switch len(can) {
	case 0:
		return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: "no node can create dens for you: start `knoll serve` with the runner on, connect a node to your team, or ask a team manager for the create permission"}
	case 1:
		return &can[0], nil
	}
	return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "several nodes can create dens, choose one with --node: " + listNodes(can)}
}
