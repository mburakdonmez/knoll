package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	testStorePass  = "relay store passphrase 1"
	testBackupPass = "a long backup passphrase"
)

// TestSecretsStoreAdminForbidden: every secret store route answers 403 to
// everyone but the relay operator, and 401 without a token.
func TestSecretsStoreAdminForbidden(t *testing.T) {
	st := newSecretsTeam(t, Config{Home: t.TempDir()})
	o := st.owner.Token
	var scoped model.APIToken
	if code := st.call("POST", "/api/v1/tokens", o, model.APITokenRequest{Name: "scoped", TeamID: st.team.ID}, &scoped); code != 201 {
		t.Fatalf("scoped token = %d", code)
	}
	other := st.signup("other-owner@example.com")
	routes := []req{
		{method: "GET", path: "/api/v1/admin/secrets"},
		{method: "GET", path: "/api/v1/admin/secrets/stores"},
		{method: "POST", path: "/api/v1/admin/secrets/store", in: model.SecretsStoreRequest{Store: "file", Passphrase: testStorePass, Confirm: true}},
		{method: "POST", path: "/api/v1/admin/secrets/unlock", in: model.SecretsUnlockRequest{Passphrase: testStorePass}},
		{method: "POST", path: "/api/v1/admin/secrets/lock", in: model.ConfirmRequest{Confirm: true}},
		{method: "POST", path: "/api/v1/admin/secrets/rotate-key", in: model.ConfirmRequest{Confirm: true}},
		{method: "POST", path: "/api/v1/admin/secrets/migrate", in: model.SecretsMigrateRequest{To: "file:plain"}},
		{method: "POST", path: "/api/v1/admin/secrets/export", in: model.SecretsBackupRequest{Passphrase: testBackupPass}},
		{method: "POST", path: "/api/v1/admin/secrets/import", in: model.SecretsImportRequest{Passphrase: testBackupPass}},
		{method: "GET", path: "/api/v1/admin/secrets/audit"},
	}
	before := st.rl.secrets.Status()
	for _, who := range []struct{ name, token string }{
		{"team manager", st.mgr.Token}, {"team member", st.mem.Token}, {"team viewer", st.viewer.Token},
		{"owner of another team", other.Token}, {"team-scoped token of the operator", scoped.Token},
	} {
		for _, rq := range routes {
			rq.token = who.token
			var eb model.ErrorBody
			if got := st.do(rq, &eb); got != 403 || eb.Error.Code != model.ErrForbidden {
				t.Errorf("%s: %s %s = %d %q, want 403", who.name, rq.method, rq.path, got, eb.Error.Code)
			}
		}
	}
	for _, rq := range routes {
		if got := st.do(rq, nil); got != 401 {
			t.Errorf("no token: %s %s = %d, want 401", rq.method, rq.path, got)
		}
	}
	if after := st.rl.secrets.Status(); after.KeyID != before.KeyID || after.Store != before.Store || after.Health != before.Health {
		t.Fatalf("a refused call changed the store: %+v", after)
	}
}

func TestSecretsStoreUnlockFlow(t *testing.T) {
	home := t.TempDir()
	st := newSecretsTeam(t, Config{Home: home})
	o := st.owner.Token
	val := st.value("db")
	st.create(o, st.team.ID, model.SecretCreateRequest{Name: "db", Value: val})

	var stores model.SecretsStores
	if code := st.call("GET", "/api/v1/admin/secrets/stores", o, nil, &stores); code != 200 || len(stores.Stores) != 7 || stores.Stores[0].Kind != "auto" {
		t.Fatalf("stores = %d %+v", code, stores)
	}
	for _, s := range stores.Stores {
		if s.Kind == "file" && (!s.Available || !s.Passphrase) {
			t.Fatalf("file option %+v", s)
		}
	}

	// Choose file with a typed passphrase: the key moves, confirm and a long passphrase are needed.
	in := model.SecretsStoreRequest{Store: "file", Passphrase: testStorePass}
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o, in: in})
	in.Confirm = true
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o,
		in: model.SecretsStoreRequest{Store: "file", Passphrase: "short", Confirm: true}})
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o,
		in: model.SecretsStoreRequest{Store: "vault", Confirm: true}})
	st.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o,
		in: model.SecretsStoreRequest{Store: "off", Confirm: true}})
	var status model.SecretsStoreStatus
	if code := st.call("POST", "/api/v1/admin/secrets/store", o, in, &status); code != 200 || status.Store != "file" || !status.Unlock ||
		!status.SettingStored || status.Health != "ok" || status.KeyMade == nil {
		t.Fatalf("use file = %d %+v", code, status)
	}
	raw, _ := os.ReadFile(filepath.Join(home, "relay", "secrets.key"))
	if !strings.Contains(string(raw), "knoll-secrets-key-1") {
		t.Fatalf("key file %.60s", raw)
	}
	st.want(409, model.ErrConflict, req{method: "POST", path: "/api/v1/admin/secrets/unlock", token: o, in: model.SecretsUnlockRequest{Passphrase: testStorePass}})

	// A restart starts locked: the stored choice replaces the flag (file:plain).
	st.rl.Close()
	st2 := &secretsTeam{secretsRelay: newSecretsRelay(t, Config{Home: home}), team: st.team, owner: st.owner, mem: st.mem}
	st2.values = st.values
	if code := st2.call("GET", "/api/v1/admin/secrets", o, nil, &status); code != 200 || status.Health != "locked" || status.Enabled ||
		status.Setting != "file" || status.SettingFlag != "file:plain" || !status.SettingStored || status.Secrets != 1 {
		t.Fatalf("after restart = %d %+v", code, status)
	}
	var eb model.ErrorBody
	if code := st2.do(req{method: "GET", path: st2.path("/secrets"), token: st.mem.Token}, &eb); code != 503 || !strings.Contains(eb.Error.Message, "locked") {
		t.Fatalf("member while locked = %d %q", code, eb.Error.Message)
	}
	// The relay info says locked to everyone. Only the operator gets the store, health and detail.
	var info model.RelayInfo
	for _, tok := range []string{"", st.mem.Token} {
		if st2.call("GET", "/api/v1/relay/info", tok, nil, &info); info.Secrets == nil || info.Secrets.Enabled || !info.Secrets.Locked ||
			info.Secrets.Store != "" || info.Secrets.Health != "" || info.Secrets.Detail != "" {
			t.Fatalf("locked info for %q = %+v", tok, info.Secrets)
		}
	}
	if st2.call("GET", "/api/v1/relay/info", o, nil, &info); !info.Secrets.Locked || info.Secrets.Health != "locked" || info.Secrets.Store != "file" {
		t.Fatalf("locked operator info = %+v", info.Secrets)
	}
	// Changing the store while locked with secrets needs confirm.
	st2.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o, in: model.SecretsStoreRequest{Store: "file:plain", ConfirmPlain: "file:plain"}})
	st2.want(409, model.ErrConflict, req{method: "POST", path: "/api/v1/admin/secrets/import", token: o, in: model.SecretsImportRequest{Passphrase: testBackupPass}})

	// Wrong passphrases: 400, then 429 after five tries.
	st2.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/unlock", token: o, in: model.SecretsUnlockRequest{Passphrase: "a wrong passphrase 1"}})
	if code := st2.call("POST", "/api/v1/admin/secrets/unlock", o, model.SecretsUnlockRequest{Passphrase: testStorePass}, &status); code != 200 || status.Health != "ok" {
		t.Fatalf("unlock = %d %+v", code, status)
	}
	if v, code := st2.reveal(o, st.team.ID, "db", 0); code != 200 || v.Value != val {
		t.Fatalf("reveal after unlock = %d", code)
	}
	info = model.RelayInfo{}
	if st2.call("GET", "/api/v1/relay/info", "", nil, &info); !info.Secrets.Enabled || info.Secrets.Locked {
		t.Fatalf("unlocked info = %+v", info.Secrets)
	}
	// Rotate, back up, lock, and the rate limit.
	if code := st2.call("POST", "/api/v1/admin/secrets/rotate-key", o, model.ConfirmRequest{Confirm: true}, &status); code != 200 || status.Rotated == nil {
		t.Fatalf("rotate = %d %+v", code, status)
	}
	var backup model.SecretsBackup
	if code := st2.call("POST", "/api/v1/admin/secrets/export", o, model.SecretsBackupRequest{Passphrase: testBackupPass}, &backup); code != 200 {
		t.Fatalf("export = %d", code)
	}
	st2.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/lock", token: o, in: model.ConfirmRequest{}})
	if code := st2.call("POST", "/api/v1/admin/secrets/lock", o, model.ConfirmRequest{Confirm: true}, &status); code != 200 || status.Health != "locked" || status.KeyID != "" {
		t.Fatalf("lock = %d %+v", code, status)
	}
	for range 3 {
		st2.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/unlock", token: o, in: model.SecretsUnlockRequest{Passphrase: "a wrong passphrase 2"}})
	}
	st2.want(429, model.ErrUnavailable, req{method: "POST", path: "/api/v1/admin/secrets/unlock", token: o, in: model.SecretsUnlockRequest{Passphrase: testStorePass}})
	st2.clock.add(61 * time.Second)
	st2.want(200, "", req{method: "POST", path: "/api/v1/admin/secrets/unlock", token: o, in: model.SecretsUnlockRequest{Passphrase: testStorePass}})

	// Back to the flag (file:plain): the key moves, and the relay forgets the choice.
	st2.want(400, model.ErrBadRequest, req{method: "POST", path: "/api/v1/admin/secrets/store", token: o, in: model.SecretsStoreRequest{Store: "", Confirm: true}})
	if code := st2.call("POST", "/api/v1/admin/secrets/store", o, model.SecretsStoreRequest{Store: "", Confirm: true, ConfirmPlain: "file:plain"}, &status); code != 200 ||
		status.Store != "file:plain" || status.SettingStored || status.Unlock {
		t.Fatalf("use the flag = %d %+v", code, status)
	}
	if v, ok, _ := st2.rl.store.setting(t.Context(), settingSecretsStore); ok {
		t.Fatalf("stored setting %q after the flag choice", v)
	}
	if code := st2.call("POST", "/api/v1/admin/secrets/import", o, model.SecretsImportRequest{Backup: backup, Passphrase: testBackupPass}, &status); code != 200 {
		t.Fatalf("import = %d", code)
	}

	// The audit has every action, without passphrases.
	entries := []model.SecretAuditEntry{}
	st2.call("GET", "/api/v1/admin/secrets/audit", o, nil, &entries)
	got := map[string]int{}
	for _, e := range entries {
		got[e.Action]++
		for _, p := range []string{testStorePass, testBackupPass, "a wrong passphrase"} {
			if strings.Contains(e.Detail, p) {
				t.Fatalf("passphrase in the audit: %+v", e)
			}
		}
		if e.Action == "key_store" && e.TeamID != "" {
			t.Fatalf("store audit with a team: %+v", e)
		}
	}
	for _, a := range []string{"key_store", "key_unlock", "key_unlock_failed", "key_rotate", "key_backup", "key_lock", "key_restore"} {
		if got[a] == 0 {
			t.Errorf("no %s audit entry: %v", a, got)
		}
	}
	if got["key_store"] != 2 || got["key_unlock_failed"] != 4 {
		t.Errorf("audit counts %v", got)
	}
	for _, sr := range []*secretsRelay{st.secretsRelay, st2.secretsRelay} {
		for _, p := range []string{testStorePass, testBackupPass, "a wrong passphrase"} {
			if strings.Contains(sr.log.String(), p) {
				t.Fatalf("passphrase in the relay log")
			}
		}
	}
}
