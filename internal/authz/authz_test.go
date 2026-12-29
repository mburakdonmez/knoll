package authz

import (
	"slices"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	me    = "u-me"
	other = "u-other"
)

func node() Resource {
	return Resource{Kind: KindNode, NodeID: "n1", NodeTags: []string{"gpu"}}
}

func denOf(creator string) Resource {
	return Resource{Kind: KindDen, NodeID: "n1", NodeTags: []string{"gpu"}, DenID: "b1", DenTags: []string{"ci"}, CreatorID: creator}
}

// creatorActions are the default actions of a den's creator: all but expose.public and expose.port.
func creatorActions() []string {
	return slices.DeleteFunc(slices.Clone(denActions), func(a string) bool {
		return a == model.ActionExposePublic || a == model.ActionExposePort
	})
}

func rule(subject, resource, effect string, actions ...string) model.Rule {
	return model.Rule{Subject: subject, Resource: resource, Effect: effect, Actions: actions}
}

func TestDefaults(t *testing.T) {
	all := map[string][]string{KindNode: nodeActions, KindDen: denActions}
	creator := creatorActions()
	tests := []struct {
		role model.Role
		res  Resource
		want []string
	}{
		{model.RoleOwner, node(), all[KindNode]},
		{model.RoleOwner, denOf(other), all[KindDen]},
		{model.RoleManager, node(), all[KindNode]},
		{model.RoleManager, denOf(other), all[KindDen]},
		{model.RoleMember, node(), []string{"create", "view"}},
		{model.RoleMember, denOf(other), []string{"connect", "view"}},
		{model.RoleMember, denOf(""), []string{"connect", "view"}},
		{model.RoleMember, denOf(me), creator},
		{model.RoleViewer, node(), []string{"view"}},
		{model.RoleViewer, denOf(other), []string{"connect", "view"}},
		{model.RoleViewer, denOf(me), creator},
		{"stranger", node(), []string{}},
		{"", denOf(me), []string{}},
	}
	for _, tt := range tests {
		in := Input{Settings: DefaultSettings(), Subject: Subject{UserID: me, Role: tt.role}, Resource: tt.res}
		got := Allowed(in)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s on %s (creator %q): Allowed = %v, want %v", tt.role, tt.res.Kind, tt.res.CreatorID, got, tt.want)
		}
		for _, a := range all[tt.res.Kind] {
			in.Action = a
			if Decide(in) != slices.Contains(tt.want, a) {
				t.Errorf("%s %s on %s: Decide disagrees with Allowed", tt.role, a, tt.res.Kind)
			}
		}
	}
}

func TestInvalidActionOrKind(t *testing.T) {
	owner := Subject{UserID: me, Role: model.RoleOwner}
	for _, in := range []Input{
		{Subject: owner, Resource: node(), Action: model.ActionUse},
		{Subject: owner, Resource: node(), Action: model.ActionDelete},
		{Subject: owner, Resource: denOf(me), Action: model.ActionCreate},
		{Subject: owner, Resource: Resource{Kind: "team"}, Action: model.ActionView},
		{Subject: owner, Resource: node(), Action: ""},
	} {
		if Decide(in) {
			t.Errorf("Decide(%s on %s) = true, want false", in.Action, in.Resource.Kind)
		}
	}
	if got := Allowed(Input{Subject: owner, Resource: Resource{Kind: "x"}}); len(got) != 0 {
		t.Errorf("Allowed on unknown kind = %v", got)
	}
}

func TestTeamSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings model.TeamSettings
		res      Resource
		want     []string
	}{
		{"zero settings use defaults (node)", model.TeamSettings{}, node(), []string{"create", "view"}},
		{"zero settings use defaults (den)", model.TeamSettings{}, denOf(other), []string{"connect", "view"}},
		{"empty node list", model.TeamSettings{MemberNodeActions: []string{}}, node(), []string{}},
		{"node view only", model.TeamSettings{MemberNodeActions: []string{"view"}}, node(), []string{"view"}},
		{"node manage", model.TeamSettings{MemberNodeActions: []string{"view", "create", "manage"}}, node(), []string{"create", "manage", "view"}},
		{"den use", model.TeamSettings{MemberDenActions: []string{"view", "use"}}, denOf(other), []string{"connect", "forward", "use", "view"}},
		{"no node view blocks dens", model.TeamSettings{MemberNodeActions: []string{"create"}, MemberDenActions: []string{"view", "use"}}, denOf(other), []string{}},
		{"no node view blocks own dens", model.TeamSettings{MemberNodeActions: []string{}}, denOf(me), []string{}},
		{"empty den list keeps own", model.TeamSettings{MemberDenActions: []string{}}, denOf(me), creatorActions()},
	}
	for _, tt := range tests {
		got := Allowed(Input{Settings: tt.settings, Subject: Subject{UserID: me, Role: model.RoleMember}, Resource: tt.res})
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRules(t *testing.T) {
	member := Subject{UserID: me, Role: model.RoleMember, Groups: []string{"g-ops", "g-qa"}}
	viewer := Subject{UserID: me, Role: model.RoleViewer}
	tests := []struct {
		name  string
		sub   Subject
		rules []model.Rule
		res   Resource
		want  []string
	}{
		{"user allow on node", member, []model.Rule{rule("user:"+me, "node:n1", "allow", "manage")}, node(), []string{"create", "manage", "view"}},
		{"other user rule ignored", member, []model.Rule{rule("user:"+other, "node:n1", "allow", "manage")}, node(), []string{"create", "view"}},
		{"other node ignored", member, []model.Rule{rule("everyone", "node:n2", "deny", "view")}, node(), []string{"create", "view"}},
		{"group allow", member, []model.Rule{rule("group:g-qa", "dens:*", "allow", "use")}, denOf(other), []string{"connect", "forward", "use", "view"}},
		{"other group ignored", member, []model.Rule{rule("group:g-dev", "dens:*", "allow", "use")}, denOf(other), []string{"connect", "view"}},
		{"role allow", viewer, []model.Rule{rule("role:viewer", "nodes:*", "allow", "create")}, node(), []string{"create", "view"}},
		{"other role ignored", viewer, []model.Rule{rule("role:member", "nodes:*", "allow", "create")}, node(), []string{"view"}},
		{"everyone deny", member, []model.Rule{rule("everyone", "nodes:*", "deny", "create")}, node(), []string{"view"}},
		{"node tag", member, []model.Rule{rule("everyone", "node-tag:gpu", "deny", "create")}, node(), []string{"view"}},
		{"node tag miss", member, []model.Rule{rule("everyone", "node-tag:cpu", "deny", "create")}, node(), []string{"create", "view"}},
		{"den tag", member, []model.Rule{rule("everyone", "den-tag:ci", "allow", "delete")}, denOf(other), []string{"connect", "delete", "view"}},
		{"den tag miss", member, []model.Rule{rule("everyone", "den-tag:gpu", "allow", "delete")}, denOf(other), []string{"connect", "view"}},
		{"node-tag does not match dens", member, []model.Rule{rule("everyone", "node-tag:gpu", "allow", "use")}, denOf(other), []string{"connect", "view"}},
		{"den-tag does not match nodes", member, []model.Rule{rule("everyone", "den-tag:gpu", "deny", "view")}, node(), []string{"create", "view"}},
		{"exact den", member, []model.Rule{rule("user:"+me, "den:n1/b1", "allow", "use")}, denOf(other), []string{"connect", "forward", "use", "view"}},
		{"den on other node", member, []model.Rule{rule("user:"+me, "den:n2/b1", "allow", "use")}, denOf(other), []string{"connect", "view"}},
		{"deny beats allow", member, []model.Rule{
			rule("group:g-ops", "dens:*", "allow", "use", "delete"),
			rule("user:"+me, "den-tag:ci", "deny", "use"),
		}, denOf(other), []string{"connect", "delete", "view"}},
		{"deny beats allow in any order", member, []model.Rule{
			rule("user:"+me, "den-tag:ci", "deny", "use"),
			rule("group:g-ops", "dens:*", "allow", "use"),
		}, denOf(other), []string{"connect", "view"}},
		{"deny beats default", member, []model.Rule{rule("everyone", "dens:*", "deny", "view")}, denOf(other), []string{}},
		{"explicit deny beats creator", member, []model.Rule{rule("everyone", "den-tag:ci", "deny", "delete")}, denOf(me), []string{"connect", "expose.link", "expose.team", "forward", "manage", "use", "view"}},
		{"node view deny blocks dens", member, []model.Rule{rule("everyone", "node-tag:gpu", "deny", "view")}, denOf(me), []string{}},
		{"node view allow enables viewer dens", Subject{UserID: me, Role: model.RoleViewer}, []model.Rule{
			rule("role:viewer", "dens:*", "allow", "use"),
		}, denOf(other), []string{"connect", "forward", "use", "view"}},
		{"viewer node view rule needed after deny", viewer, []model.Rule{
			rule("everyone", "nodes:*", "deny", "view"),
			rule("role:viewer", "dens:*", "allow", "use", "view"),
		}, denOf(other), []string{}},
		{"owner ignores deny", Subject{UserID: me, Role: model.RoleOwner}, []model.Rule{rule("everyone", "nodes:*", "deny", "view", "create", "manage")}, node(), nodeActions},
		{"manager ignores deny", Subject{UserID: me, Role: model.RoleManager}, []model.Rule{rule("everyone", "nodes:*", "deny", "view")}, denOf(other), denActions},
		{"malformed rules never match", member, []model.Rule{
			rule("user:", "nodes:*", "deny", "view"),
			rule("everyone", "nodes:", "deny", "view"),
			rule("everyone", "nodes:x", "deny", "view"),
			rule("nobody", "nodes:*", "deny", "view"),
			rule("everyone", "nodes:*", "maybe", "manage"),
		}, node(), []string{"create", "view"}},
		{"group rule does not match empty group", Subject{UserID: me, Role: model.RoleMember}, []model.Rule{rule("group:", "nodes:*", "deny", "view")}, node(), []string{"create", "view"}},
	}
	for _, tt := range tests {
		got := Allowed(Input{Settings: DefaultSettings(), Rules: tt.rules, Subject: tt.sub, Resource: tt.res})
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestValidateRule(t *testing.T) {
	ok := []model.RuleRequest{
		{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view", "create", "manage"}, Effect: "allow"},
		{Subject: "user:u1", Resource: "node:n1", Actions: []string{"view"}, Effect: "deny"},
		{Subject: "group:g1", Resource: "dens:*", Actions: []string{"view", "use", "delete", "manage"}, Effect: "allow"},
		{Subject: "role:owner", Resource: "den:n1/abcdef012345", Actions: []string{"use"}, Effect: "allow"},
		{Subject: "role:manager", Resource: "node-tag:gpu-1", Actions: []string{"create"}, Effect: "allow"},
		{Subject: "role:member", Resource: "den-tag:ci", Actions: []string{"delete"}, Effect: "deny"},
		{Subject: "role:viewer", Resource: "den-tag:" + strings.Repeat("a", 32), Actions: []string{"view"}, Effect: "allow"},
	}
	for _, r := range ok {
		if err := ValidateRule(r); err != nil {
			t.Errorf("ValidateRule(%+v) = %v, want nil", r, err)
		}
	}
	bad := []struct {
		r    model.RuleRequest
		want string
	}{
		{model.RuleRequest{Subject: "", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"}, "subject"},
		{model.RuleRequest{Subject: "user:", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"}, "subject"},
		{model.RuleRequest{Subject: "role:admin", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"}, "role"},
		{model.RuleRequest{Subject: "team:t1", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"}, "subject"},
		{model.RuleRequest{Subject: "Everyone", Resource: "nodes:*", Actions: []string{"view"}, Effect: "allow"}, "subject"},
		{model.RuleRequest{Subject: "everyone", Resource: "", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:n1", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "dens:", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "node:", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "den:b1", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "den:n1/", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "den:/b1", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "node-tag:GPU", Actions: []string{"view"}, Effect: "allow"}, "tag"},
		{model.RuleRequest{Subject: "everyone", Resource: "den-tag:" + strings.Repeat("a", 33), Actions: []string{"view"}, Effect: "allow"}, "tag"},
		{model.RuleRequest{Subject: "everyone", Resource: "den-tag:a_b", Actions: []string{"view"}, Effect: "allow"}, "tag"},
		{model.RuleRequest{Subject: "everyone", Resource: "team:*", Actions: []string{"view"}, Effect: "allow"}, "resource"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view"}, Effect: ""}, "effect"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view"}, Effect: "Allow"}, "effect"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: nil, Effect: "allow"}, "action"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: []string{"use"}, Effect: "allow"}, "not valid on a node"},
		{model.RuleRequest{Subject: "everyone", Resource: "node-tag:x", Actions: []string{"delete"}, Effect: "allow"}, "not valid on a node"},
		{model.RuleRequest{Subject: "everyone", Resource: "dens:*", Actions: []string{"create"}, Effect: "allow"}, "not valid on a den"},
		{model.RuleRequest{Subject: "everyone", Resource: "den-tag:x", Actions: []string{"view", "bogus"}, Effect: "allow"}, "not valid"},
		{model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Actions: []string{"view", "view"}, Effect: "allow"}, "more than once"},
	}
	for _, tt := range bad {
		err := ValidateRule(tt.r)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ValidateRule(%+v) = %v, want error containing %q", tt.r, err, tt.want)
		}
	}
}

func TestRouteFor(t *testing.T) {
	nodeR := func(a string) Route { return Route{Kind: KindNode, Action: a} }
	denR := func(a string) Route { return Route{Kind: KindDen, DenID: "abc123def456", Action: a} }
	vnc := denR("use")
	vnc.ViewOnlyVNC = true
	list := nodeR("view")
	list.FilterList = true
	manage := nodeR("manage")
	portHTTP := denR("use")
	portHTTP.PortHTTP = true
	const b = "/api/v1/dens/abc123def456"
	tests := []struct {
		method, path string
		want         Route
	}{
		{"GET", "/api/v1/node", nodeR("view")},
		{"GET", "/api/v1/node/", nodeR("view")},
		{"GET", "api/v1/node", nodeR("view")},
		{"GET", "/api/v1/engines", nodeR("view")},
		{"GET", "/api/v1/engines/", nodeR("view")},
		{"POST", "/api/v1/engines/docker", manage},
		{"POST", "/api/v1/engines/builtin/", manage},
		{"GET", "/api/v1/images?engine=builtin", nodeR("view")},
		{"POST", "/api/v1/images/desktop", manage},
		{"POST", "/api/v1/prepare", manage},
		{"GET", "/api/v1/jobs", nodeR("view")},
		{"GET", "/api/v1/jobs/", nodeR("view")},
		{"DELETE", "/api/v1/jobs/job_0123456789ab", manage},
		{"POST", "/api/v1/jobs/job_0123456789ab/retry", manage},
		{"GET", "/api/v1/metrics/current", Route{Kind: KindNode, Action: "view", FilterMetrics: true}},
		{"GET", "/api/v1/metrics/current?x=1", Route{Kind: KindNode, Action: "view", FilterMetrics: true}},
		{"GET", "/api/v1/metrics/node?from=1&to=2", nodeR("view")},
		{"GET", "/api/v1/metrics/dens/abc123def456?step=10", denR("view")},
		{"GET", "/api/v1/metrics/dens/abc123def456/processes?limit=5", denR("use")},
		{"GET", "/api/v1/metrics/dens/", manage},
		{"GET", "/api/v1/metrics/dens/abc123def456/other", manage},
		{"GET", "/api/v1/metrics", manage},
		{"POST", "/api/v1/metrics/current", manage},
		{"DELETE", "/api/v1/metrics/dens/abc123def456", manage},
		{"GET", "/api/v1/links", nodeR("view")},
		{"POST", "/api/v1/links", Route{Kind: KindNode, Action: "view", LinkOwner: true}},
		{"DELETE", "/api/v1/links/abc", Route{Kind: KindNode, Action: "view", LinkOwner: true}},
		{"DELETE", "/api/v1/links", manage},
		{"PUT", "/api/v1/links/abc", manage},
		{"GET", "/api/v1/links/abc/x", manage},
		{"POST", "/api/v1/upgrade", nodeR("upgrade")},
		{"POST", "/api/v1/upgrade/", nodeR("upgrade")},
		{"PUT", "/api/v1/upgrade/files/SHA256SUMS", nodeR("upgrade")},
		{"PUT", "/api/v1/upgrade/files/", manage},
		{"POST", "/api/v1/upgrade/files/SHA256SUMS", manage},
		{"PUT", "/api/v1/upgrade/token", manage},
		{"POST", "/api/v1/root-helper/setup", nodeR("upgrade")},
		{"GET", "/api/v1/root-helper/setup", manage},
		{"POST", "/api/v1/root-helper/run", manage},
		{"GET", "/api/v1/dens", list},
		{"GET", "/api/v1/dens/", list},
		{"POST", "/api/v1/dens", nodeR("create")},
		{"POST", "/api/v1/dens/", nodeR("create")},
		{"GET", b, denR("view")},
		{"GET", b + "/", denR("view")},
		{"DELETE", b, denR("delete")},
		{"DELETE", b + "/", denR("delete")},
		{"POST", b + "/start", denR("use")},
		{"POST", b + "/stop", denR("use")},
		{"POST", b + "/restart", denR("use")},
		{"PATCH", b, denR("manage")},
		{"POST", b + "/exec", denR("use")},
		{"GET", b + "/files?path=/etc/hosts", denR("use")},
		{"PUT", b + "/files?path=/tmp/x", denR("use")},
		{"GET", b + "/files?path=/etc/shadow&as=root", denR("manage")},
		{"PUT", b + "/files?as=root&path=/etc/x", denR("manage")},
		{"GET", b + "/files?path=/x&a%73=root", denR("manage")},
		{"GET", b + "/files?path=/x;as=root", denR("manage")},
		{"GET", b + "/files?path=/x&as=knoll", denR("manage")},
		{"GET", b + "/fs/list?path=/home/knoll&hidden=1", denR("use")},
		{"GET", b + "/fs/list?path=/root&as=root", denR("manage")},
		{"GET", b + "/fs/stat?path=/x", denR("use")},
		{"GET", b + "/fs/du?path=/x", denR("use")},
		{"GET", b + "/fs/archive?path=/x&format=zip", denR("use")},
		{"PUT", b + "/fs/archive?path=/x", denR("use")},
		{"POST", b + "/fs/mkdir", denR("use")},
		{"POST", b + "/fs/move", denR("use")},
		{"POST", b + "/fs/copy?as=root", denR("manage")},
		{"POST", b + "/fs/delete", denR("use")},
		{"POST", b + "/fs/chmod", denR("use")},
		{"GET", b + "/terminal?as=root", denR("use")},
		{"GET", b + "/fs/mkdir", manage},
		{"POST", b + "/fs/list", manage},
		{"GET", b + "/fs/unknown", manage},
		{"GET", b + "/fs/list/extra", manage},
		{"GET", b + "/screenshot", denR("view")},
		{"POST", b + "/input", denR("use")},
		{"GET", b + "/terminal?cols=80&rows=24", denR("use")},
		{"GET", b + "/vnc", vnc},
		{"GET", b + "/vnc/", vnc},
		{"GET", b + "/audio/speaker?codec=opus", denR("view")},
		{"GET", b + "/audio/microphone?codec=opus", denR("use")},
		{"GET", b + "/logs?tail=200", denR("view")},
		{"GET", b + "/logs/", denR("view")},
		{"GET", b + "/ports", denR("view")},
		{"GET", b + "/listening", denR("view")},
		{"PUT", b + "/ports/8000", denR("forward")},
		{"DELETE", b + "/ports/8000", denR("forward")},
		{"GET", b + "/ports/8000/tunnel", denR("forward")},
		{"GET", b + "/ports/53/udp", denR("forward")},
		{"GET", b + "/ports/8000/http", portHTTP},
		{"POST", b + "/ports/8000/http/api/x?y=1", portHTTP},
		{"DELETE", b + "/ports/8000/http/a/b/c", portHTTP},
		{"POST", b + "/screenshot", denR("use")},
		{"GET", b + "/recordings", denR("use")},
		{"POST", b + "/recordings", denR("use")},
		{"GET", b + "/recordings/rec_0123456789ab", denR("use")},
		{"DELETE", b + "/recordings/rec_0123456789ab", denR("use")},
		{"POST", b + "/recordings/rec_0123456789ab/stop", denR("use")},
		{"GET", b + "/recordings/rec_0123456789ab/file?part=2", denR("use")},
		{"GET", b + "/record/stream?fps=15", denR("use")},
		{"POST", b + "/record/stream/rec_0123456789ab/stop", denR("use")},
		{"GET", b + "/record/folders?path=/x", denR("use")},
		{"POST", b + "/record/folders", denR("use")},
		{"GET", "/api/v1/record/folders", nodeR("view")},
		{"PUT", "/api/v1/record/folders", manage},
		// Unknown methods, paths and shapes need manage on the node.
		{"PUT", "/api/v1/node", manage},
		{"POST", "/api/v1/engines", manage},
		{"GET", "/api/v1/engines/docker", manage},
		{"POST", "/api/v1/images", manage},
		{"GET", "/api/v1/images/desktop", manage},
		{"GET", "/api/v1/prepare", manage},
		{"DELETE", "/api/v1/prepare", manage},
		{"GET", "/api/v1/prepare/x", manage},
		{"GET", "/api/v1/jobs/job_0123456789ab", manage},
		{"POST", "/api/v1/jobs", manage},
		{"GET", "/api/v1/upgrade", manage},
		{"POST", "/api/v1/upgrade/now", manage},
		{"DELETE", "/api/v1/dens", manage},
		{"POST", b, manage},
		{"GET", b + "/start", manage},
		{"PUT", b + "/screenshot", manage},
		{"POST", b + "/recordings/rec_0123456789ab", manage},
		{"GET", b + "/recordings/rec_0123456789ab/stop", manage},
		{"POST", b + "/recordings//stop", manage},
		{"POST", b + "/record/stream", manage},
		{"GET", b + "/record/stream/x/stop", manage},
		{"POST", b + "/record/stream//stop", manage},
		{"GET", b + "/record/other", manage},
		{"POST", "/api/v1/record/folders", manage},
		{"GET", "/api/v1/record", manage},
		{"DELETE", b + "/files", manage},
		{"POST", b + "/vnc", manage},
		{"POST", b + "/audio/speaker", manage},
		{"GET", b + "/audio", manage},
		{"POST", b + "/audio/microphone", manage},
		{"GET", b + "/audio/microphone/x", manage},
		{"GET", b + "/audio/speaker/x", manage},
		{"GET", b + "/files/extra", manage},
		{"GET", b + "/unknown", manage},
		{"GET", "/api/v1/dens//logs", manage},
		{"GET", "/api/v1/settings", manage},
		{"GET", "/api/v1", manage},
		{"GET", "/", manage},
		{"GET", "", manage},
		{"GET", "/healthz", manage},
		{"GET", "/api/v2/node", manage},
		{"POST", b + "/ports", manage},
		{"GET", b + "/ports/8000", manage},
		{"POST", b + "/ports/8000/tunnel", manage},
		{"POST", b + "/ports/53/udp", manage},
		{"GET", b + "/ports/8000/other", manage},
		{"PUT", b + "/ports//tunnel", manage},
		{"POST", b + "/listening", manage},
		{"GET", b + "/activity", denR("view")},
		{"GET", b + "/activity?limit=10&before=5", denR("view")},
		{"GET", b + "/activity?detailed=1", denR("manage")},
		{"GET", b + "/activity?detailed=0", denR("manage")},
		{"GET", b + "/activity?detailed", denR("manage")},
		{"GET", b + "/activity?%zz", denR("manage")},
		{"GET", b + "/activity/status", denR("view")},
		{"GET", b + "/activity/verify", denR("view")},
		{"GET", b + "/activity/export?format=csv", denR("view")},
		{"GET", b + "/activity/export?format=jsonl&detailed=1", denR("manage")},
		{"PUT", b + "/activity/settings", denR("manage")},
		{"POST", b + "/activity/delete", denR("manage")},
		{"POST", b + "/activity/events", denR("use")},
		{"GET", b + "/activity/events", manage},
		{"DELETE", b + "/activity", manage},
		{"GET", b + "/activity/status/x", manage},
		{"GET", "/api/v1/activity/defaults", nodeR("view")},
		{"PUT", "/api/v1/activity/defaults", nodeR("manage")},
		{"POST", "/api/v1/activity/defaults", manage},
		{"GET", "/api/v1/activity", manage},
	}
	for _, tt := range tests {
		if got := RouteFor(tt.method, tt.path); got != tt.want {
			t.Errorf("RouteFor(%s %s) = %+v, want %+v", tt.method, tt.path, got, tt.want)
		}
	}
}

func TestRouteForClone(t *testing.T) {
	const id = "abc123def456"
	denR := func(r Route) Route { r.Kind, r.DenID = KindDen, id; return r }
	manage := Route{Kind: KindNode, Action: model.ActionManage}
	tests := []struct {
		method, path string
		want         Route
	}{
		{"POST", "/api/v1/dens/" + id + "/clone", denR(Route{Action: model.ActionUse, CloneGrant: true})},
		{"POST", "/api/v1/dens/" + id + "/clone/", denR(Route{Action: model.ActionUse, CloneGrant: true})},
		{"GET", "/api/v1/dens/" + id + "/clone", manage},
		{"GET", "/api/v1/dens/" + id + "/clone/source", denR(Route{Action: model.ActionView})},
		{"POST", "/api/v1/dens/" + id + "/clone/source", manage},
		{"POST", "/api/v1/clones/check", Route{Kind: KindNode, Action: model.ActionCreate}},
		{"GET", "/api/v1/clones/check", manage},
		// The node also wants the clone grant for these: never less than manage through a user.
		{"POST", "/api/v1/clones", manage},
		{"PUT", "/api/v1/clones/" + id + "/sections/home", manage},
		{"POST", "/api/v1/clones/" + id + "/finish", manage},
		{"GET", "/api/v1/clones/" + id, manage},
		{"DELETE", "/api/v1/clones/" + id, manage},
		// The archive holds root's files too; an import is a create that the relay counts.
		{"GET", "/api/v1/dens/" + id + "/export", denR(Route{Action: model.ActionManage})},
		{"POST", "/api/v1/dens/" + id + "/export", manage},
		{"POST", "/api/v1/imports", Route{Kind: KindNode, Action: model.ActionCreate, Import: true}},
		{"GET", "/api/v1/imports", manage},
	}
	for _, tt := range tests {
		if got := RouteFor(tt.method, tt.path); got != tt.want {
			t.Errorf("RouteFor(%s %s) = %+v, want %+v", tt.method, tt.path, got, tt.want)
		}
	}
}

func TestForwardAction(t *testing.T) {
	tests := []struct {
		name    string
		role    model.Role
		creator string
		rules   []model.Rule
		want    bool
	}{
		{"use only", model.RoleMember, other, []model.Rule{rule("user:"+me, "dens:*", EffectAllow, "use")}, true},
		{"deny forward, allow use", model.RoleMember, other, []model.Rule{
			rule("user:"+me, "dens:*", EffectAllow, "use"), rule("user:"+me, "dens:*", EffectDeny, "forward")}, false},
		{"allow forward only", model.RoleMember, other, []model.Rule{rule("user:"+me, "dens:*", EffectAllow, "forward")}, true},
		{"no rule", model.RoleMember, other, nil, false},
		{"viewer", model.RoleViewer, other, nil, false},
		{"creator", model.RoleMember, me, nil, true},
		{"creator, deny forward", model.RoleMember, me, []model.Rule{rule("user:"+me, "dens:*", EffectDeny, "forward")}, false},
	}
	for _, tt := range tests {
		in := Input{Settings: DefaultSettings(), Rules: tt.rules, Subject: Subject{UserID: me, Role: tt.role},
			Resource: denOf(tt.creator), Action: model.ActionForward}
		if got := Decide(in); got != tt.want {
			t.Errorf("%s: Decide(forward) = %v, want %v", tt.name, got, tt.want)
		}
		in.Action = model.ActionUse
		if tt.name == "allow forward only" && Decide(in) {
			t.Errorf("%s: forward gives use", tt.name)
		}
	}
}

func TestExposeDefaults(t *testing.T) {
	tests := []struct {
		name    string
		role    model.Role
		creator string
		action  string
		rules   []model.Rule
		want    bool
	}{
		{"creator team", model.RoleMember, me, model.ActionExposeTeam, nil, true},
		{"creator link", model.RoleMember, me, model.ActionExposeLink, nil, true},
		{"creator public", model.RoleMember, me, model.ActionExposePublic, nil, false},
		{"creator public by rule", model.RoleMember, me, model.ActionExposePublic,
			[]model.Rule{rule("user:"+me, "dens:*", EffectAllow, "expose.public")}, true},
		{"creator team denied", model.RoleMember, me, model.ActionExposeTeam,
			[]model.Rule{rule("user:"+me, "dens:*", EffectDeny, "expose.team")}, false},
		{"member of other den", model.RoleMember, other, model.ActionExposeTeam, nil, false},
		{"manager public", model.RoleManager, other, model.ActionExposePublic, nil, true},
		{"creator port", model.RoleMember, me, model.ActionExposePort, nil, false},
		{"creator port by rule", model.RoleMember, me, model.ActionExposePort,
			[]model.Rule{rule("user:"+me, "dens:*", EffectAllow, "expose.port")}, true},
		{"manager port", model.RoleManager, other, model.ActionExposePort, nil, true},
		{"member connect", model.RoleMember, other, model.ActionConnect, nil, true},
		{"viewer connect", model.RoleViewer, other, model.ActionConnect, nil, true},
		{"member connect denied", model.RoleMember, other, model.ActionConnect,
			[]model.Rule{rule("everyone", "dens:*", EffectDeny, "connect")}, false},
		{"connect needs view", model.RoleMember, other, model.ActionConnect,
			[]model.Rule{rule("everyone", "dens:*", EffectDeny, "view")}, false},
	}
	for _, tt := range tests {
		in := Input{Settings: DefaultSettings(), Rules: tt.rules, Subject: Subject{UserID: me, Role: tt.role},
			Resource: denOf(tt.creator), Action: tt.action}
		if got := Decide(in); got != tt.want {
			t.Errorf("%s: Decide(%s) = %v, want %v", tt.name, tt.action, got, tt.want)
		}
	}
}
func TestUpgradeAction(t *testing.T) {
	in := func(role model.Role, rules ...model.Rule) Input {
		return Input{Settings: DefaultSettings(), Rules: rules, Subject: Subject{UserID: me, Role: role, Groups: []string{"ops"}},
			Resource: node(), Action: model.ActionUpgrade}
	}
	for _, role := range []model.Role{model.RoleOwner, model.RoleManager} {
		if !Decide(in(role)) {
			t.Errorf("%s may not upgrade by default", role)
		}
	}
	for _, role := range []model.Role{model.RoleMember, model.RoleViewer} {
		if Decide(in(role)) {
			t.Errorf("%s may upgrade by default", role)
		}
	}
	// Full manage does not give upgrade, and upgrade does not give manage.
	if Decide(in(model.RoleMember, rule("user:"+me, "nodes:*", EffectAllow, "manage"))) {
		t.Error("manage gives upgrade")
	}
	grant := rule("group:ops", "node-tag:gpu", EffectAllow, "upgrade")
	if !Decide(in(model.RoleMember, grant)) {
		t.Error("a rule does not grant upgrade to a member")
	}
	m := in(model.RoleMember, grant)
	m.Action = model.ActionManage
	if Decide(m) {
		t.Error("the upgrade rule gives manage")
	}
	if Decide(in(model.RoleMember, grant, rule("user:"+me, "node:n1", EffectDeny, "upgrade"))) {
		t.Error("deny does not win over allow")
	}
	if !Decide(in(model.RoleOwner, rule("everyone", "nodes:*", EffectDeny, "upgrade"))) {
		t.Error("a deny rule binds an owner")
	}
	s := in(model.RoleMember)
	s.Settings.MemberNodeActions = []string{"view", "upgrade"}
	if !Decide(s) {
		t.Error("member defaults with upgrade do not allow it")
	}
	if err := ValidateRule(model.RuleRequest{Subject: "everyone", Resource: "nodes:*", Effect: EffectAllow, Actions: []string{"upgrade"}}); err != nil {
		t.Errorf("upgrade rule: %v", err)
	}
	if err := ValidateRule(model.RuleRequest{Subject: "everyone", Resource: "dens:*", Effect: EffectAllow, Actions: []string{"upgrade"}}); err == nil {
		t.Error("upgrade on dens is valid")
	}
}
