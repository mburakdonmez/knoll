// Package authz decides what a team member may do on nodes, dens and
// secrets. It has no I/O: the relay loads the team settings, the rules, the
// caller and the resource, and asks Decide or Allowed.
//
// Evaluation order for a subject that is not an owner or a manager:
//  1. A den action needs view on the den's node (same rules and
//     defaults, with Resource.NodeID and Resource.NodeTags).
//  2. A matching deny rule refuses the action. An explicit deny also wins
//     over the creator default.
//  3. A matching allow rule allows the action.
//  4. Defaults: the creator of a den gets every den action on it
//     except expose.public; a
//     member gets TeamSettings.MemberNodeActions on nodes,
//     TeamSettings.MemberDenActions on dens of others and
//     TeamSettings.MemberSecretActions on secrets; a viewer gets view only
//     (so nothing on secrets).
//  5. forward only: else the answer for use (use implies forward).
//
// Owners and managers are allowed every valid action. Rules do not affect
// them.
package authz

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Resource kinds.
const (
	KindNode   = "node"
	KindDen    = "den"
	KindSecret = "secret"
)

// Rule effects.
const (
	EffectAllow = "allow"
	EffectDeny  = "deny"
)

var (
	nodeActions = []string{model.ActionCreate, model.ActionManage, model.ActionUpgrade, model.ActionView}
	denActions  = []string{model.ActionConnect, model.ActionDelete, model.ActionExposeLink, model.ActionExposePort, model.ActionExposePublic,
		model.ActionExposeTeam, model.ActionForward, model.ActionManage, model.ActionUse, model.ActionView}
	secretActions = []string{model.ActionDelete, model.ActionList, model.ActionManage, model.ActionRead, model.ActionUse, model.ActionWrite}
	tagRE         = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
	secretNameRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

// Subject is the caller.
type Subject struct {
	UserID string
	Role   model.Role
	Groups []string
}

// Resource is the node, den or secret the action is on.
type Resource struct {
	Kind       string // "node" | "den" | "secret"
	NodeID     string
	DenID      string
	NodeTags   []string
	DenTags    []string
	CreatorID  string
	SecretName string
	SecretTags []string
}

// Input is one permission question.
type Input struct {
	Settings model.TeamSettings
	Rules    []model.Rule
	Subject  Subject
	Resource Resource
	Action   string
}

// DefaultSettings are the member defaults of a new team.
func DefaultSettings() model.TeamSettings {
	return model.TeamSettings{
		MemberNodeActions:   []string{model.ActionView, model.ActionCreate},
		MemberDenActions:    []string{model.ActionView},
		MemberSecretActions: []string{model.ActionList, model.ActionUse},
	}
}

// ActionsFor returns the sorted actions that are valid for a resource kind,
// or nil for an unknown kind.
func ActionsFor(kind string) []string {
	switch kind {
	case KindNode:
		return slices.Clone(nodeActions)
	case KindDen:
		return slices.Clone(denActions)
	case KindSecret:
		return slices.Clone(secretActions)
	}
	return nil
}

// Decide reports whether the subject may do in.Action on in.Resource.
func Decide(in Input) bool {
	if !slices.Contains(ActionsFor(in.Resource.Kind), in.Action) {
		return false
	}
	switch in.Subject.Role {
	case model.RoleOwner, model.RoleManager:
		return true
	case model.RoleMember, model.RoleViewer:
	default:
		return false
	}
	if in.Resource.Kind == KindDen {
		node := in
		node.Resource = Resource{Kind: KindNode, NodeID: in.Resource.NodeID, NodeTags: in.Resource.NodeTags}
		node.Action = model.ActionView
		if !decide(node) {
			return false
		}
	}
	if in.Action == model.ActionForward {
		return decideForward(in)
	}
	return decide(in)
}

// decideForward: a rule on forward wins, else the answer for use.
func decideForward(in Input) bool {
	allowed := false
	for _, r := range in.Rules {
		if !slices.Contains(r.Actions, in.Action) || !subjectMatches(r.Subject, in.Subject) || !resourceMatches(r.Resource, in.Resource) {
			continue
		}
		switch r.Effect {
		case EffectDeny:
			return false
		case EffectAllow:
			allowed = true
		}
	}
	if allowed {
		return true
	}
	use := in
	use.Action = model.ActionUse
	return decide(use)
}

// decide applies rules and defaults for a member or viewer, without the node
// view prerequisite.
func decide(in Input) bool {
	allowed := false
	for _, r := range in.Rules {
		if !slices.Contains(r.Actions, in.Action) || !subjectMatches(r.Subject, in.Subject) || !resourceMatches(r.Resource, in.Resource) {
			continue
		}
		switch r.Effect {
		case EffectDeny:
			return false
		case EffectAllow:
			allowed = true
		}
	}
	if allowed {
		return true
	}
	return byDefault(in)
}

func byDefault(in Input) bool {
	res := in.Resource
	if res.Kind == KindDen && res.CreatorID != "" && res.CreatorID == in.Subject.UserID &&
		in.Action != model.ActionExposePublic && in.Action != model.ActionExposePort {
		return true
	}
	// D3: whoever may view a den may connect to it, unless a rule denies connect.
	if res.Kind == KindDen && in.Action == model.ActionConnect {
		view := in
		view.Action = model.ActionView
		return decide(view)
	}
	if in.Subject.Role == model.RoleViewer {
		return in.Action == model.ActionView
	}
	// Nil lists (settings never saved) mean the defaults; an empty, non-nil
	// list means no default actions.
	def := DefaultSettings()
	actions := in.Settings.MemberNodeActions
	if actions == nil {
		actions = def.MemberNodeActions
	}
	switch res.Kind {
	case KindDen:
		actions = in.Settings.MemberDenActions
		if actions == nil {
			actions = def.MemberDenActions
		}
	case KindSecret:
		actions = in.Settings.MemberSecretActions
		if actions == nil {
			actions = def.MemberSecretActions
		}
	}
	return slices.Contains(actions, in.Action)
}

// Allowed returns the sorted actions valid for in.Resource.Kind that Decide
// allows. in.Action is ignored.
func Allowed(in Input) []string {
	out := []string{}
	for _, a := range ActionsFor(in.Resource.Kind) {
		in.Action = a
		if Decide(in) {
			out = append(out, a)
		}
	}
	return out
}

func subjectMatches(rule string, s Subject) bool {
	if rule == "everyone" {
		return true
	}
	kind, val, ok := strings.Cut(rule, ":")
	if !ok || val == "" {
		return false
	}
	switch kind {
	case "user":
		return s.UserID != "" && val == s.UserID
	case "group":
		return slices.Contains(s.Groups, val)
	case "role":
		return model.Role(val) == s.Role
	}
	return false
}

func resourceMatches(rule string, res Resource) bool {
	kind, val, ok := strings.Cut(rule, ":")
	if !ok || val == "" {
		return false
	}
	switch res.Kind {
	case KindNode:
		switch kind {
		case "nodes":
			return val == "*"
		case "node":
			return res.NodeID != "" && val == res.NodeID
		case "node-tag":
			return slices.Contains(res.NodeTags, val)
		}
	case KindDen:
		switch kind {
		case "dens":
			return val == "*"
		case "den":
			return res.NodeID != "" && res.DenID != "" && val == res.NodeID+"/"+res.DenID
		case "den-tag":
			return slices.Contains(res.DenTags, val)
		}
	case KindSecret:
		switch kind {
		case "secret":
			return val == "*" || res.SecretName != "" && val == res.SecretName
		case "secret-tag":
			return slices.Contains(res.SecretTags, val)
		}
	}
	return false
}

// ValidSecretName reports whether n is a valid secret name.
func ValidSecretName(n string) bool { return secretNameRE.MatchString(n) }

// ValidTag reports whether t is a valid node or den tag.
func ValidTag(t string) bool { return tagRE.MatchString(t) }

// ResourceKind returns the kind ("node", "den" or "secret") a rule
// resource applies to, or an error when the resource is malformed.
func ResourceKind(resource string) (string, error) {
	kind, val, ok := strings.Cut(resource, ":")
	if !ok || val == "" {
		return "", fmt.Errorf("resource %q: want node:<id>, den:<node>/<den>, node-tag:<tag>, den-tag:<tag>, nodes:*, dens:*, secret:<name>, secret:* or secret-tag:<tag>", resource)
	}
	switch kind {
	case "nodes", "dens":
		if val != "*" {
			return "", fmt.Errorf("resource %q: only %s:* is valid", resource, kind)
		}
		return strings.TrimSuffix(kind, "s"), nil
	case "node":
		if strings.ContainsAny(val, "/ ") {
			return "", fmt.Errorf("resource %q: bad node id", resource)
		}
		return KindNode, nil
	case "den":
		n, b, ok := strings.Cut(val, "/")
		if !ok || n == "" || b == "" || strings.ContainsAny(b, "/ ") || strings.Contains(n, " ") {
			return "", fmt.Errorf("resource %q: want den:<node id>/<den id>", resource)
		}
		return KindDen, nil
	case "node-tag", "den-tag", "secret-tag":
		if !ValidTag(val) {
			return "", fmt.Errorf("resource %q: tags are 1 to 32 characters of a-z, 0-9 and -", resource)
		}
		return strings.TrimSuffix(kind, "-tag"), nil
	case "secret":
		if val != "*" && !ValidSecretName(val) {
			return "", fmt.Errorf("resource %q: secret names are 1 to 64 characters of A-Z, a-z, 0-9, _, . and -", resource)
		}
		return KindSecret, nil
	}
	return "", fmt.Errorf("resource %q: unknown resource kind %q", resource, kind)
}

// ValidateRule checks the subject, resource, actions and effect of a rule.
func ValidateRule(r model.RuleRequest) error {
	if err := validateSubject(r.Subject); err != nil {
		return err
	}
	kind, err := ResourceKind(r.Resource)
	if err != nil {
		return err
	}
	if r.Effect != EffectAllow && r.Effect != EffectDeny {
		return fmt.Errorf("effect %q: want allow or deny", r.Effect)
	}
	if len(r.Actions) == 0 {
		return errors.New("actions: at least one action is required")
	}
	valid := ActionsFor(kind)
	for i, a := range r.Actions {
		if !slices.Contains(valid, a) {
			return fmt.Errorf("action %q is not valid on a %s (valid: %s)", a, kind, strings.Join(valid, ", "))
		}
		if slices.Contains(r.Actions[:i], a) {
			return fmt.Errorf("action %q is given more than once", a)
		}
	}
	return nil
}

func validateSubject(s string) error {
	if s == "everyone" {
		return nil
	}
	kind, val, ok := strings.Cut(s, ":")
	if !ok || val == "" {
		return fmt.Errorf("subject %q: want user:<id>, group:<id>, role:<role> or everyone", s)
	}
	switch kind {
	case "user", "group":
		if strings.ContainsAny(val, " /:") {
			return fmt.Errorf("subject %q: bad %s id", s, kind)
		}
		return nil
	case "role":
		switch model.Role(val) {
		case model.RoleOwner, model.RoleManager, model.RoleMember, model.RoleViewer:
			return nil
		}
		return fmt.Errorf("subject %q: role must be owner, manager, member or viewer", s)
	}
	return fmt.Errorf("subject %q: unknown subject kind %q", s, kind)
}
