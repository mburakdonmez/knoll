package authz

import (
	"net/http"
	"slices"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

func secret(name string, tags ...string) Resource {
	return Resource{Kind: KindSecret, SecretName: name, SecretTags: tags}
}

func TestSecretMatrix(t *testing.T) {
	all := secretActions
	rules := []model.Rule{
		rule("group:ops", "secret-tag:prod", EffectAllow, model.ActionRead),
		rule("user:"+me, "secret:db-password", EffectDeny, model.ActionUse),
		rule("role:viewer", "secret:public-key", EffectAllow, model.ActionList, model.ActionRead),
		rule("everyone", "secret:*", EffectAllow, model.ActionList),
	}
	tests := []struct {
		name   string
		role   model.Role
		groups []string
		res    Resource
		rules  []model.Rule
		want   []string
	}{
		{"owner", model.RoleOwner, nil, secret("db-password"), nil, all},
		{"manager", model.RoleManager, nil, secret("db-password"), rules, all},
		{"member default", model.RoleMember, nil, secret("api-key"), nil, []string{model.ActionList, model.ActionUse}},
		{"viewer default", model.RoleViewer, nil, secret("api-key"), nil, []string{}},
		{"group tag allow read", model.RoleMember, []string{"ops"}, secret("api-key", "prod"), rules, []string{model.ActionList, model.ActionRead, model.ActionUse}},
		{"group rule needs the tag", model.RoleMember, []string{"ops"}, secret("api-key", "dev"), rules, []string{model.ActionList, model.ActionUse}},
		{"user deny use", model.RoleMember, nil, secret("db-password"), rules, []string{model.ActionList}},
		{"viewer named allow", model.RoleViewer, nil, secret("public-key"), rules, []string{model.ActionList, model.ActionRead}},
		{"everyone list for viewer", model.RoleViewer, nil, secret("other"), rules, []string{model.ActionList}},
	}
	for _, tt := range tests {
		in := Input{Settings: DefaultSettings(), Rules: tt.rules, Subject: Subject{UserID: me, Role: tt.role, Groups: tt.groups}, Resource: tt.res}
		if got := Allowed(in); !slices.Equal(got, tt.want) {
			t.Errorf("%s: Allowed = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestSecretSettingsAndRules(t *testing.T) {
	in := Input{Settings: model.TeamSettings{MemberSecretActions: []string{}}, Subject: Subject{UserID: me, Role: model.RoleMember}, Resource: secret("x")}
	if got := Allowed(in); len(got) != 0 {
		t.Errorf("empty member secret defaults: %v", got)
	}
	// A secret rule never matches a node or den, and the other way round.
	in = Input{Settings: DefaultSettings(), Subject: Subject{UserID: me, Role: model.RoleViewer},
		Rules: []model.Rule{rule("everyone", "dens:*", EffectAllow, model.ActionUse)}, Resource: secret("x")}
	if Decide(withAction(in, model.ActionUse)) {
		t.Error("a den rule allowed use on a secret")
	}
	for _, r := range []model.RuleRequest{
		{Subject: "everyone", Resource: "secret:db.password_1-x", Effect: EffectAllow, Actions: []string{model.ActionRead}},
		{Subject: "group:ops", Resource: "secret:*", Effect: EffectDeny, Actions: []string{model.ActionUse, model.ActionWrite}},
		{Subject: "role:member", Resource: "secret-tag:prod", Effect: EffectAllow, Actions: []string{model.ActionManage}},
	} {
		if err := ValidateRule(r); err != nil {
			t.Errorf("ValidateRule(%+v): %v", r, err)
		}
	}
	for _, r := range []model.RuleRequest{
		{Subject: "everyone", Resource: "secret:bad name", Effect: EffectAllow, Actions: []string{model.ActionRead}},
		{Subject: "everyone", Resource: "secret:x", Effect: EffectAllow, Actions: []string{model.ActionView}},
		{Subject: "everyone", Resource: "node:n1", Effect: EffectAllow, Actions: []string{model.ActionRead}},
		{Subject: "everyone", Resource: "secret-tag:Prod", Effect: EffectAllow, Actions: []string{model.ActionRead}},
	} {
		if err := ValidateRule(r); err == nil {
			t.Errorf("ValidateRule(%+v) = nil, want an error", r)
		}
	}
	if r := RouteFor(http.MethodPut, "/api/v1/dens/b1/secrets"); r.Kind != KindDen || r.Action != model.ActionManage || r.DenID != "b1" {
		t.Errorf("RouteFor PUT secrets = %+v", r)
	}
	if r := RouteFor(http.MethodPost, "/api/v1/dens/b1/secrets/use"); r.Kind != KindDen || r.Action != model.ActionUse || !r.SecretUse || r.DenID != "b1" {
		t.Errorf("RouteFor POST secrets/use = %+v", r)
	}
	if r := RouteFor(http.MethodGet, "/api/v1/dens/b1/secrets/use"); r.SecretUse || r.Action != model.ActionManage {
		t.Errorf("RouteFor GET secrets/use = %+v", r)
	}
}

func withAction(in Input, a string) Input { in.Action = a; return in }
