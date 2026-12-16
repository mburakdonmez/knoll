package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeDocker logs each call to $FAKE_DOCKER_LOG and keeps the knoll.builder label of the one image in $FAKE_DOCKER_LABEL.
const fakeDocker = `#!/bin/bash
echo "$*" >>"$FAKE_DOCKER_LOG"
case "$1" in
image) [ -f "$FAKE_DOCKER_LABEL" ] || { echo "No such image" >&2; exit 1; }; cat "$FAKE_DOCKER_LABEL" ;;
build)
	cat >/dev/null
	for a in "$@"; do case "$a" in knoll.builder=*) printf '%s\n' "${a#knoll.builder=}" >"$FAKE_DOCKER_LABEL" ;; esac; done
	echo sha256:0 ;;
esac
`

// TestLinuxBuilderImage: package-linux-container.sh builds the builder image only when it is missing, when the
// Dockerfile or the Go version changed, or when KNOLL_REBUILD_BUILDER=1. A build needs the registry.
func TestLinuxBuilderImage(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the release scripts run on macOS and Linux")
	}
	repo, bin, state := t.TempDir(), t.TempDir(), t.TempDir()
	for _, f := range []string{"lib.sh", "package-linux-container.sh", "linux-builder.Dockerfile"} {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(repo, "scripts", f), string(body))
	}
	write(t, filepath.Join(repo, "internal/web/dist/index.html"), "<html></html>\n")
	write(t, filepath.Join(bin, "docker"), fakeDocker)
	write(t, filepath.Join(bin, "go"), "#!/bin/sh\n[ \"$1 $2\" = \"env GOVERSION\" ] && echo \"${FAKE_GO_VERSION}\"\n")
	for _, f := range []string{"docker", "go"} {
		if err := os.Chmod(filepath.Join(bin, f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "test")

	dockerLog, label := filepath.Join(state, "docker.log"), filepath.Join(state, "label")
	builds := 0
	// run runs the script and reports whether it built the image.
	run := func(goVersion string, env ...string) bool {
		t.Helper()
		cmd := exec.Command("bash", "scripts/package-linux-container.sh")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "HOME="+state, "KNOLL_LINUX_HOST=",
			"DIST="+filepath.Join(state, "dist"), "VERSION=v0.0.0-test", "UPDATETEST=0", "KNOLL_REBUILD_BUILDER=",
			"FAKE_DOCKER_LOG="+dockerLog, "FAKE_DOCKER_LABEL="+label, "FAKE_GO_VERSION="+goVersion)
		cmd.Env = append(cmd.Env, env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("package-linux-container.sh: %v\n%s", err, out)
		}
		body, _ := os.ReadFile(dockerLog)
		n := strings.Count(string(body), "\nbuild ")
		if strings.HasPrefix(string(body), "build ") {
			n++
		}
		built := n > builds
		builds = n
		return built
	}

	if !run("go1.99.0") {
		t.Fatal("no image: want a build")
	}
	if run("go1.99.0") {
		t.Fatal("image with the same Dockerfile and Go version: want no build")
	}
	if !run("go1.99.1") {
		t.Fatal("other Go version: want a build")
	}
	if !run("go1.99.1", "KNOLL_REBUILD_BUILDER=1") {
		t.Fatal("KNOLL_REBUILD_BUILDER=1: want a build")
	}
	write(t, filepath.Join(repo, "scripts", "linux-builder.Dockerfile"), "FROM ubuntu:24.04\n")
	if !run("go1.99.1") {
		t.Fatal("other Dockerfile: want a build")
	}
	write(t, label, "something else\n")
	if !run("go1.99.1") {
		t.Fatal("other label: want a build")
	}
	if run("go1.99.1") {
		t.Fatal("second run: want no build")
	}
}
