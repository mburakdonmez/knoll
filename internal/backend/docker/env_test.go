package docker

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Knoll reads a DOCKER_HOST without a scheme as the docker CLI does.
func TestDockerHostWithoutAScheme(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_CONTEXT", "")
	for value, want := range map[string]string{
		"localhost:2375":         "tcp://localhost:2375",
		" localhost:2375 ":       "tcp://localhost:2375",
		"192.0.2.7":              "tcp://192.0.2.7:2375",
		":2376":                  "tcp://localhost:2376",
		"[::1]:2375":             "tcp://[::1]:2375",
		"docker.example.com/sub": "tcp://docker.example.com:2375/sub",
		"tcp://192.0.2.7:2376":   "tcp://192.0.2.7:2376",
		"unix:///run/d.sock":     "unix:///run/d.sock",
		"no host:2375":           "no host:2375", // the error of this endpoint names the value
		// A socket or a pipe without a scheme is no TCP address.
		"/run/d.sock":            "/run/d.sock",
		"unix:/run/d.sock":       "unix:/run/d.sock",
		"npipe:docker_engine":    "npipe:docker_engine",
		"//./pipe/docker_engine": "//./pipe/docker_engine",
		`\\.\pipe\docker_engine`: `\\.\pipe\docker_engine`,
	} {
		t.Setenv("DOCKER_HOST", value)
		if host, src := ResolveHost(); host != want || src != "DOCKER_HOST" {
			t.Errorf("DOCKER_HOST=%q gives %q (%s), want %q", value, host, src, want)
		}
	}
}

// tlsEngine is an engine with TLS that notes the path of its last request. dir has its files for DOCKER_CERT_PATH.
func tlsEngine(t *testing.T) (host, dir string, path *atomic.Value) {
	t.Helper()
	path = &atomic.Value{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path.Store(req.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ID":"x"}`))
	}))
	t.Cleanup(srv.Close)
	dir = t.TempDir()
	crt := srv.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(crt.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: crt.Certificate[0]})
	for name, data := range map[string][]byte{"ca.pem": cert, "cert.pem": cert, "key.pem": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return "tcp://" + strings.TrimPrefix(srv.URL, "https://"), dir, path
}

// A bad DOCKER_HOST or DOCKER_CERT_PATH does not stop the use of another endpoint (#113).
func TestBadEnvironmentOfAnotherEndpoint(t *testing.T) {
	host, certs, _ := tlsEngine(t)
	works := func(what string, b *Backend, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		b.Close()
	}
	for _, bad := range []string{"localhost:2375", "no host:2375"} {
		t.Setenv("DOCKER_HOST", bad)
		b, err := New("unix:///run/d.sock")
		works("a socket with DOCKER_HOST="+bad, b, err)
		b, err = New("tcp://192.0.2.7:2375")
		works("a TCP endpoint with DOCKER_HOST="+bad, b, err)
	}
	for _, bad := range []string{"no host:2375", "/run/d.sock", "unix:/run/d.sock", `\\.\pipe\docker_engine`} {
		if _, err := New(bad); err == nil {
			t.Errorf("the endpoint %s gives no error", bad)
		}
	}
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CERT_PATH", filepath.Join(t.TempDir(), "gone"))
	b, err := New("unix:///run/d.sock")
	works("a socket with a wrong DOCKER_CERT_PATH", b, err)
	b, err = NewTLS(host, certs) // the built-in engine on Windows
	works("own certificates with a wrong DOCKER_CERT_PATH", b, err)
	// No plain connection in place of the TLS that the user wants.
	if _, err := New(host); err == nil || !strings.Contains(err.Error(), "DOCKER_CERT_PATH") {
		t.Errorf("a TCP endpoint with a wrong DOCKER_CERT_PATH: %v", err)
	}
}

// A TCP endpoint uses DOCKER_CERT_PATH and DOCKER_API_VERSION, also when it does not come from DOCKER_HOST.
func TestEnvironmentOfATCPEndpoint(t *testing.T) {
	host, certs, path := tlsEngine(t)
	t.Setenv("DOCKER_HOST", "unix:///run/other.sock")
	t.Setenv("DOCKER_CERT_PATH", certs)
	t.Setenv("DOCKER_TLS_VERIFY", "")
	t.Setenv("DOCKER_API_VERSION", "1.45")
	b, err := New(host)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if _, err := b.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := path.Load(); got != "/v1.45/info" {
		t.Errorf("the client asks %v", got)
	}
}
