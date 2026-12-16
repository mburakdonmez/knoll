package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/backend/docker"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// TestSecretsDocker injects into real containers with and without the tmpfs. Skips with -short or
// without Docker. Env: KNOLL_TEST_SECRETS_IMAGE (default ubuntu:24.04), KNOLL_TEST_RUNTIME.
func TestSecretsDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("-short")
	}
	host, _ := docker.ResolveHost()
	be, err := docker.New(host)
	if err != nil {
		t.Skipf("no Docker client: %v", err)
	}
	defer be.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ictx, icancel := context.WithTimeout(ctx, 5*time.Second)
	_, err = be.Info(ictx)
	icancel()
	if err != nil {
		t.Skipf("no Docker engine: %v", err)
	}
	opts := []client.Opt{client.FromEnv}
	if host != "" {
		opts = append(opts, client.WithHost(host))
	}
	cli, err := client.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	image := os.Getenv("KNOLL_TEST_SECRETS_IMAGE")
	if image == "" {
		image = "ubuntu:24.04"
	}
	if ok, _ := be.ImageExists(ctx, image); !ok {
		if err := be.PullImage(ctx, image, nil); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("tmpfs", func(t *testing.T) { testSecretsDocker(ctx, t, be, cli, image, true) })
	t.Run("shm", func(t *testing.T) { testSecretsDocker(ctx, t, be, cli, image, false) })
}

func testSecretsDocker(ctx context.Context, t *testing.T, be backend.Backend, cli *client.Client, image string, tmpfs bool) {
	spec := backend.Spec{
		Name: "knoll-secrets-it-" + strings.ToLower(rand.Text()[:8]), Image: image,
		Entrypoint: []string{"/bin/sh", "-c", keepAlive}, Cmd: []string{}, Init: true,
		Runtime: os.Getenv("KNOLL_TEST_RUNTIME"), Labels: map[string]string{"knoll.secrets-it": "1"},
	}
	if tmpfs {
		spec.Tmpfs = map[string]string{secretsTmpfs: secretsTmpfsOpts}
	}
	id, err := be.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Remove(context.Background(), id)
	if err := be.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	sh := func(user, script string) string {
		t.Helper()
		var out, errb bytes.Buffer
		res, err := be.Exec(ctx, id, backend.ExecOptions{Cmd: []string{"/bin/sh", "-c", script}, User: user, Stdout: &out, Stderr: &errb, Timeout: time.Minute})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%s: exit %d %v: %s", script, res.ExitCode, err, errb.String())
		}
		return out.String()
	}
	sh("0", "id -u knoll >/dev/null 2>&1 || useradd -m knoll 2>/dev/null || adduser -D knoll")

	envVal, fileVal := []byte(testSecret), []byte(testFileVal)
	vals := []model.ResolvedSecret{
		{Ref: model.SecretRef{Secret: "db", Env: "DB_PASSWORD"}, Version: 1, Value: envVal},
		{Ref: model.SecretRef{Secret: "tls", File: "tls.key"}, Version: 1, Value: fileVal},
	}
	rec := store.Record{Den: model.Den{ID: "0123456789ab", Secrets: secretRefs()}, ContainerID: id, Managed: true}
	r := &Runner{}
	if err := r.injectSecrets(ctx, be, rec, vals); err != nil {
		t.Fatal(err)
	}
	// A second injection replaces the files (a restart of the node).
	if err := r.injectSecrets(ctx, be, rec, vals); err != nil {
		t.Fatal(err)
	}
	wipeSecrets(vals)

	mounts := sh("0", "cat /proc/mounts")
	t.Logf("mounts with knoll or shm:\n%s", grepLines(mounts, "knoll", "shm"))
	onTmpfs := false
	for _, l := range strings.Split(mounts, "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[1] == "/run/knoll" && f[2] == "tmpfs" {
			onTmpfs = true
		}
	}
	if onTmpfs != tmpfs {
		t.Fatalf("/run/knoll on tmpfs: %v, want %v", onTmpfs, tmpfs)
	}
	stat := sh("0", "stat -L -c '%U %a %n' /run/knoll/secrets /run/knoll/secrets/tls.key /run/knoll/secrets.env")
	want := "knoll 500 /run/knoll/secrets\nknoll 400 /run/knoll/secrets/tls.key\nknoll 400 /run/knoll/secrets.env\n"
	if stat != want {
		t.Fatalf("stat:\n%s\nwant:\n%s", stat, want)
	}
	if !tmpfs {
		if l := sh("0", "readlink /run/knoll/secrets /run/knoll/secrets.env"); l != "/dev/shm/knoll-secrets\n/dev/shm/knoll-secrets.env\n" {
			t.Fatalf("links %q", l)
		}
	}
	if got := sh("knoll", `bash -lc 'printf %s "$DB_PASSWORD"'`); got != testSecret {
		t.Fatalf("bash -l env: %q", got)
	}
	if got := sh("knoll", "cat /run/knoll/secrets/tls.key"); got != testFileVal {
		t.Fatalf("file: %q", got)
	}
	if got := sh("0", "ls -A /run/knoll/secrets"); got != "tls.key\n" {
		t.Fatalf("secrets folder: %q", got)
	}
	if n := sh("0", "grep -c '# knoll-secrets' /etc/bash.bashrc || true"); strings.TrimSpace(n) != "1" {
		t.Fatalf("bash.bashrc hook lines: %q", n)
	}

	ins, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertNoValue(t, "docker inspect", ins.Raw)
	t.Logf("docker inspect: HostConfig.Tmpfs=%v, %d exec ids", ins.Container.HostConfig.Tmpfs, len(ins.Container.ExecIDs))
	for _, eid := range ins.Container.ExecIDs {
		if raw := rawExecInspect(ctx, cli, eid); raw != nil {
			assertNoValue(t, "exec inspect", raw)
		}
	}
}

// rawExecInspect returns the JSON of GET /exec/{id}/json (the client type
// drops ProcessConfig). Nil when the engine is not on a unix socket.
func rawExecInspect(ctx context.Context, cli *client.Client, id string) []byte {
	sock, ok := strings.CutPrefix(cli.DaemonHost(), "unix://")
	if !ok {
		return nil
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	version := ""
	if v := cli.ClientVersion(); v != "" {
		version = "/v" + v
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+version+"/exec/"+id+"/json", nil)
	if err != nil {
		return nil
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return data
}

// grepLines returns the lines of s that contain one of words.
func grepLines(s string, words ...string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		for _, w := range words {
			if strings.Contains(l, w) {
				out = append(out, l)
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
