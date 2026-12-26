package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// dockerHTTP returns a client and base URL for a Docker endpoint (unix://
// or tcp://). tlsDir, when set, holds the client certificates.
func dockerHTTP(host, tlsDir string) (*http.Client, string, error) {
	tr := &http.Transport{DisableKeepAlives: true}
	base := "http://docker"
	switch {
	case strings.HasPrefix(host, "unix://"):
		p := strings.TrimPrefix(host, "unix://")
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", p)
		}
	case strings.HasPrefix(host, "tcp://"):
		addr := strings.TrimPrefix(host, "tcp://")
		base = "http://" + addr
		if tlsDir != "" {
			cfg, err := clientTLS(tlsDir)
			if err != nil {
				return nil, "", err
			}
			tr.TLSClientConfig = cfg
			base = "https://" + addr
		}
	default:
		return nil, "", fmt.Errorf("unsupported Docker host %q", host)
	}
	return &http.Client{Transport: tr}, base, nil
}

// pingDocker calls GET /_ping on a Docker endpoint.
func pingDocker(ctx context.Context, host, tlsDir string) error {
	c, base, err := dockerHTTP(host, tlsDir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_ping", nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "OK" {
		return fmt.Errorf("docker ping: %s", resp.Status)
	}
	return nil
}

// noAnswer reports whether err of pingDocker is only a time limit.
func noAnswer(err error) bool { return errors.Is(err, context.DeadlineExceeded) }

// runningContainers counts the running containers of a Docker endpoint.
func runningContainers(ctx context.Context, host, tlsDir string) (int, error) {
	c, base, err := dockerHTTP(host, tlsDir)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/containers/json", nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("docker containers: %s", resp.Status)
	}
	var list []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return 0, err
	}
	return len(list), nil
}

// clientTLS loads the DOCKER_CERT_PATH-style client config from dir.
func clientTLS(dir string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, tlsClientCert), filepath.Join(dir, tlsClientKey))
	if err != nil {
		return nil, err
	}
	caPEM, err := os.ReadFile(filepath.Join(dir, tlsCA))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("no CA certificate in " + tlsCA)
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

// waitDocker polls pingDocker until it answers or ctx ends.
func waitDocker(ctx context.Context, host, tlsDir string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var err error
	for {
		if err = pingDocker(ctx, host, tlsDir); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("Docker Engine did not answer at %s: %v", host, err)
		case <-time.After(time.Second):
		}
	}
}

// run runs a command and returns its combined output. The error includes
// the last lines of the output.
func run(ctx context.Context, env []string, stdin io.Reader, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdin = stdin
	// A killed command may leave children (Lima's host agent) that hold the output pipe.
	cmd.WaitDelay = 5 * time.Second
	hideWindow(cmd)
	out, err := cmd.CombinedOutput()
	s := string(out)
	if err != nil {
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		return s, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(args, " "), err, lastLines(s, 5))
	}
	return s, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}
