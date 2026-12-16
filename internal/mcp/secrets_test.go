package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/apiclient/apiclienttest"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/profiles"
)

func secretsHub(t *testing.T) (*apiclienttest.Hub, string, apiclient.Options) {
	hub := apiclienttest.New(t, "")
	hub.AddUser("ann@example.com", "password1")
	team := hub.AddTeam("ops", "ann@example.com")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: team, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning,
		Secrets: []model.SecretRef{{Secret: "old", Env: "OLD"}, {Secret: "old", Env: "DB_PASSWORD"}}})
	hub.AddSecret(team, "db-password", "s3cret-value")
	hub.AddSecret(team, "old", "x")
	home := t.TempDir()
	store, _ := profiles.Open(home)
	if err := store.Put(profiles.Entry{Profile: model.Profile{Name: "ann", RelayURL: hub.URL(), Team: team}, Session: hub.Session("ann@example.com")}); err != nil {
		t.Fatal(err)
	}
	return hub, team, apiclient.Options{Home: home, Profile: "ann"}
}

func toolNames(t *testing.T, ctx context.Context, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		if tool.Name == "reveal_secret" && !strings.HasPrefix(tool.Description, "Discouraged: prefer attach_secret_to_den") {
			t.Errorf("reveal_secret description = %q", tool.Description)
		}
	}
	return names
}

func TestRevealSecretGating(t *testing.T) {
	hub, _, o := secretsHub(t)
	hub.SetSecretAllowed("db-password", model.ActionList, model.ActionUse)
	hub.SetSecretAllowed("old", model.ActionList)
	cs, ctx := connect(t, o)
	names := toolNames(t, ctx, cs)
	if !slices.Contains(names, "list_secrets") || !slices.Contains(names, "attach_secret_to_den") {
		t.Fatalf("tools = %v", names)
	}
	if slices.Contains(names, "reveal_secret") {
		t.Fatal("reveal_secret is listed without read on any secret")
	}
	if res := call(t, ctx, cs, "reveal_secret", map[string]any{"secret": "db-password"}); !res.IsError || strings.Contains(text(res), "s3cret-value") {
		t.Fatalf("reveal without read = %s", text(res))
	}

	hub.SetSecretAllowed("db-password", model.ActionList, model.ActionUse, model.ActionRead)
	if names := toolNames(t, ctx, cs); !slices.Contains(names, "reveal_secret") {
		t.Fatalf("reveal_secret is missing with read: %v", names)
	}
	res := call(t, ctx, cs, "reveal_secret", map[string]any{"secret": "db-password"})
	if res.IsError || !strings.Contains(text(res), "s3cret-value") {
		t.Fatalf("reveal = %s", text(res))
	}
}

func TestListAndAttachSecret(t *testing.T) {
	hub, _, o := secretsHub(t)
	cs, ctx := connect(t, o)
	res := call(t, ctx, cs, "list_secrets", nil)
	if res.IsError || !strings.Contains(text(res), `"db-password"`) || strings.Contains(text(res), "s3cret-value") {
		t.Fatalf("list_secrets = %s", text(res))
	}
	res = call(t, ctx, cs, "attach_secret_to_den", map[string]any{"den": "dev", "secret": "db-password", "env": "DB_PASSWORD"})
	if res.IsError || strings.Contains(text(res), "s3cret-value") {
		t.Fatalf("attach = %s", text(res))
	}
	puts := hub.DenSecretPuts()
	want := []model.SecretRef{{Secret: "old", Env: "OLD"}, {Secret: "db-password", Env: "DB_PASSWORD"}}
	if len(puts) != 1 || !slices.Equal(puts[0].Secrets, want) {
		t.Fatalf("PUT = %+v, want %+v", puts, want)
	}
	if res := call(t, ctx, cs, "attach_secret_to_den", map[string]any{"den": "dev", "secret": "db-password", "env": "A", "file": "b"}); !res.IsError {
		t.Fatal("attach with env and file works")
	}
}

func TestUseSecretInDen(t *testing.T) {
	hub, _, o := secretsHub(t)
	hub.SetSecretAllowed("db-password", model.ActionList, model.ActionUse)
	hub.SetSecretAllowed("old", model.ActionList, model.ActionRead)
	cs, ctx := connect(t, o)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools.Tools, func(tool *sdk.Tool) bool { return tool.Name == "use_secret_in_den" })
	if i < 0 {
		t.Fatal("use_secret_in_den is not listed")
	}
	raw, _ := json.Marshal(tools.Tools[i].InputSchema)
	for _, want := range []string{`"enum":["clipboard","file","type"]`, `"delete_after_sec"`, `"clear_after_sec"`, `"path"`, `"team"`, `"node"`, `"required":["den","secret","action"]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("schema has no %s: %s", want, raw)
		}
	}
	if d := tools.Tools[i].Description; !strings.Contains(d, "not read") || !strings.Contains(d, "never comes to you") {
		t.Errorf("description = %q", d)
	}

	res := call(t, ctx, cs, "use_secret_in_den", map[string]any{"den": "dev", "secret": "db-password", "action": "file", "delete_after_sec": 600})
	if res.IsError || !strings.Contains(text(res), `"path": "/tmp/knoll-secret-db-password"`) || strings.Contains(text(res), "s3cret-value") {
		t.Fatalf("use file = %s", text(res))
	}
	want := model.SecretUseRequest{Secret: "db-password", Action: model.SecretUseFile, DeleteAfterSec: 600}
	if uses := hub.SecretUses(); len(uses) != 1 || uses[0] != want {
		t.Fatalf("request = %+v, want %+v", uses, want)
	}

	for _, args := range []map[string]any{
		{"den": "dev", "secret": "db-password", "action": "clipboard"},
		{"den": "dev", "secret": "db-password", "action": "type", "path": "/tmp/x"},
		{"den": "dev", "secret": "db-password", "action": "file", "clear_after_sec": 30},
		{"den": "dev", "secret": "db-password", "action": "copy"},
		{"den": "dev", "secret": "old", "action": "file"},
	} {
		if res := call(t, ctx, cs, "use_secret_in_den", args); !res.IsError {
			t.Errorf("%v works: %s", args, text(res))
		}
	}
	if len(hub.SecretUses()) != 1 {
		t.Fatalf("failed calls reached the node: %+v", hub.SecretUses())
	}
}

func TestSecretOTPTools(t *testing.T) {
	hub, team, o := secretsHub(t)
	hub.AddTOTPSecret(team, "gh-otp", "JBSWY3DPEHPK3PXP")
	hub.SetSecretAllowed("gh-otp", model.ActionList, model.ActionUse)
	cs, ctx := connect(t, o)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools.Tools, func(tool *sdk.Tool) bool { return tool.Name == "get_secret_otp" })
	if i < 0 {
		t.Fatal("get_secret_otp is not listed without read")
	}
	if d := tools.Tools[i].Description; !strings.Contains(d, "use action") || !strings.Contains(d, "audit entry") || !strings.Contains(d, "Never the seed") {
		t.Errorf("description = %q", d)
	}
	u := slices.IndexFunc(tools.Tools, func(tool *sdk.Tool) bool { return tool.Name == "use_secret_in_den" })
	if raw, _ := json.Marshal(tools.Tools[u].InputSchema); !strings.Contains(string(raw), `"enum":["otp","secret"]`) {
		t.Errorf("use schema has no value enum: %s", raw)
	}

	res := call(t, ctx, cs, "get_secret_otp", map[string]any{"secret": "gh-otp"})
	if res.IsError || !strings.Contains(text(res), `"code": "123456"`) || !strings.Contains(text(res), `"expires_in": 20`) ||
		!strings.Contains(text(res), `"expires_at"`) || strings.Contains(text(res), "JBSWY3DPEHPK3PXP") {
		t.Fatalf("get_secret_otp = %s", text(res))
	}
	if res := call(t, ctx, cs, "get_secret_otp", map[string]any{"secret": "db-password"}); !res.IsError {
		t.Fatalf("plain secret gives a code: %s", text(res))
	}
	if res := call(t, ctx, cs, "list_secrets", nil); !strings.Contains(text(res), `"kind": "totp"`) || !strings.Contains(text(res), `"digits": 6`) {
		t.Fatalf("list_secrets = %s", text(res))
	}

	res = call(t, ctx, cs, "use_secret_in_den", map[string]any{"den": "dev", "secret": "gh-otp", "action": "file"})
	if res.IsError || !strings.Contains(text(res), `"value": "otp"`) || !strings.Contains(text(res), `"expires_at"`) {
		t.Fatalf("use otp = %s", text(res))
	}
	res = call(t, ctx, cs, "use_secret_in_den", map[string]any{"den": "dev", "secret": "gh-otp", "action": "file", "value": "secret"})
	if res.IsError || !strings.Contains(text(res), `"value": "secret"`) {
		t.Fatalf("use secret = %s", text(res))
	}
	if uses := hub.SecretUses(); len(uses) != 2 || uses[0].Value != "" || uses[1].Value != model.SecretValueSecret {
		t.Fatalf("requests = %+v", uses)
	}
	if res := call(t, ctx, cs, "use_secret_in_den", map[string]any{"den": "dev", "secret": "gh-otp", "action": "file", "value": "seed"}); !res.IsError {
		t.Fatalf("value seed works: %s", text(res))
	}
}
