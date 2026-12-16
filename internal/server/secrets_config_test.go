package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSecretsConfigKeys(t *testing.T) {
	home := tempHome(t)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"secrets_store":"file","secrets_passphrase_file":"/p","secrets_versions":5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KNOLL_HOME", home)
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Relay
	if r.SecretsStore != "file" || r.SecretsPassphraseFile != "/p" || r.SecretVersions != 5 {
		t.Fatalf("from config.json: %+v", r)
	}
	t.Setenv("KNOLL_SECRETS_STORE", "file:plain")
	t.Setenv("KNOLL_SECRETS_VERSIONS", "7")
	if cfg, err = ConfigFromEnv(); err != nil {
		t.Fatal(err)
	}
	if r = cfg.Relay; r.SecretsStore != "file:plain" || r.SecretVersions != 7 {
		t.Fatalf("from the environment: %+v", r)
	}
	rc := relayConfig(home, r)
	if rc.SecretsStore != "file:plain" || rc.SecretVersions != 7 || rc.SecretsPassphraseFile != "/p" {
		t.Fatalf("relay config: %+v", rc)
	}
	t.Setenv("KNOLL_SECRETS_STORE", "vault")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("unknown secrets store accepted")
	}
	t.Setenv("KNOLL_SECRETS_STORE", "")

}
