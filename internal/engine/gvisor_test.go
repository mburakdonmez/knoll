package engine

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// gvEnv is a GVisorEnv in a temp home. Run records each call; vm, when set, runs the sh -c
// script of a VM shell command on this machine with /etc/docker mapped to vmEtc.
type gvEnv struct {
	*GVisorEnv
	mu    sync.Mutex
	calls []string
	vmEtc string
}

func newGVEnv(t *testing.T, goos string) *gvEnv {
	t.Helper()
	home := t.TempDir()
	e := &gvEnv{vmEtc: filepath.Join(home, "vm-etc-docker")}
	e.GVisorEnv = &GVisorEnv{
		Home: filepath.Join(home, ".knoll"), UserHome: home, GOOS: goos, Proc: filepath.Join(home, "proc"),
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Run: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			e.mu.Lock()
			e.calls = append(e.calls, filepath.Base(name)+" "+strings.Join(args, " "))
			e.mu.Unlock()
			if i := indexOf(args, "-c"); i >= 0 && args[i-1] == "sh" {
				script := strings.ReplaceAll(args[i+1], "/etc/docker", e.vmEtc)
				cmd := exec.CommandContext(ctx, "sh", "-c", script)
				if stdin != nil {
					cmd.Stdin = strings.NewReader(string(stdin))
				}
				return cmd.CombinedOutput()
			}
			return nil, nil
		},
		Download: func(context.Context, string, *Tracker, string) (string, error) {
			return "", errors.New("no download in tests")
		},
		DownloadSize: func(string) int64 { return 1000 },
	}
	return e
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func (e *gvEnv) called(prefix string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// gvisorTarball writes a fake gVisor release tarball.
func gvisorTarball(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gvisor.tgz")
	writeTgz(t, p, []entry{
		{name: "runsc", body: "#!/bin/sh\n", typ: tar.TypeReg},
		{name: "gvisor-bin/", typ: tar.TypeDir},
		{name: "gvisor-bin/helper", body: "x", typ: tar.TypeReg},
		{name: "containerd-shim-runsc-v1", body: "x", typ: tar.TypeReg},
	})
	return p
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return m
}

func orbFacts(home string) DockerFacts {
	return DockerFacts{Host: "unix://" + filepath.Join(home, ".orbstack", "run", "docker.sock"), OperatingSystem: "OrbStack", Arch: "arm64"}
}

func TestOrbStackConfigKeepsUserKeysAndRemovesOnlyOurs(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	d := DetectGVisor(ctx, e.GVisorEnv, orbFacts(e.UserHome))
	if d == nil || d.Flavor() != model.GVisorOrbStack || d.Problem() != "" {
		t.Fatalf("driver = %#v", d)
	}
	cfg := filepath.Join(e.UserHome, ".orbstack", "config", "docker.json")
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	orig := `{"debug": true, "runtimes": {"kata": {"path": "/opt/kata"}}}`
	os.WriteFile(cfg, []byte(orig), 0o600)

	runsc, err := d.Install(ctx, gvisorTarball(t), "20261019.0")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(e.UserHome, ".orbstack", "knoll-gvisor", "20261019.0", "runsc")
	if runsc != want {
		t.Fatalf("runsc = %s, want %s", runsc, want)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(want), "gvisor-bin", "helper")); err != nil {
		t.Fatal("gvisor-bin not unpacked")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(want), "containerd-shim-runsc-v1")); err == nil {
		t.Fatal("the shim is not needed")
	}
	restore, changed, err := ConfigureGVisor(ctx, d, runsc)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	m := readJSON(t, cfg)
	rts := m["runtimes"].(map[string]any)
	if m["debug"] != true || rts["kata"] == nil {
		t.Fatalf("user keys lost: %v", m)
	}
	rs := rts["runsc"].(map[string]any)
	if rs["path"] != runsc || len(rs["runtimeArgs"].([]any)) != 3 {
		t.Fatalf("runsc = %v", rs)
	}
	if b, _ := os.ReadFile(cfg + ".bak-knoll"); string(b) != orig {
		t.Fatalf("backup = %q", b)
	}
	st, err := ReadGVisorConfig(ctx, d)
	if err != nil || !st.Ours || st.Version != "20261019.0" {
		t.Fatalf("state = %+v, %v", st, err)
	}
	// Idempotent: the same entry changes nothing.
	if _, changed, err := ConfigureGVisor(ctx, d, runsc); err != nil || changed {
		t.Fatalf("second configure changed=%v err=%v", changed, err)
	}
	if err := restore(ctx); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfg); string(b) != orig {
		t.Fatalf("restore = %q", b)
	}
	ConfigureGVisor(ctx, d, runsc)
	if _, changed, err := UnconfigureGVisor(ctx, d); err != nil || !changed {
		t.Fatal(changed, err)
	}
	m = readJSON(t, cfg)
	rts = m["runtimes"].(map[string]any)
	if rts["runsc"] != nil || rts["kata"] == nil || m["debug"] != true {
		t.Fatalf("after remove: %v", m)
	}
	if _, changed, _ := UnconfigureGVisor(ctx, d); changed {
		t.Fatal("a second remove changed the file")
	}
	if err := d.Prune(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.UserHome, ".orbstack", "knoll-gvisor")); !os.IsNotExist(err) {
		t.Fatal("prune left the folder")
	}
}

func TestGVisorLeavesTheRunscOfTheUser(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	d := DetectGVisor(ctx, e.GVisorEnv, orbFacts(e.UserHome))
	cfg := filepath.Join(e.UserHome, ".orbstack", "config", "docker.json")
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	orig := `{"runtimes":{"runsc":{"path":"/Users/me/runsc/runsc"}}}`
	os.WriteFile(cfg, []byte(orig), 0o600)
	st, _ := ReadGVisorConfig(ctx, d)
	if !st.Present || st.Ours {
		t.Fatalf("state = %+v", st)
	}
	if _, _, err := UnconfigureGVisor(ctx, d); err == nil {
		t.Fatal("removed the runsc of the user")
	}
	if _, _, err := ConfigureGVisor(ctx, d, filepath.Join(e.UserHome, ".orbstack", "knoll-gvisor", "1", "runsc")); err == nil {
		t.Fatal("replaced the runsc of the user")
	}
	if b, _ := os.ReadFile(cfg); string(b) != orig {
		t.Fatalf("file changed: %s", b)
	}
}

func TestOrbStackWithoutOrbctl(t *testing.T) {
	e := newGVEnv(t, "darwin")
	e.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	d := DetectGVisor(context.Background(), e.GVisorEnv, orbFacts(e.UserHome))
	if !strings.Contains(d.Problem(), "orbctl") {
		t.Fatalf("problem = %q", d.Problem())
	}
	if err := d.Restart(context.Background()); err == nil {
		t.Fatal("restart without orbctl")
	}
	// orbctl in ~/.orbstack/bin is found.
	bin := filepath.Join(e.UserHome, ".orbstack", "bin", "orbctl")
	os.MkdirAll(filepath.Dir(bin), 0o755)
	os.WriteFile(bin, []byte("x"), 0o755)
	d = DetectGVisor(context.Background(), e.GVisorEnv, orbFacts(e.UserHome))
	if d.Problem() != "" {
		t.Fatal(d.Problem())
	}
	d.Restart(context.Background())
	if !e.called("orbctl restart docker") {
		t.Fatalf("calls = %v", e.calls)
	}
}

// The macOS app starts from launchd without /usr/local/bin on its PATH: the docker CLI of Docker
// Desktop is still found, in ~/.docker/bin (or in Docker.app).
func TestDockerDesktopWithoutDockerOnPath(t *testing.T) {
	e := newGVEnv(t, "darwin")
	e.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	facts := DockerFacts{Host: "unix://" + e.UserHome + "/.docker/run/docker.sock", OperatingSystem: "Docker Desktop", Arch: "arm64"}
	bin := filepath.Join(e.UserHome, ".docker", "bin", "docker")
	os.MkdirAll(filepath.Dir(bin), 0o755)
	os.WriteFile(bin, []byte("x"), 0o755)
	d := DetectGVisor(context.Background(), e.GVisorEnv, facts)
	if d.Problem() != "" {
		t.Fatal(d.Problem())
	}
	if err := d.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := e.calls[len(e.calls)-1]; got != "docker desktop restart" {
		t.Fatalf("restart ran %q", got)
	}
}

func TestDetectGVisorFlavors(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	h := e.UserHome
	tests := []struct {
		name    string
		goos    string
		f       DockerFacts
		flavor  string
		problem string
	}{
		{"orbstack", "darwin", orbFacts(h), model.GVisorOrbStack, ""},
		{"desktop mac", "darwin", DockerFacts{Host: "unix://" + h + "/.docker/run/docker.sock", OperatingSystem: "Docker Desktop", Arch: "arm64"}, model.GVisorDockerDesktop, ""},
		{"desktop windows hyper-v", "windows", DockerFacts{Host: "npipe:////./pipe/docker_engine", OperatingSystem: "Docker Desktop", KernelVersion: "6.10.14-linuxkit", Arch: "amd64"}, model.GVisorDockerDesktop, "Hyper-V"},
		{"desktop linux", "linux", DockerFacts{Host: "unix://" + h + "/.docker/desktop/docker.sock", OperatingSystem: "Docker Desktop", Arch: "amd64"}, model.GVisorDockerDesktop, "no tested way"},
		{"colima", "darwin", DockerFacts{Host: "unix://" + h + "/.colima/work/docker.sock", OperatingSystem: "Ubuntu 24.04", Arch: "arm64"}, model.GVisorColima, ""},
		{"rancher", "darwin", DockerFacts{Host: "unix://" + h + "/.rd/docker.sock", OperatingSystem: "Alpine Linux", Arch: "arm64"}, model.GVisorRancherDesktop, ""},
		{"lima rootful", "darwin", DockerFacts{Host: "unix://" + h + "/.lima/docker/sock/docker.sock", OperatingSystem: "Ubuntu", Arch: "arm64"}, model.GVisorLima, ""},
		{"lima rootless", "darwin", DockerFacts{Host: "unix://" + h + "/.lima/docker/sock/docker.sock", OperatingSystem: "Ubuntu", Arch: "arm64", Rootless: true}, model.GVisorLima, "rootless"},
		{"unknown arch", "darwin", DockerFacts{Host: "unix://" + h + "/.colima/default/docker.sock", Arch: "riscv64"}, model.GVisorColima, "architecture"},
		{"tcp", "darwin", DockerFacts{Host: "tcp://10.0.0.2:2376", OperatingSystem: "Ubuntu", Arch: "amd64"}, "", ""},
	}
	for _, tt := range tests {
		e.GOOS = tt.goos
		d := DetectGVisor(ctx, e.GVisorEnv, tt.f)
		if tt.flavor == "" {
			if d != nil {
				t.Errorf("%s: driver %s, want none", tt.name, d.Flavor())
			}
			continue
		}
		if d == nil || d.Flavor() != tt.flavor {
			t.Errorf("%s: driver %v, want %s", tt.name, d, tt.flavor)
			continue
		}
		if tt.problem == "" && d.Problem() != "" || !strings.Contains(d.Problem(), tt.problem) {
			t.Errorf("%s: problem %q, want %q", tt.name, d.Problem(), tt.problem)
		}
	}
}

func TestDesktopPathsInTheVM(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix://" + e.UserHome + "/.docker/run/docker.sock", OperatingSystem: "Docker Desktop", Arch: "arm64"})
	runsc, err := d.Install(ctx, gvisorTarball(t), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if want := "/host_mnt" + filepath.Join(e.UserHome, ".docker", "knoll-gvisor", "r1", "runsc"); runsc != want {
		t.Fatalf("runsc = %s, want %s", runsc, want)
	}
	if rel, ok := d.Owns(runsc); !ok || rel != "r1" {
		t.Fatal("does not own its runsc")
	}
	if d.ConfigPath() != filepath.Join(e.UserHome, ".docker", "daemon.json") {
		t.Fatal(d.ConfigPath())
	}
	d.Restart(ctx)
	if !e.called("docker desktop restart") {
		t.Fatalf("calls = %v", e.calls)
	}

	if got := windowsToVM(`C:\Users\me\.docker\knoll-gvisor\r1\runsc`); got != "/mnt/host/c/Users/me/.docker/knoll-gvisor/r1/runsc" {
		t.Fatal(got)
	}
	if got := wslToVM("/mnt/c/Users/me/.docker/knoll-gvisor/r1/runsc"); got != "/mnt/host/c/Users/me/.docker/knoll-gvisor/r1/runsc" {
		t.Fatal(got)
	}

	// A WSL distribution with the WSL 2 backend: the Windows home folder holds the config and runsc.
	w := newGVEnv(t, "linux")
	w.Getenv = func(k string) string { return map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}[k] }
	w.Run = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		// cmd.exe can come as an absolute path: a service or ssh session has no Windows PATH.
		switch filepath.Base(name) {
		case "cmd.exe":
			return []byte("C:\\Users\\me\r\n"), nil
		case "wslpath":
			return []byte("/mnt/c/Users/me\n"), nil
		}
		return nil, nil
	}
	d = DetectGVisor(ctx, w.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", OperatingSystem: "Docker Desktop", KernelVersion: "6.6.87.2-microsoft-standard-WSL2", Arch: "amd64"})
	if d == nil || d.Problem() != "" || d.ConfigPath() != "/mnt/c/Users/me/.docker/daemon.json" {
		t.Fatalf("wsl driver = %#v", d)
	}
	if rel, ok := d.Owns("/mnt/host/c/Users/me/.docker/knoll-gvisor/r2/runsc"); !ok || rel != "r2" {
		t.Fatal("WSL path not owned")
	}
}

// cmd.exe started from a folder of the WSL distribution (the folder of knoll serve) writes a UNC warning
// before the answer. The real run on a WSL test machine failed with "unexpected USERPROFILE" because of it.
func TestDesktopWSLHomeSkipsTheUNCWarning(t *testing.T) {
	w := newGVEnv(t, "linux")
	w.Getenv = func(k string) string { return map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}[k] }
	w.Run = func(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
		switch filepath.Base(name) {
		case "cmd.exe":
			return []byte("'\\\\wsl.localhost\\Ubuntu\\home\\me\\knoll-dev'\r\n" +
				"CMD.EXE was started with the above path as the current directory.\r\n" +
				"UNC paths are not supported.  Defaulting to Windows directory.\r\n" +
				"C:\\Users\\me\r\n"), nil
		case "wslpath":
			if len(args) != 2 || args[1] != `C:\Users\me` {
				return nil, errors.New("wslpath got " + strings.Join(args, " "))
			}
			return []byte("/mnt/c/Users/me\n"), nil
		}
		return nil, nil
	}
	d := DetectGVisor(context.Background(), w.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", OperatingSystem: "Docker Desktop", KernelVersion: "6.18.58.1-microsoft-standard-WSL2", Arch: "amd64"})
	if d == nil || d.Problem() != "" || d.ConfigPath() != "/mnt/c/Users/me/.docker/daemon.json" {
		t.Fatalf("wsl driver = %#v", d)
	}
}

// The real run on a WSL test machine: WSL interop stopped to answer in the ssh session (cmd.exe timed out), and the
// docker desktop restart of the distribution quit Docker Desktop, then failed to start a Linux backend.
func TestDesktopWSLWithoutInterop(t *testing.T) {
	ctx := context.Background()
	w := newGVEnv(t, "linux")
	w.Getenv = func(k string) string { return map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}[k] }
	os.MkdirAll(filepath.Join(w.UserHome, ".docker"), 0o755)
	os.Symlink("/mnt/c/Users/me/.docker/contexts", filepath.Join(w.UserHome, ".docker", "contexts"))
	run := w.Run
	w.Run = func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
		if filepath.Base(name) == "cmd.exe" {
			return []byte("<3>WSL ERROR: UtilAcceptVsock:281: accept4 failed 110\n"), errors.New("exit status 1")
		}
		return run(ctx, stdin, name, args...)
	}
	d := DetectGVisor(ctx, w.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", OperatingSystem: "Docker Desktop", KernelVersion: "6.18.58.1-microsoft-standard-WSL2", Arch: "amd64"})
	if d == nil || d.Problem() != "" || d.ConfigPath() != "/mnt/c/Users/me/.docker/daemon.json" {
		t.Fatalf("wsl driver = %#v", d)
	}
	if w.called("cmd.exe") {
		t.Fatal("asked cmd.exe although the link names the folder")
	}
	if err := d.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if !w.called("docker.exe desktop restart") || w.called("docker desktop") {
		t.Fatalf("restart must use docker.exe of Windows: calls = %v", w.calls)
	}
}

// fakeProc writes a dockerd process to a fake /proc.
func fakeProc(t *testing.T, proc, pid string, args []string, cgroup string) {
	t.Helper()
	dir := filepath.Join(proc, pid)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "comm"), []byte(filepath.Base(args[0])+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644)
	os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o644)
}

func TestLinuxDockerFindsItsDockerd(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "linux")
	root := &fakeGVisorRoot{}
	e.Root = root
	cfg := filepath.Join(e.UserHome, "etc", "docker-gvisor", "daemon.json")
	os.MkdirAll(filepath.Dir(cfg), 0o755)
	os.WriteFile(cfg, []byte(`{"hosts":["unix:///run/docker-gvisor.sock"],"bridge":"dgv0"}`), 0o644)
	fakeProc(t, e.Proc, "876", []string{"/opt/docker-gvisor/bin/dockerd", "--config-file", cfg}, "0::/system.slice/docker-gvisor.service\n")
	fakeProc(t, e.Proc, "900", []string{"/usr/bin/dockerd", "-H", "fd://", "--containerd=/run/containerd/containerd.sock"}, "0::/system.slice/docker.service\n")
	fakeProc(t, e.Proc, "950", []string{"/usr/bin/containerd"}, "0::/system.slice/containerd.service\n")

	d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker-gvisor.sock", OperatingSystem: "Ubuntu 24.04.3 LTS", Arch: "amd64"})
	if d == nil || d.Flavor() != model.GVisorLinux || d.ConfigPath() != cfg || d.Problem() != "" {
		t.Fatalf("driver = %#v", d)
	}
	runsc := linuxGVisorDir + "/20261019.0/runsc"
	if _, _, err := ConfigureGVisor(AllowRoot(ctx), d, runsc); err != nil {
		t.Fatal(err)
	}
	m := readJSON(t, cfg)
	if m["bridge"] != "dgv0" || m["runtimes"].(map[string]any)["runsc"].(map[string]any)["path"] != runsc {
		t.Fatalf("config = %v", m)
	}
	if _, err := os.Stat(cfg + ".bak-knoll"); err != nil {
		t.Fatal("no backup")
	}
	if err := d.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if last := root.calls[len(root.calls)-1]; last != "restart docker-gvisor.service" {
		t.Fatalf("restart = %q", last)
	}
	tarball := gvisorTarball(t)
	if _, err := d.Install(ctx, tarball, "20261019.0"); err != nil {
		t.Fatal(err)
	}
	if last := root.calls[len(root.calls)-1]; last != "install "+tarball+" 20261019.0" {
		t.Fatalf("install = %q", last)
	}

	// The default dockerd (fd:// of docker.socket) is another engine with its own config.
	d = DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", Arch: "amd64"})
	if d == nil || d.ConfigPath() != "/etc/docker/daemon.json" {
		t.Fatalf("default dockerd: %#v", d)
	}
	// Rootless, a user unit, no unit, no root: problems.
	if d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", Arch: "amd64", Rootless: true}); !strings.Contains(d.Problem(), "rootless") {
		t.Fatal(d.Problem())
	}
	fakeProc(t, e.Proc, "1000", []string{"dockerd", "-H", "unix:///tmp/manual.sock"}, "0::/user.slice/user-1000.slice/session-3.scope\n")
	if d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///tmp/manual.sock", Arch: "amd64"}); !strings.Contains(d.Problem(), "systemd") {
		t.Fatal(d.Problem())
	}
	e.Root = nil
	if d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///var/run/docker.sock", Arch: "amd64"}); !strings.Contains(d.Problem(), "root") {
		t.Fatal(d.Problem())
	}
	if d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix:///run/other.sock", Arch: "amd64"}); d != nil {
		t.Fatal("a driver for a socket of no local dockerd")
	}
}

func TestColimaYAMLKeepsTheRest(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	yml := filepath.Join(e.UserHome, ".colima", "default", "colima.yaml")
	os.MkdirAll(filepath.Dir(yml), 0o755)
	orig := "# Number of CPUs\ncpu: 2\ndocker:\n  features:\n    buildkit: true\nmemory: 4\n"
	os.WriteFile(yml, []byte(orig), 0o644)
	d := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix://" + e.UserHome + "/.colima/default/docker.sock", Arch: "arm64"})
	runsc := filepath.Join(e.UserHome, ".colima", "knoll-gvisor", "r1", "runsc")
	restore, _, err := ConfigureGVisor(ctx, d, runsc)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(yml)
	s := string(b)
	for _, want := range []string{"# Number of CPUs", "cpu: 2", "memory: 4", "buildkit: true", "runsc:", "path: " + runsc, "--overlay2=none"} {
		if !strings.Contains(s, want) {
			t.Fatalf("colima.yaml lacks %q:\n%s", want, s)
		}
	}
	if st, _ := ReadGVisorConfig(ctx, d); !st.Ours || st.Version != "r1" {
		t.Fatalf("state = %+v", st)
	}
	if err := restore(ctx); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(yml)
	if strings.Contains(string(b), "runsc") || !strings.Contains(string(b), "buildkit: true") {
		t.Fatalf("restore:\n%s", b)
	}
	d.Restart(ctx)
	if !e.called("colima restart default") {
		t.Fatal(e.calls)
	}
}

func TestLimaAndRancherWriteInTheVM(t *testing.T) {
	ctx := context.Background()
	e := newGVEnv(t, "darwin")
	os.MkdirAll(e.vmEtc, 0o755)
	os.WriteFile(filepath.Join(e.vmEtc, "daemon.json"), []byte(`{"features":{"containerd-snapshotter":true}}`), 0o644)

	l := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix://" + e.UserHome + "/.lima/docker/sock/docker.sock", Arch: "arm64"})
	runsc := filepath.Join(e.UserHome, ".lima", "knoll-gvisor", "r1", "runsc")
	if _, _, err := ConfigureGVisor(ctx, l, runsc); err != nil {
		t.Fatal(err)
	}
	m := readJSON(t, filepath.Join(e.vmEtc, "daemon.json"))
	if m["features"] == nil || m["runtimes"] == nil {
		t.Fatalf("vm daemon.json = %v", m)
	}
	if _, err := os.Stat(filepath.Join(e.vmEtc, "daemon.json.bak-knoll")); err != nil {
		t.Fatal("no backup in the VM")
	}
	l.Restart(ctx)
	if !e.called("limactl shell --workdir / docker sudo sh -c systemctl restart docker") {
		t.Fatal(e.calls)
	}
	if _, _, err := UnconfigureGVisor(ctx, l); err != nil {
		t.Fatal(err)
	}

	r := DetectGVisor(ctx, e.GVisorEnv, DockerFacts{Host: "unix://" + e.UserHome + "/.rd/docker.sock", Arch: "arm64"})
	override := filepath.Join(e.UserHome, "Library", "Application Support", "rancher-desktop", "lima", "_config", "override.yaml")
	os.MkdirAll(filepath.Dir(override), 0o755)
	os.WriteFile(override, []byte("provision:\n- mode: user\n  script: echo hi\n"), 0o644)
	rsc := filepath.Join(e.UserHome, ".rd", "knoll-gvisor", "r1", "runsc")
	if _, _, err := ConfigureGVisor(ctx, r, rsc); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(override)
	if !strings.Contains(string(b), rancherMark) || !strings.Contains(string(b), rsc) || !strings.Contains(string(b), "echo hi") {
		t.Fatalf("override.yaml:\n%s", b)
	}
	if _, _, err := UnconfigureGVisor(ctx, r); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(override)
	if strings.Contains(string(b), rancherMark) || !strings.Contains(string(b), "echo hi") {
		t.Fatalf("override.yaml after remove:\n%s", b)
	}
	r.Restart(ctx)
	if !e.called("rdctl shell sudo sh -c rc-service docker restart") {
		t.Fatal(e.calls)
	}
}

// fakeGVisorRoot does the root steps of the Docker Engine driver on the files of the test, and records them.
type fakeGVisorRoot struct{ calls []string }

func (f *fakeGVisorRoot) ReadConfig(_ context.Context, path string) ([]byte, bool, error) {
	f.calls = append(f.calls, "read "+path)
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func (f *fakeGVisorRoot) WriteConfig(_ context.Context, path string, data []byte, backup bool) error {
	f.calls = append(f.calls, "write "+path)
	if backup {
		if b, err := os.ReadFile(path); err == nil {
			os.WriteFile(path+".bak-knoll", b, 0o644)
		}
	}
	if data == nil {
		return os.Remove(path)
	}
	return os.WriteFile(path, data, 0o644)
}

func (f *fakeGVisorRoot) InstallRunsc(_ context.Context, tarball, release string) (string, error) {
	f.calls = append(f.calls, "install "+tarball+" "+release)
	return linuxGVisorDir + "/" + release + "/runsc", nil
}

func (f *fakeGVisorRoot) PruneRunsc(_ context.Context, keep string) error {
	f.calls = append(f.calls, "prune "+keep)
	return nil
}

func (f *fakeGVisorRoot) RestartUnit(_ context.Context, unit string) error {
	f.calls = append(f.calls, "restart "+unit)
	return nil
}
