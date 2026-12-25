package apiclient

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Effect is what a command does to the den or node that it looks up. When a node or
// a relay did not answer, a name can also belong to a den or node that is not in the
// list. Then the effect decides: go on with a warning, or refuse. Each caller of a
// lookup states its effect. The zero Effect is refused like EffectDestroy.
type Effect int

const (
	// EffectOther reads, or changes a state that can be changed back. It warns.
	EffectOther Effect = iota + 1
	// EffectSend sends data, input or secrets, or opens the network. It is
	// refused, except on this machine.
	EffectSend
	// EffectDestroy deletes something or stops a den for a copy. It is refused.
	EffectDestroy
	// EffectStop is EffectDestroy for a den that a stop deletes, else EffectOther. A restart has
	// it too: the node deletes such a den when it does not start again.
	EffectStop
	effectCopy
)

// CopyEffect is the effect of a copy of a den (clone, export): EffectDestroy when the
// den stops for the copy, else EffectSend.
func CopyEffect(live bool) Effect {
	if live {
		return EffectSend
	}
	return effectCopy
}

// refused reports whether e on den b needs more than a name while a node is missing.
// here: b is on this machine.
func (e Effect) refused(b *model.Den, here bool) bool {
	switch e {
	case EffectOther:
		return false
	case EffectSend:
		return !here
	case EffectStop:
		return b.DeleteOnStop
	case effectCopy:
		stops := b.State == model.StateRunning && !b.DeleteOnStop
		return stops || !here
	}
	return true
}

type warnKey struct{}

// WithWarnings returns a context whose lookups call warn with each warning. Without
// it nobody sees the warnings.
func WithWarnings(ctx context.Context, warn func(string)) context.Context {
	return context.WithValue(ctx, warnKey{}, warn)
}

func warnf(ctx context.Context, format string, args ...any) {
	if warn, ok := ctx.Value(warnKey{}).(func(string)); ok {
		warn("Warning: " + fmt.Sprintf(format, args...))
	}
}

// wording has the parts of a message that depend on who reads it.
type wording struct {
	option string // how the user names a node: a flag, or a field of an MCP tool
	hub    string // the advice to use a local hub, whose refs always select; "": it does not help
}

func (c *Client) wording() wording {
	w := wording{option: "--node", hub: "use a local `knoll serve`, or "}
	if c.program == "mcp" {
		w.option = "`node`"
	}
	return w
}

// newName is the advice for n when no value selects it: see nodeValue.
func (w wording) newName(n model.NodeSummary) string {
	const plain = " a new name with only letters, digits, '.', '_' and '-'"
	if n.Profile != "" {
		return "give the profile of the node" + plain + " (`knoll profile rename`)"
	}
	return w.hub + "give this node or the other one" + plain
}

// ResolveNode picks a node by ref, id or name. An empty ref picks the local node
// when the hub has one, else the only node, else it fails and lists the nodes.
// A name, or the only node when it is not local, while a relay or a team is missing follows eff.
func (c *Client) ResolveNode(ctx context.Context, ref string, eff Effect) (*model.NodeSummary, error) {
	l, err := c.nodeList(ctx)
	if err != nil {
		return nil, err
	}
	return c.nodeIn(ctx, l, ref, eff)
}

// nodeIn is ResolveNode in a list.
func (c *Client) nodeIn(ctx context.Context, l model.NodeList, ref string, eff Effect) (*model.NodeSummary, error) {
	n, missing, err := c.selectNode(ctx, l, ref)
	if err != nil || missing == nil {
		return n, err
	}
	what := missing()
	if what == "" {
		return n, nil
	}
	option, why := "the node ref", "The name alone is not sufficient, because these did not answer and can have a node with the same name"
	if ref == "" {
		option, why = c.wording().option, "It is the only node in the list, but these did not answer and can have another one"
	}
	if eff.refused(&model.Den{}, n.Local) {
		give := c.wording().newName(*n)
		if ref := NodeRef(n); model.PlainArg(ref) {
			give = "give " + option + " " + ref
		}
		return nil, &Error{Status: 409, Code: model.ErrConflict, Message: fmt.Sprintf("%s to use node %s. %s: %s", give, quoted(nodeLabel(*n)), why, what)}
	}
	if ref != "" {
		why = "These did not answer and can have a node with the same name"
	}
	warnf(ctx, "this command uses node %s. %s: %s", nodeText(*n), why, what)
	return n, nil
}

// selectNode is SelectNode in the profiles and teams of c. missing is set when ref is
// not a sure name of the node: it says what is not in the list, "" for nothing.
func (c *Client) selectNode(ctx context.Context, l model.NodeList, ref string) (n *model.NodeSummary, missing func() string, err error) {
	hub := len(l.Nodes) == 0 || slices.ContainsFunc(l.Nodes, onHub)
	what := func() string { return missingText(nil, c.missingNodes(ctx, l.Missing, hub)) }
	nodes := l.Nodes
	if c.filter != nil {
		nodes = slices.DeleteFunc(slices.Clone(nodes), func(n model.NodeSummary) bool { return !c.filter(n) })
	}
	n, err = c.wording().selectNode(nodes, ref)
	if e, ok := err.(*Error); ok && e.Code == model.ErrNotFound && l.Missing != nil {
		if s := what(); s != "" {
			e.Message += "; not in the list: " + s
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if ref == "" && n.Local || refWins(n, ref) || n.ID == ref && model.GeneratedNodeID(ref) {
		return n, nil, nil
	}
	return n, what, nil
}

// onHub reports whether n comes from a local hub: a relay has no local node and no profiles.
func onHub(n model.NodeSummary) bool { return n.Local || n.Profile != "" }

// refWins reports whether ref is the ref of n, and no owner of another node can choose
// that ref. A hub makes the refs of its list. On a relay the ref is the node id, which
// the owner of the node can choose, so only an id that Knoll generated wins.
func refWins(n *model.NodeSummary, ref string) bool {
	return NodeRef(n) == ref && (n.Local || ref != n.ID || model.GeneratedNodeID(ref))
}

// SelectNode applies the ResolveNode rules to a node list: a ref wins (refWins), else ref
// must be the id or the name of only one node.
func SelectNode(nodes []model.NodeSummary, ref string) (*model.NodeSummary, error) {
	return wording{option: "--node"}.selectNode(nodes, ref)
}

func (w wording) selectNode(nodes []model.NodeSummary, ref string) (*model.NodeSummary, error) {
	all := func(model.NodeSummary) bool { return true }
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
		return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "several nodes are available, choose one with " + w.option + ": " + w.choices(nodes, all)}
	}
	match := matchNodes(nodes, ref)
	switch len(match) {
	case 1:
		return &nodes[match[0]], nil
	case 0:
		msg := fmt.Sprintf("node %q not found", ref)
		if len(nodes) > 0 {
			msg += "; available: " + w.choices(nodes, all)
		}
		return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: msg}
	}
	ids := 0
	choices := make([]string, len(match))
	for j, i := range match {
		if nodes[i].ID == ref {
			ids++
		}
		choices[j] = w.choice(nodes[i], nodeValue(nodes, i))
	}
	what := "several nodes are named %q"
	switch ids {
	case 0:
	case len(match):
		what = "node %q is in several teams"
	default:
		what = "several nodes have the id or the name %q"
	}
	return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf(what+", choose one: %s", ref, strings.Join(choices, ", "))}
}

// matchNodes are the nodes that ref can mean: only one when it is a ref that wins.
func matchNodes(nodes []model.NodeSummary, ref string) []int {
	var match []int
	for i := range nodes {
		if refWins(&nodes[i], ref) {
			return []int{i}
		}
		if nodes[i].ID == ref || nodes[i].Name == ref {
			match = append(match, i)
		}
	}
	return match
}

// nodeValue is the text that a message proposes for nodes[i]: its ref, else on a relay its name. It is
// "" when none of them is plain and selects only this node. The ref of a hub is not plain when the name
// of its profile is not. On a relay, the owner of a node can choose the id.
func nodeValue(nodes []model.NodeSummary, i int) string {
	values := []string{NodeRef(&nodes[i])}
	if !onHub(nodes[i]) {
		values = append(values, nodes[i].Name)
	}
	for _, v := range values {
		if m := matchNodes(nodes, v); model.PlainArg(v) && len(m) == 1 && m[0] == i {
			return v
		}
	}
	return ""
}

// nodeValue is the function nodeValue for the node n of a den entry.
func (c *Client) nodeValue(ctx context.Context, n *model.NodeSummary) string {
	ref := NodeRef(n)
	if refWins(n, ref) && model.PlainArg(ref) {
		return ref
	}
	l, err := c.nodeList(ctx)
	if err != nil {
		return ""
	}
	i := slices.IndexFunc(l.Nodes, func(x model.NodeSummary) bool { return NodeRef(&x) == ref })
	if i < 0 {
		return ""
	}
	return nodeValue(l.Nodes, i)
}

// quoted is a name that others chose, for a message.
func quoted(s string) string { return model.Quoted(s, model.MaxLabel) }

// shownRef is a ref that a message names but does not propose: in quotes when it is not plain.
func shownRef(ref string) string { return model.CommandArg(ref, quoted(ref)) }

func nodeLabel(n model.NodeSummary) string {
	if n.Name != "" {
		return n.Name
	}
	return n.ID
}

// nodeText is n in a message that proposes nothing.
func nodeText(n model.NodeSummary) string { return nameAndRef(n.Name, NodeRef(&n)) + offlineMark(n) }

func offlineMark(n model.NodeSummary) string {
	if n.Online {
		return ""
	}
	return " [offline]"
}

// choice is n in a list of choices, with the value that selects it (see nodeValue).
func (w wording) choice(n model.NodeSummary, value string) string {
	switch value {
	case "":
		return quoted(nodeLabel(n)) + " (no value selects this node here: " + w.newName(n) + ")" + offlineMark(n)
	case NodeRef(&n):
		return nodeText(n)
	}
	return "the name " + quoted(value) + " (the id of this node does not select it)" + offlineMark(n)
}

// choices are the nodes that show accepts, with the values that select them among all nodes.
func (w wording) choices(nodes []model.NodeSummary, show func(model.NodeSummary) bool) string {
	var parts []string
	for i, n := range nodes {
		if show(n) {
			parts = append(parts, w.choice(n, nodeValue(nodes, i)))
		}
	}
	return strings.Join(parts, ", ")
}

// FindDen locates a den by id or name in GET /api/v1/dens: on one node when nodeRef is
// set, else on every node. Several matches fail with the dens and their nodes. A name
// while a node is missing follows eff.
func (c *Client) FindDen(ctx context.Context, nodeRef, ref string, eff Effect) (*model.NodeSummary, *model.Den, error) {
	m := c.FindDens(ctx, nodeRef, []string{ref}, eff)[0]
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
func (c *Client) FindDens(ctx context.Context, nodeRef string, refs []string, eff Effect) []DenMatch {
	var list model.DenList
	var missing func() string
	var err error
	if slices.ContainsFunc(refs, func(ref string) bool { return ref != "" }) {
		list, missing, err = c.densOn(ctx, nodeRef)
	}
	out := make([]DenMatch, len(refs))
	for i, ref := range refs {
		out[i] = DenMatch{Ref: ref, Err: err}
		if err == nil || ref == "" {
			out[i].Node, out[i].Den, out[i].Err = c.selectEntry(ctx, list, ref)
		}
	}
	if missing != nil {
		c.guardNames(ctx, list, out, eff, missing)
	}
	return out
}

// densOn is AllDens of the node nodeRef names, or of every node when it is empty.
// missing says which nodes, profiles and teams are not in the list; nil: nodeRef
// is a ref, so no other node counts.
func (c *Client) densOn(ctx context.Context, nodeRef string) (list model.DenList, missing func() string, err error) {
	if nodeRef == "" {
		list, err = c.AllDens(ctx, "")
		return list, func() string {
			hub := len(list.Dens) == 0 || slices.ContainsFunc(list.Dens, func(e model.DenEntry) bool { return onHub(EntryNode(e)) })
			return missingText(list.Errors, c.missingNodes(ctx, list.Missing, hub))
		}, err
	}
	l, err := c.nodeList(ctx)
	if err != nil {
		return list, nil, err
	}
	n, missing, err := c.selectNode(ctx, l, nodeRef)
	if err != nil {
		return list, nil, err
	}
	list, err = c.AllDens(ctx, NodeRef(n))
	return list, missing, err
}

// guardNames applies eff to each den of found that a name found, while a node is
// missing. found is from list.
func (c *Client) guardNames(ctx context.Context, list model.DenList, found []DenMatch, eff Effect, missing func() string) {
	checked := list.Missing != nil // the hub made sure that a node with via "self" is this machine
	what, asked := "", false
	var used []string
	for i := range found {
		m := &found[i]
		if m.Err != nil || m.Den.ID == m.Ref {
			continue
		}
		if !asked {
			what, asked = missing(), true
		}
		if what == "" {
			return
		}
		if eff.refused(m.Den, m.Node.Local || checked && m.Node.Via == "self") {
			m.Err = &Error{Status: 409, Code: model.ErrConflict, Message: fmt.Sprintf(
				"%s to use den %s on node %s. The name alone is not sufficient, because these did not answer and can have a den with the same name: %s",
				c.howToSelect(ctx, list, m), quoted(m.Den.Name), quoted(nodeLabel(*m.Node)), what)}
			m.Node, m.Den = nil, nil
			continue
		}
		used = append(used, denOnNode(m.Den, nodeText(*m.Node)))
	}
	if len(used) > 0 {
		warnf(ctx, "this command uses %s. These did not answer and can have a den with the same name: %s", strings.Join(used, ", "), what)
	}
}

// howToSelect is the next step for the den of m: its id, when it selects only this den of
// list, and its node.
func (c *Client) howToSelect(ctx context.Context, list model.DenList, m *DenMatch) string {
	var give []string
	if selectsOne(list, m.Den.ID) {
		give = append(give, "the den id "+m.Den.ID)
	}
	if v := c.nodeValue(ctx, m.Node); v != "" {
		give = append(give, c.wording().option+" "+v)
	}
	if len(give) == 0 {
		return c.wording().newName(*m.Node)
	}
	return "give " + strings.Join(give, " or ")
}

// selectsOne reports whether id is the id or the name of a den on only one node of list.
func selectsOne(list model.DenList, id string) bool {
	ref, found := "", false
	for i := range list.Dens {
		e := &list.Dens[i]
		if e.Den.ID != id && e.Den.Name != id {
			continue
		}
		if found && e.NodeRef != ref {
			return false
		}
		ref, found = e.NodeRef, true
	}
	return found
}

// missingText names the nodes, profiles and teams that are not in a list. The reasons are
// fixed texts, because a node or a relay chooses the text of its errors.
func missingText(errs []model.DenListError, missing []model.MissingNodes) string {
	var out []string
	refs := map[string]bool{}
	for _, m := range missing {
		refs[m.Ref] = true
		out = append(out, missingName(m)+": "+missingReason(m))
	}
	for _, e := range errs {
		if !e.Listed && !refs[e.NodeRef] {
			out = append(out, "node "+nameAndRef(e.NodeName, e.NodeRef)+": "+cmp.Or(failReason(e.Error), "an error"))
		}
	}
	return strings.Join(out, "; ")
}

func missingName(m model.MissingNodes) string {
	switch {
	case m.Profile == model.AllProfiles:
		return m.Name()
	case m.TeamID == "":
		return "profile " + quoted(m.Profile)
	case m.TeamName == "":
		return "team " + quoted(m.TeamID) + " of profile " + quoted(m.Profile)
	}
	return "team " + quoted(m.TeamName) + " of profile " + quoted(m.Profile)
}

func missingReason(m model.MissingNodes) string {
	switch {
	case m.Profile == model.AllProfiles:
		return "the local hub cannot read them"
	case m.TeamID == "":
		return "its relay did not answer, or its session is not valid"
	}
	return "the relay did not give its node list"
}

// failReason is the fixed reason for the error text of a node that did not answer, "" for
// an error of the node itself.
func failReason(text string) string {
	switch {
	case text == "node is offline":
		return "offline"
	case strings.HasPrefix(text, "the node did not answer in "):
		return "no answer in time"
	case text == "node did not answer":
		return "no answer"
	}
	return ""
}

// nameAndRef is `r1 ("server1")`, or the ref alone.
func nameAndRef(name, ref string) string {
	if name == "" || name == ref {
		return shownRef(ref)
	}
	return shownRef(ref) + " (" + quoted(name) + ")"
}

// denOnNode is `"dev" (4f1c2a9b7d3e) on node r1 ("server1")`. node is the text of the node.
func denOnNode(b *model.Den, node string) string {
	return fmt.Sprintf("%s (%s) on node %s", quoted(b.Name), b.ID, node)
}

// selectEntry applies the FindDen rules to a den list: on each node ref is an id, else
// a name. A node chooses both, so a match on two nodes is an error, also when only one
// of them is an id.
func (c *Client) selectEntry(ctx context.Context, list model.DenList, ref string) (*model.NodeSummary, *model.Den, error) {
	if ref == "" {
		return nil, nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "a den id or name is required"}
	}
	var hits []*model.DenEntry // one for each node
	for i := range list.Dens {
		e := &list.Dens[i]
		if e.Den.ID != ref && e.Den.Name != ref {
			continue
		}
		j := slices.IndexFunc(hits, func(h *model.DenEntry) bool { return h.NodeRef == e.NodeRef })
		switch {
		case j < 0:
			hits = append(hits, e)
		case e.Den.ID == ref:
			hits[j] = e
		}
	}
	switch len(hits) {
	case 1:
		n := EntryNode(*hits[0])
		return &n, &hits[0].Den, nil
	case 0:
		return nil, nil, notFoundIn(ref, list)
	}
	names := make([]string, len(hits))
	byID := true
	for i, h := range hits {
		n := EntryNode(*h)
		names[i] = denOnNode(&h.Den, c.wording().choice(n, c.nodeValue(ctx, &n)))
		byID = byID && selectsOne(list, h.Den.ID)
	}
	choose := "Choose one with " + c.wording().option + " <ref>"
	if byID {
		choose += ", or use the den id"
	}
	return nil, nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: fmt.Sprintf(
		"several nodes have a den %q. %s: %s", ref, choose, strings.Join(names, ", "))}
}

// maxNodeError is the longest error text of a node in a message, in characters.
const maxNodeError = 200

// notFoundIn says that ref is in no list; nodes that did not answer may hide it.
func notFoundIn(ref string, list model.DenList) error {
	answered := func(e model.DenListError) bool { return e.Listed || e.Profile != "" }
	if len(list.Dens) == 0 && len(list.Errors) > 0 && !slices.ContainsFunc(list.Errors, answered) {
		// No node could answer: their errors (for example no runtime) say more than not_found.
		failed := make([]string, len(list.Errors))
		for i, e := range list.Errors {
			failed[i] = "node " + nameAndRef(e.NodeName, e.NodeRef) + ": " + cmp.Or(failReason(e.Error), model.Quoted(e.Error, maxNodeError))
		}
		return &Error{Status: 503, Code: model.ErrUnavailable, Message: strings.Join(failed, "; ")}
	}
	var gone []string
	for _, e := range list.Errors {
		if e.Listed {
			gone = append(gone, "node "+nameAndRef(e.NodeName, e.NodeRef)+": it sent a den that is not valid")
		}
	}
	missing := slices.DeleteFunc(slices.Clone(list.Missing), func(m model.MissingNodes) bool {
		return !slices.ContainsFunc(list.Errors, func(e model.DenListError) bool { return e.NodeRef == m.Ref })
	})
	if s := missingText(list.Errors, missing); s != "" {
		gone = append([]string{s}, gone...)
	}
	msg := fmt.Sprintf("den %q not found", ref)
	if len(gone) > 0 {
		msg += "; the list is not complete: " + strings.Join(gone, "; ")
	}
	return &Error{Status: 404, Code: model.ErrNotFound, Message: msg}
}

// CreateNodes are the nodes that can take a new den now: online, with
// "create" allowed (a local node has no allowed list), the local node first.
func CreateNodes(nodes []model.NodeSummary) []model.NodeSummary {
	var out []model.NodeSummary
	for _, n := range nodes {
		if canCreate(n) {
			out = append(out, n)
		}
	}
	return out
}

func canCreate(n model.NodeSummary) bool { return (n.Online || n.Local) && mayCreate(n) }

// mayCreate reports whether the caller has the right to create dens on n, or the right is not known.
func mayCreate(n model.NodeSummary) bool {
	return n.Allowed == nil || slices.Contains(n.Allowed, model.ActionCreate)
}

// CreateNode picks the node of a create: ref as in ResolveNode, else the only node
// that can create. When it fails, can has the nodes to choose from.
func (c *Client) CreateNode(ctx context.Context, ref string) (n *model.NodeSummary, can []model.NodeSummary, err error) {
	l, err := c.NodeList(ctx)
	if err != nil {
		return nil, nil, err
	}
	return c.CreateNodeIn(ctx, l, ref)
}

// NodeList is Nodes with the profiles and teams that are not in the list, for CreateNodeIn.
func (c *Client) NodeList(ctx context.Context) (model.NodeList, error) {
	l, err := c.nodeList(ctx)
	if err == nil && c.filter != nil {
		l.Nodes = slices.DeleteFunc(l.Nodes, func(n model.NodeSummary) bool { return !c.filter(n) })
	}
	return l, err
}

// CreateNodeIn is CreateNode in the list l.
func (c *Client) CreateNodeIn(ctx context.Context, l model.NodeList, ref string) (n *model.NodeSummary, can []model.NodeSummary, err error) {
	if ref != "" {
		n, err = c.nodeIn(ctx, l, ref, EffectSend)
		return n, nil, err
	}
	hub := len(l.Nodes) == 0 || slices.ContainsFunc(l.Nodes, onHub)
	missing := func() []model.MissingNodes { return c.missingNodes(ctx, l.Missing, hub) }
	if c.filter != nil {
		l.Nodes = slices.DeleteFunc(slices.Clone(l.Nodes), func(n model.NodeSummary) bool { return !c.filter(n) })
	}
	n, err = c.wording().selectCreateNode(l.Nodes, l.Missing != nil, missing)
	return n, CreateNodes(l.Nodes), err
}

// selectCreateNode picks the only node that can create. Several candidates need a ref.
// So does a single one that is not this machine while a node that can create too is
// offline or missing: the den could be meant for that node. checked as in guardNames.
func (w wording) selectCreateNode(nodes []model.NodeSummary, checked bool, missing func() []model.MissingNodes) (*model.NodeSummary, error) {
	can := CreateNodes(nodes)
	switch len(can) {
	case 0:
		return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: "no node can create dens for you: start `knoll serve` with the runner on, connect a node to your team, or ask a team manager for the create permission"}
	case 1:
		if can[0].Local || checked && can[0].Via == "self" {
			return &can[0], nil
		}
		away := func(n model.NodeSummary) bool { return !n.Online && !n.Local && mayCreate(n) }
		gone := missingText(nil, missing())
		if gone == "" && !slices.ContainsFunc(nodes, away) {
			return &can[0], nil
		}
		msg := "give " + w.option + ", because only one node can create dens now and others did not answer: " +
			w.choices(nodes, func(n model.NodeSummary) bool { return canCreate(n) || away(n) })
		if gone != "" {
			msg += "; not in the list: " + gone
		}
		return nil, &Error{Status: 409, Code: model.ErrConflict, Message: msg}
	}
	return nil, &Error{Status: 400, Code: model.ErrBadRequest, Message: "several nodes can create dens, choose one with " + w.option + ": " + w.choices(nodes, canCreate)}
}
