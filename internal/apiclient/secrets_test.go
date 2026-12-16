package apiclient_test

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

func secretsClient(t *testing.T) (*apiclient.Client, string) {
	hub := relayHub(t)
	team := hub.AddTeam("ops", "ann@example.com")
	return apiclient.New(hub.URL(), hub.Session("ann@example.com")), team
}

func TestSecretsRoundTrip(t *testing.T) {
	c, team := secretsClient(t)
	s, err := c.CreateSecret(ctx(t), team, model.SecretCreateRequest{Name: "db-password", Value: "v1", Tags: []string{"prod"}})
	if err != nil || s.Version != 1 || s.Name != "db-password" {
		t.Fatalf("create = %+v %v", s, err)
	}
	v2 := "v2"
	if s, err = c.UpdateSecret(ctx(t), team, "db-password", model.SecretUpdateRequest{Value: &v2}); err != nil || s.Version != 2 {
		t.Fatalf("update = %+v %v", s, err)
	}
	list, err := c.Secrets(ctx(t), team)
	if err != nil || len(list) != 1 || list[0].Versions != 2 {
		t.Fatalf("list = %+v %v", list, err)
	}
	val, err := c.RevealSecret(ctx(t), team, "db-password", 1)
	if err != nil || val.Value != "v1" || val.Version != 1 {
		t.Fatalf("reveal = %+v %v", val, err)
	}
	if s, err = c.RestoreSecret(ctx(t), team, "db-password", 1); err != nil || s.Version != 3 {
		t.Fatalf("restore = %+v %v", s, err)
	}
	vs, err := c.SecretVersions(ctx(t), team, "db-password")
	if err != nil || len(vs) != 3 || !vs[0].Current {
		t.Fatalf("versions = %+v %v", vs, err)
	}
	r, err := c.CreateSecretRule(ctx(t), team, "db-password", model.RuleRequest{Subject: "everyone", Resource: "secret:db-password", Actions: []string{"use"}, Effect: "allow"})
	if err != nil {
		t.Fatal(err)
	}
	acc, err := c.SecretAccess(ctx(t), team, "db-password")
	if err != nil || len(acc.Rules) != 1 || len(acc.Members) != 1 {
		t.Fatalf("access = %+v %v", acc, err)
	}
	if err := c.DeleteSecretRule(ctx(t), team, "db-password", r.ID); err != nil {
		t.Fatal(err)
	}
	audit, err := c.SecretAudit(ctx(t), team, "db-password", 10)
	if err != nil || len(audit) == 0 || audit[0].Action != model.AuditRestore {
		t.Fatalf("audit = %+v %v", audit, err)
	}
	if err := c.DeleteSecret(ctx(t), team, "db-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetSecret(ctx(t), team, "db-password"); !apiclient.IsNotFound(err) {
		t.Fatalf("get after delete = %v", err)
	}
}

func TestSecretsNeedsUpgrade(t *testing.T) {
	hub := relayHub(t)
	team := hub.AddTeam("ops", "ann@example.com")
	hub.SetSecretsOff(true)
	c := apiclient.New(hub.URL(), hub.Session("ann@example.com"))
	_, err := c.Secrets(ctx(t), team)
	if !apiclient.IsNeedsUpgrade(err) {
		t.Fatalf("old relay = %v, want needs_upgrade", err)
	}
	if _, err := c.AdminSecrets(ctx(t)); !apiclient.IsNeedsUpgrade(err) {
		t.Fatalf("old relay admin = %v, want needs_upgrade", err)
	}
}

func TestAdminSecretsBackup(t *testing.T) {
	c, _ := secretsClient(t)
	st, err := c.AdminSecrets(ctx(t))
	if err != nil || !st.Enabled {
		t.Fatalf("status = %+v %v", st, err)
	}
	b, err := c.AdminExportSecrets(ctx(t), "correct horse battery")
	if err != nil || b.Format != "knoll-secrets-backup-1" {
		t.Fatalf("export = %+v %v", b, err)
	}
	if _, err := c.AdminImportSecrets(ctx(t), model.SecretsImportRequest{Backup: *b, Passphrase: "wrong passphrase"}); err == nil {
		t.Fatal("import with a wrong passphrase works")
	}
	if _, err := c.AdminImportSecrets(ctx(t), model.SecretsImportRequest{Backup: *b, Passphrase: "correct horse battery"}); err != nil {
		t.Fatal(err)
	}
	if st, err = c.AdminRotateSecretsKey(ctx(t)); err != nil || st.Keys != 2 {
		t.Fatalf("rotate = %+v %v", st, err)
	}
	if st, err = c.AdminMigrateSecrets(ctx(t), model.SecretsMigrateRequest{To: "file:plain"}); err != nil || st.Store != "file:plain" || !st.SettingStored {
		t.Fatalf("migrate = %+v %v", st, err)
	}
}

func TestUseSecretInDen(t *testing.T) {
	hub := relayHub(t)
	team := hub.AddTeam("ops", "ann@example.com")
	hub.AddNode(model.NodeSummary{ID: "n1", Name: "box", TeamID: team, Online: true})
	hub.AddDen("n1", model.Den{ID: "aaaaaaaaaaaa", Name: "dev", Kind: model.KindShell, State: model.StateRunning})
	hub.AddSecret(team, "db-password", "s3cret-value")
	c := apiclient.New(hub.URL(), hub.Session("ann@example.com"))

	req := model.SecretUseRequest{Secret: "db-password", Action: model.SecretUseFile, Path: "/home/knoll/.pgpass", DeleteAfterSec: 600}
	res, err := c.UseSecretInDen(ctx(t), "n1", "aaaaaaaaaaaa", req)
	if err != nil || res.Path != "/home/knoll/.pgpass" || res.Mode != "0600" || res.DeleteAt == nil || res.Version != 1 {
		t.Fatalf("use = %+v %v", res, err)
	}
	if uses := hub.SecretUses(); len(uses) != 1 || uses[0] != req {
		t.Fatalf("request = %+v, want %+v", uses, req)
	}

	// Without use on the secret, read is not enough.
	hub.SetSecretAllowed("db-password", model.ActionList, model.ActionRead)
	if _, err := c.UseSecretInDen(ctx(t), "n1", "aaaaaaaaaaaa", req); !apiclient.IsForbidden(err) {
		t.Fatalf("use without use = %v", err)
	}

	hub.SetNodeVersion("n1", "0.2.11")
	_, err = c.UseSecretInDen(ctx(t), "n1", "aaaaaaaaaaaa", req)
	if !apiclient.IsNeedsUpgrade(err) || !apiclient.IsConflict(err) ||
		!strings.Contains(err.Error(), "This node runs Knoll v0.2.11. Using a secret in a running den needs Knoll 0.2.12 on the node.") {
		t.Fatalf("old node = %v", err)
	}
	if len(hub.SecretUses()) != 1 {
		t.Fatal("an old node got the request")
	}
}

func TestSecretOTP(t *testing.T) {
	hub := relayHub(t)
	team := hub.AddTeam("ops", "ann@example.com")
	c := apiclient.New(hub.URL(), hub.Session("ann@example.com"))
	s, err := c.CreateSecret(ctx(t), team, model.SecretCreateRequest{Name: "gh-otp", Value: "jbsw y3dp-ehpk3pxp", Kind: model.SecretKindTOTP})
	if err != nil || s.Kind != model.SecretKindTOTP || s.TOTP == nil || s.TOTP.Digits != 6 {
		t.Fatalf("create = %+v %v", s, err)
	}
	o, err := c.SecretOTP(ctx(t), team, "gh-otp")
	if err != nil || o.Code == "" || o.ExpiresIn <= 0 || o.Name != "gh-otp" {
		t.Fatalf("otp = %+v %v", o, err)
	}
	if _, err := c.CreateSecret(ctx(t), team, model.SecretCreateRequest{Name: "pw", Value: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SecretOTP(ctx(t), team, "pw"); !apiclient.IsConflict(err) {
		t.Fatalf("otp of a plain secret = %v, want conflict", err)
	}
	hub.SetTOTPOff(true)
	_, err = c.SecretOTP(ctx(t), team, "gh-otp")
	if !apiclient.IsNeedsUpgrade(err) || !strings.Contains(err.Error(), "TOTP codes need Knoll v0.2.15") {
		t.Fatalf("old relay = %v, want needs_upgrade", err)
	}
}
