package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"strings"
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

// The user selects docker_endpoint, DOCKER_HOST and the context of the docker CLI, and names the first two for Knoll.
// The other sockets are only places to look at.
func TestCandidateSelected(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("DOCKER_CONTEXT", "dev")
	t.Setenv("DOCKER_HOST", "unix:///run/env.sock")
	writeContext(t, dir, "dev", "unix:///run/context.sock", false)
	c := Candidates("unix:///run/custom.sock")
	want := []string{"unix:///run/custom.sock", "unix:///run/env.sock", "unix:///run/context.sock"}
	if len(c) < len(want) {
		t.Fatalf("candidates %+v", c)
	}
	for i, o := range c {
		if selected := i < len(want); o.Selected != selected || selected && o.Host != want[i] || o.Named != (i < 2) {
			t.Errorf("candidate %d: %+v", i, o)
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

// Docker Desktop makes /var/run/docker.sock a link to its own socket. Knoll must not ask one engine two times.
func TestCandidatesOfOneSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "kn")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ln, err := net.Listen("unix", filepath.Join(dir, "docker.sock")) // a usual place
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	if err := os.Symlink(filepath.Join(dir, "docker.sock"), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(dir, "docker.sock"))
	t.Setenv("XDG_RUNTIME_DIR", dir)
	n := 0
	for _, c := range Candidates("unix://" + filepath.Join(dir, "link")) {
		if strings.Contains(c.Host, dir) {
			n++
			if c.Host != "unix://"+filepath.Join(dir, "link") || !c.Named {
				t.Errorf("candidate %+v, want the first name of the socket", c)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d candidates for one socket", n)
	}
}
