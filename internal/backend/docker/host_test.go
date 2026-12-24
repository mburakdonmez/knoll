package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func writeContext(t *testing.T, dir, name, host string, tls bool) {
	t.Helper()
	sum := sha256.Sum256([]byte(name))
	id := hex.EncodeToString(sum[:])
	meta := filepath.Join(dir, "contexts", "meta", id)
	if err := os.MkdirAll(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"Name":"` + name + `","Endpoints":{"docker":{"Host":"` + host + `","SkipTLSVerify":false}}}`
	if err := os.WriteFile(filepath.Join(meta, "meta.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if tls {
		if err := os.MkdirAll(filepath.Join(dir, "contexts", "tls", id, "docker"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCandidateChosen(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "unix:///run/env.sock")
	c := Candidates("unix:///run/custom.sock")
	if len(c) < 2 || c[0].Host != "unix:///run/custom.sock" || !c[0].Chosen() || c[1].Host != "unix:///run/env.sock" || !c[1].Chosen() {
		t.Fatalf("candidates %+v", c)
	}
	for _, o := range c[2:] {
		if o.Chosen() {
			t.Errorf("%+v is not a choice of the user", o)
		}
	}
}

func TestResolveHost(t *testing.T) {
	dir, err := os.MkdirTemp("", "knoll-test-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	writeContext(t, dir, "rancher-desktop", "unix:///Users/x/.rd/docker.sock", false)
	writeContext(t, dir, "remote", "tcp://10.0.0.1:2376", true)
	writeContext(t, dir, "viassh", "ssh://me@host", false)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"currentContext":"rancher-desktop"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if h, src := ResolveHost(); h != "unix:///Users/x/.rd/docker.sock" || src != "docker context rancher-desktop" {
		t.Fatalf("current context: %q %q", h, src)
	}
	t.Setenv("DOCKER_CONTEXT", "remote")
	if h, _ := ResolveHost(); h == "tcp://10.0.0.1:2376" {
		t.Fatal("contexts with TLS material must be skipped")
	}
	t.Setenv("DOCKER_CONTEXT", "viassh")
	if h, _ := ResolveHost(); h == "ssh://me@host" {
		t.Fatal("ssh contexts must be skipped")
	}
	t.Setenv("DOCKER_HOST", "unix:///run/docker-gvisor.sock")
	if h, src := ResolveHost(); h != "unix:///run/docker-gvisor.sock" || src != "DOCKER_HOST" {
		t.Fatalf("DOCKER_HOST must win: %q %q", h, src)
	}
}
