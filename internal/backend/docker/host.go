package docker

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Candidate is one Docker endpoint to try.
type Candidate struct {
	Host   string // for example unix:///var/run/docker.sock
	Source string // where it came from, for messages
	// Selected: the user named this endpoint, or the docker CLI uses it. The others are only places to look at.
	Selected bool
	// Named: the user named this endpoint for Knoll (docker_endpoint or DOCKER_HOST).
	Named bool
}

// WindowsPipe is the default Docker endpoint on Windows.
const WindowsPipe = "npipe:////./pipe/docker_engine"

// Candidates lists the Docker endpoints to try, in order: custom (when set),
// DOCKER_HOST, the docker CLI context (DOCKER_CONTEXT or currentContext in
// ~/.docker/config.json), then the well-known sockets that exist. GUI apps on
// macOS do not get the shell environment, so the context and sockets matter.
func Candidates(custom string) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	add := func(c Candidate) {
		key := c.Host
		// A link to a socket and the socket are one endpoint, for example /var/run/docker.sock of Docker Desktop.
		if p, ok := strings.CutPrefix(key, "unix://"); ok {
			if target, err := filepath.EvalSymlinks(p); err == nil {
				key = target
			}
		}
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}
	add(Candidate{Host: custom, Source: "custom endpoint", Selected: true, Named: true})
	add(Candidate{Host: envHost(os.Getenv("DOCKER_HOST")), Source: "DOCKER_HOST", Selected: true, Named: true})
	home, _ := os.UserHomeDir()
	configDir := os.Getenv("DOCKER_CONFIG")
	if configDir == "" && home != "" {
		configDir = filepath.Join(home, ".docker")
	}
	if configDir != "" {
		name := os.Getenv("DOCKER_CONTEXT")
		if name == "" {
			name = currentContext(configDir)
		}
		if name != "" && name != "default" {
			add(Candidate{Host: contextHost(configDir, name), Source: "docker context " + name, Selected: true})
		}
	}
	if runtime.GOOS == "windows" {
		add(Candidate{Host: WindowsPipe, Source: "Docker Desktop pipe"})
		return out
	}
	for _, p := range wellKnownSockets(home) {
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			add(Candidate{Host: "unix://" + p, Source: "socket " + p})
		}
	}
	return out
}

// envHost reads the value of DOCKER_HOST as the docker CLI does: without a scheme it is a TCP address, by default
// localhost and port 2375. A value that is no address stays as it is, and the client gives the error. Unlike the CLI,
// this is also so for the path of a socket or a pipe: whatever listens on port 2375 is not the engine that the user means.
func envHost(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || strings.Contains(v, "://") {
		return v
	}
	for _, local := range []string{"/", `\\`, "unix:", "npipe:"} {
		if strings.HasPrefix(v, local) {
			return v
		}
	}
	u, err := url.Parse("tcp://" + v)
	if err != nil {
		return v
	}
	return "tcp://" + net.JoinHostPort(cmp.Or(u.Hostname(), "localhost"), cmp.Or(u.Port(), "2375")) + u.Path
}

// SearchedPlaces describes where Candidates looks, for "not found" messages.
func SearchedPlaces() string {
	if runtime.GOOS == "windows" {
		return "DOCKER_HOST, docker context, " + WindowsPipe
	}
	home, _ := os.UserHomeDir()
	socks := wellKnownSockets(home)
	for i, s := range socks {
		if home != "" && strings.HasPrefix(s, home) {
			socks[i] = "~" + strings.TrimPrefix(s, home)
		}
	}
	return "DOCKER_HOST, docker context, " + strings.Join(socks, ", ")
}

// ResolveHost returns the first candidate, or "" (the client default).
func ResolveHost() (host, source string) {
	if c := Candidates(""); len(c) > 0 {
		return c[0].Host, c[0].Source
	}
	return "", "default"
}

func wellKnownSockets(home string) []string {
	socks := []string{"/var/run/docker.sock"}
	if home != "" {
		socks = append(socks,
			filepath.Join(home, ".docker/run/docker.sock"),
			filepath.Join(home, ".orbstack/run/docker.sock"),
			filepath.Join(home, ".colima/default/docker.sock"),
			filepath.Join(home, ".colima/docker.sock"),
			filepath.Join(home, ".rd/docker.sock"),
		)
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		socks = append(socks, filepath.Join(xdg, "docker.sock"))
	}
	return socks
}

func currentContext(configDir string) string {
	data, err := os.ReadFile(filepath.Join(configDir, "config.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		CurrentContext string `json:"currentContext"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	return cfg.CurrentContext
}

// contextHost reads the docker endpoint of a CLI context. Contexts with TLS
// material are skipped: the client would need the certificates too.
func contextHost(configDir, name string) string {
	sum := sha256.Sum256([]byte(name))
	id := hex.EncodeToString(sum[:])
	data, err := os.ReadFile(filepath.Join(configDir, "contexts", "meta", id, "meta.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		Endpoints map[string]struct {
			Host string `json:"Host"`
		} `json:"Endpoints"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return ""
	}
	host := meta.Endpoints["docker"].Host
	if host == "" || strings.HasPrefix(host, "ssh://") {
		return ""
	}
	if _, err := os.Stat(filepath.Join(configDir, "contexts", "tls", id, "docker")); err == nil {
		return ""
	}
	return host
}
