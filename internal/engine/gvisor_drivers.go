package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// DetectGVisor returns the driver of the Docker engine with facts f, or nil
// when Knoll has no way to add gVisor to that kind of engine.
func DetectGVisor(ctx context.Context, env *GVisorEnv, f DockerFacts) GVisorDriver {
	if env == nil {
		return nil
	}
	arch := GVisorArch(f.Arch)
	sock, unix := strings.CutPrefix(f.Host, "unix://")
	home := env.UserHome
	under := func(dir string) (string, bool) {
		rest, ok := strings.CutPrefix(sock, filepath.Join(home, dir)+"/")
		return rest, ok && unix && home != ""
	}
	switch {
	case f.OperatingSystem == "OrbStack" && env.GOOS == "darwin" && unix:
		return newOrbStack(env, arch)
	case strings.HasPrefix(f.OperatingSystem, "Docker Desktop") || hasLabelPrefix(f.Labels, "com.docker.desktop.address="):
		return newDesktop(ctx, env, f, arch)
	}
	if rest, ok := under(".colima"); ok {
		profile, _, _ := strings.Cut(rest, "/")
		return newColima(env, profile, arch)
	}
	if _, ok := under(".rd"); ok {
		return newRancher(env, arch)
	}
	if rest, ok := under(".lima"); ok {
		inst, _, _ := strings.Cut(rest, "/")
		return newLima(env, inst, arch, f.Rootless)
	}
	if env.GOOS == "linux" && unix {
		if l := newLinuxDocker(env, sock, arch, f.Rootless); l != nil {
			return l
		}
	}
	return nil
}

func hasLabelPrefix(labels []string, prefix string) bool {
	for _, l := range labels {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// base holds what every driver shares.
type base struct {
	env     *GVisorEnv
	flavor  string
	name    string
	config  string
	arch    string
	problem string
}

func (b *base) Flavor() string     { return b.flavor }
func (b *base) Name() string       { return b.name }
func (b *base) ConfigPath() string { return b.config }
func (b *base) Arch() string       { return b.arch }
func (b *base) Problem() string {
	if b.problem == "" && b.arch == "" {
		return "gVisor has no build for the architecture of this Docker engine."
	}
	return b.problem
}

// --- OrbStack (macOS): ~/.orbstack/config/docker.json, runsc in ~/.orbstack/knoll-gvisor, orbctl restart docker.

type orbStack struct {
	base
	dir    hostDir
	file   hostFile
	orbctl string
}

func newOrbStack(env *GVisorEnv, arch string) *orbStack {
	o := &orbStack{
		base: base{env: env, flavor: model.GVisorOrbStack, name: "OrbStack", arch: arch,
			config: filepath.Join(env.UserHome, ".orbstack", "config", "docker.json")},
		dir: hostDir{dir: filepath.Join(env.UserHome, ".orbstack", "knoll-gvisor")},
	}
	o.file = hostFile{path: o.config}
	var err error
	o.orbctl, err = env.findTool("orbctl",
		filepath.Join(env.UserHome, ".orbstack", "bin", "orbctl"),
		"/Applications/OrbStack.app/Contents/MacOS/bin/orbctl")
	if err != nil {
		o.problem = "Knoll cannot find orbctl (not on PATH, not in ~/.orbstack/bin, not in OrbStack.app). Start OrbStack once, then try again."
	}
	return o
}

func (o *orbStack) ReadConfig(context.Context) ([]byte, error) { return o.file.read() }
func (o *orbStack) WriteConfig(_ context.Context, data []byte, backup bool) error {
	return o.file.write(data, backup)
}
func (o *orbStack) Install(_ context.Context, tarball, release string) (string, error) {
	return o.dir.install(tarball, release)
}
func (o *orbStack) Owns(runsc string) (string, bool)           { return o.dir.owns(runsc) }
func (o *orbStack) Prune(_ context.Context, keep string) error { return o.dir.prune(keep) }
func (o *orbStack) Restart(ctx context.Context) error {
	if o.orbctl == "" {
		return errors.New(o.problem)
	}
	_, err := o.env.runTool(ctx, nil, o.orbctl, "restart", "docker")
	return err
}

// --- Docker Desktop: ~/.docker/daemon.json of the user (Docker Desktop reads it at its start),
// runsc in ~/.docker/knoll-gvisor, docker desktop restart. The VM sees the host folder at another path.

type desktop struct {
	base
	dir    hostDir
	file   hostFile
	docker string
}

// wslDockerExe is the docker.exe of a default Docker Desktop install, as a WSL path. A service or ssh session
// has no Windows PATH.
const wslDockerExe = "/mnt/c/Program Files/Docker/Docker/resources/bin/docker.exe"

func newDesktop(ctx context.Context, env *GVisorEnv, f DockerFacts, arch string) *desktop {
	d := &desktop{base: base{env: env, flavor: model.GVisorDockerDesktop, name: "Docker Desktop", arch: arch}}
	home := env.UserHome
	wsl := strings.Contains(strings.ToLower(f.KernelVersion), "microsoft") // the WSL2 backend
	switch {
	case env.GOOS == "darwin":
		// The Docker Desktop VM sees the shared folders of the Mac under /host_mnt.
		d.dir = hostDir{dir: filepath.Join(home, ".docker", "knoll-gvisor"), vm: func(p string) string { return "/host_mnt" + p }}
	case env.GOOS == "windows" && wsl:
		d.dir = hostDir{dir: filepath.Join(home, ".docker", "knoll-gvisor"), vm: windowsToVM}
	case env.GOOS == "linux" && isWSL(env):
		win, err := windowsHome(ctx, env)
		if err != nil {
			d.problem = "Knoll cannot find your Windows user folder: " + err.Error()
			return d
		}
		home = win
		d.dir = hostDir{dir: path.Join(home, ".docker", "knoll-gvisor"), vm: wslToVM}
	case env.GOOS == "windows":
		d.problem = "Docker Desktop runs with the Hyper-V backend. Knoll adds gVisor only with the WSL 2 backend."
		return d
	default:
		d.problem = "Knoll has no tested way to add gVisor to Docker Desktop for Linux. Use the Built-in runtime for gVisor."
		return d
	}
	d.config = filepath.Join(home, ".docker", "daemon.json")
	if env.GOOS == "linux" {
		d.config = path.Join(home, ".docker", "daemon.json")
	}
	d.file = hostFile{path: d.config}
	var err error
	if env.GOOS == "linux" {
		// WSL. The docker desktop command of the distribution acts as if Docker Desktop for Linux runs: its
		// restart quits Docker Desktop, then fails to start /opt/docker-desktop/bin/com.docker.backend.
		// The docker.exe of Windows restarts it.
		d.docker, err = env.findTool("docker.exe", wslDockerExe)
	} else {
		d.docker, err = env.findTool("docker",
			filepath.Join(env.UserHome, ".docker", "bin", "docker"),
			"/Applications/Docker.app/Contents/Resources/bin/docker")
	}
	if err != nil {
		d.problem = "Knoll cannot find the docker command to restart Docker Desktop."
	}
	return d
}

// windowsToVM maps C:\Users\me\x to /mnt/host/c/Users/me/x, where the WSL 2 VM of Docker Desktop sees it.
func windowsToVM(p string) string {
	if len(p) < 2 || p[1] != ':' {
		return p
	}
	return "/mnt/host/" + strings.ToLower(p[:1]) + strings.ReplaceAll(p[2:], `\`, "/")
}

// wslToVM maps /mnt/c/Users/me/x of a WSL distribution to /mnt/host/c/Users/me/x of the Docker Desktop VM.
func wslToVM(p string) string {
	rest, ok := strings.CutPrefix(p, "/mnt/")
	if !ok || len(rest) < 2 || rest[1] != '/' {
		return p
	}
	return "/mnt/host/" + rest
}

func isWSL(env *GVisorEnv) bool {
	if env.Getenv != nil && env.Getenv("WSL_DISTRO_NAME") != "" {
		return true
	}
	_, err := os.Stat(filepath.Join(env.Proc, "sys", "fs", "binfmt_misc", "WSLInterop"))
	return err == nil
}

// windowsHome is the Windows user folder as a WSL path, for example /mnt/c/Users/me. The WSL integration of
// Docker Desktop links ~/.docker/contexts to the .docker folder of that user. Without the link, Knoll asks
// cmd.exe, which needs WSL interop: in a service or ssh session interop can stop to answer.
func windowsHome(ctx context.Context, env *GVisorEnv) (string, error) {
	if t, err := os.Readlink(filepath.Join(env.UserHome, ".docker", "contexts")); err == nil && strings.HasPrefix(t, "/mnt/") {
		if dir, ok := strings.CutSuffix(path.Clean(t), "/.docker/contexts"); ok {
			return dir, nil
		}
	}
	cmd, err := env.findTool("cmd.exe", "/mnt/c/Windows/System32/cmd.exe") // a service or ssh session has no Windows PATH
	if err != nil {
		return "", err
	}
	out, err := env.runTool(ctx, nil, cmd, "/c", "echo %USERPROFILE%")
	if err != nil {
		return "", err
	}
	// Started from a folder of the distribution, cmd.exe first writes a UNC warning to stderr: take the last line with a drive.
	var win string
	for line := range strings.Lines(string(out)) {
		if l := strings.TrimSpace(line); len(l) >= 3 && l[1] == ':' && l[2] == '\\' {
			win = l
		}
	}
	if win == "" {
		return "", fmt.Errorf("unexpected USERPROFILE %q", strings.TrimSpace(string(out)))
	}
	out, err = env.runTool(ctx, nil, "wslpath", "-u", win)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (d *desktop) ReadConfig(context.Context) ([]byte, error) { return d.file.read() }
func (d *desktop) WriteConfig(_ context.Context, data []byte, backup bool) error {
	return d.file.write(data, backup)
}
func (d *desktop) Install(_ context.Context, tarball, release string) (string, error) {
	return d.dir.install(tarball, release)
}
func (d *desktop) Owns(runsc string) (string, bool)           { return d.dir.owns(runsc) }
func (d *desktop) Prune(_ context.Context, keep string) error { return d.dir.prune(keep) }
func (d *desktop) Restart(ctx context.Context) error {
	_, err := d.env.runTool(ctx, nil, d.docker, "desktop", "restart")
	return err
}

// --- Docker Engine on Linux under systemd: the --config-file of dockerd (default /etc/docker/daemon.json),
// runsc in /usr/local/lib/knoll/gvisor (root-owned), systemctl restart of its unit. Root steps go through env.Root.

const linuxGVisorDir = "/usr/local/lib/knoll/gvisor"

type linuxDocker struct {
	base
	unit string
}

func newLinuxDocker(env *GVisorEnv, sock, arch string, rootless bool) *linuxDocker {
	l := &linuxDocker{base: base{env: env, flavor: model.GVisorLinux, name: "Docker Engine", arch: arch}}
	p, ok := findDockerd(env.Proc, sock)
	if !ok {
		return nil
	}
	l.config, l.unit = p.config, p.unit
	switch {
	case rootless || p.userUnit:
		l.problem = "This Docker runs rootless. gVisor needs a Docker that runs as root: use the Built-in runtime for gVisor."
	case l.unit == "":
		l.problem = "dockerd of " + sock + " does not run as a systemd service, so Knoll cannot restart it."
	case env.Root == nil:
		l.problem = "Knoll has no way to run commands as root here."
	}
	return l
}

// dockerdProc is a running dockerd: its daemon config and its systemd unit.
type dockerdProc struct {
	config, unit string
	userUnit     bool
}

// findDockerd finds the dockerd that listens on sock in /proc.
func findDockerd(proc, sock string) (dockerdProc, bool) {
	want := normSock(sock)
	ents, err := os.ReadDir(proc)
	if err != nil {
		return dockerdProc{}, false
	}
	for _, e := range ents {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(proc, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "dockerd" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(proc, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
		hosts, config := dockerdArgs(args)
		if len(hosts) == 0 {
			hosts = configHosts(config)
		}
		if !slices.Contains(hosts, want) {
			continue
		}
		p := dockerdProc{config: config}
		if cg, err := os.ReadFile(filepath.Join(proc, e.Name(), "cgroup")); err == nil {
			p.unit, p.userUnit = serviceUnit(string(cg))
		}
		return p, true
	}
	return dockerdProc{}, false
}

// normSock makes /var/run/x and /run/x the same path.
func normSock(s string) string {
	s = strings.TrimPrefix(s, "unix://")
	if rest, ok := strings.CutPrefix(s, "/var/run/"); ok {
		return "/run/" + rest
	}
	return s
}

// dockerdArgs reads the unix sockets and the daemon config of a dockerd command line.
func dockerdArgs(args []string) (hosts []string, config string) {
	config = "/etc/docker/daemon.json"
	for i := 1; i < len(args); i++ {
		a := args[i]
		val := func(flag string) (string, bool) {
			if v, ok := strings.CutPrefix(a, flag+"="); ok {
				return v, true
			}
			if a == flag && i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		if v, ok := val("-H"); ok {
			hosts = append(hosts, v)
		} else if v, ok := val("--host"); ok {
			hosts = append(hosts, v)
		} else if v, ok := val("--config-file"); ok {
			config = v
		}
	}
	return normHosts(hosts), config
}

// configHosts reads the hosts of a daemon config, else the default socket.
func configHosts(config string) []string {
	var c struct {
		Hosts []string `json:"hosts"`
	}
	if b, err := os.ReadFile(config); err == nil {
		_ = json.Unmarshal(b, &c)
	}
	if len(c.Hosts) == 0 {
		return []string{"/run/docker.sock"}
	}
	return normHosts(c.Hosts)
}

// normHosts keeps the unix sockets of dockerd -H values, as normSock paths.
func normHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		switch {
		case h == "fd://" || strings.HasPrefix(h, "fd://"):
			out = append(out, "/run/docker.sock") // docker.socket
		case strings.HasPrefix(h, "unix://"):
			out = append(out, normSock(h))
		}
	}
	return out
}

// serviceUnit reads the systemd service of a process from its /proc/<pid>/cgroup.
func serviceUnit(cgroup string) (unit string, user bool) {
	for _, line := range strings.Split(cgroup, "\n") {
		_, p, ok := strings.Cut(line, "::")
		if !ok {
			continue
		}
		for _, seg := range strings.Split(p, "/") {
			if strings.HasSuffix(seg, ".service") {
				unit = seg
				if strings.HasPrefix(seg, "user@") {
					user = true
				}
			}
		}
	}
	return unit, user
}

func (l *linuxDocker) ReadConfig(ctx context.Context) ([]byte, error) {
	b, err := os.ReadFile(l.config)
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case errors.Is(err, fs.ErrPermission) && l.env.Root != nil && rootAllowed(ctx):
		out, ok, err := l.env.Root.ReadConfig(ctx, l.config)
		if err != nil || !ok {
			return nil, err
		}
		return out, nil
	}
	return nil, err
}

func (l *linuxDocker) WriteConfig(ctx context.Context, data []byte, backup bool) error {
	r, err := l.root()
	if err != nil {
		return err
	}
	return r.WriteConfig(ctx, l.config, data, backup)
}

func (l *linuxDocker) Install(ctx context.Context, tarball, release string) (string, error) {
	r, err := l.root()
	if err != nil {
		return "", err
	}
	return r.InstallRunsc(ctx, tarball, release)
}

func (l *linuxDocker) Owns(runsc string) (string, bool) { return releaseIn(linuxGVisorDir, runsc) }

func (l *linuxDocker) Prune(ctx context.Context, keep string) error {
	r, err := l.root()
	if err != nil {
		return err
	}
	return r.PruneRunsc(ctx, keep)
}

func (l *linuxDocker) Restart(ctx context.Context) error {
	r, err := l.root()
	if err != nil {
		return err
	}
	return r.RestartUnit(ctx, l.unit)
}

func (l *linuxDocker) root() (GVisorRoot, error) {
	if l.env.Root == nil {
		return nil, errors.New("Knoll has no way to run commands as root here")
	}
	return l.env.Root, nil
}

// --- Colima: the docker key of ~/.colima/<profile>/colima.yaml (colima writes it to daemon.json in the VM),
// runsc in ~/.colima/knoll-gvisor (the VM mounts the home folder at the same path), colima restart.

type colima struct {
	base
	profile string
	dir     hostDir
	colima  string
}

func newColima(env *GVisorEnv, profile, arch string) *colima {
	if profile == "" {
		profile = "default"
	}
	c := &colima{
		base: base{env: env, flavor: model.GVisorColima, name: "Colima", arch: arch,
			config: filepath.Join(env.UserHome, ".colima", profile, "colima.yaml")},
		profile: profile,
		dir:     hostDir{dir: filepath.Join(env.UserHome, ".colima", "knoll-gvisor")},
	}
	var err error
	if c.colima, err = env.findTool("colima"); err != nil {
		c.problem = "Knoll cannot find the colima command."
	}
	return c
}

func (c *colima) ReadConfig(context.Context) ([]byte, error) {
	b, err := os.ReadFile(c.config)
	if err != nil {
		return nil, err
	}
	return yamlKeyJSON(b, "docker")
}

func (c *colima) WriteConfig(_ context.Context, data []byte, backup bool) error {
	f := hostFile{path: c.config}
	old, err := f.read()
	if err != nil {
		return err
	}
	out, err := setYAMLKeyJSON(old, "docker", data)
	if err != nil {
		return fmt.Errorf("%s: %w", c.config, err)
	}
	return f.write(out, backup)
}
func (c *colima) Install(_ context.Context, tarball, release string) (string, error) {
	return c.dir.install(tarball, release)
}
func (c *colima) Owns(runsc string) (string, bool)           { return c.dir.owns(runsc) }
func (c *colima) Prune(_ context.Context, keep string) error { return c.dir.prune(keep) }
func (c *colima) Restart(ctx context.Context) error {
	_, err := c.env.runTool(ctx, nil, c.colima, "restart", c.profile)
	return err
}

// --- Lima (rootful docker template): /etc/docker/daemon.json in the VM, runsc in ~/.lima/knoll-gvisor
// (Lima mounts the home folder at the same path), systemctl restart docker in the VM.

type lima struct {
	base
	inst    string
	dir     hostDir
	limactl string
}

func newLima(env *GVisorEnv, inst, arch string, rootless bool) *lima {
	l := &lima{
		base: base{env: env, flavor: model.GVisorLima, name: "Lima (" + inst + ")", arch: arch,
			config: "/etc/docker/daemon.json in the Lima instance " + inst},
		inst: inst,
		dir:  hostDir{dir: filepath.Join(env.UserHome, ".lima", "knoll-gvisor")},
	}
	var err error
	switch l.limactl, err = env.findTool("limactl"); {
	case err != nil:
		l.problem = "Knoll cannot find the limactl command."
	case rootless:
		l.problem = "This Lima instance runs rootless Docker. gVisor needs a Docker that runs as root: use the docker-rootful template, or the Built-in runtime."
	}
	return l
}

func (l *lima) vm(ctx context.Context, stdin []byte, script string) ([]byte, error) {
	return l.env.runTool(ctx, stdin, l.limactl, "shell", "--workdir", "/", l.inst, "sudo", "sh", "-c", script)
}

func (l *lima) ReadConfig(ctx context.Context) ([]byte, error) { return vmReadConfig(ctx, l.vm) }
func (l *lima) WriteConfig(ctx context.Context, data []byte, backup bool) error {
	return vmWriteConfig(ctx, l.vm, data, backup)
}
func (l *lima) Install(_ context.Context, tarball, release string) (string, error) {
	return l.dir.install(tarball, release)
}
func (l *lima) Owns(runsc string) (string, bool)           { return l.dir.owns(runsc) }
func (l *lima) Prune(_ context.Context, keep string) error { return l.dir.prune(keep) }
func (l *lima) Restart(ctx context.Context) error {
	_, err := l.vm(ctx, nil, "systemctl restart docker")
	return err
}

const vmDaemonJSON = "/etc/docker/daemon.json"

type vmRun func(ctx context.Context, stdin []byte, script string) ([]byte, error)

func vmReadConfig(ctx context.Context, run vmRun) ([]byte, error) {
	out, err := run(ctx, nil, "if [ -e "+vmDaemonJSON+" ]; then cat "+vmDaemonJSON+"; else echo __knoll_none__; fi")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(out)) == "__knoll_none__" {
		return nil, nil
	}
	return out, nil
}

func vmWriteConfig(ctx context.Context, run vmRun, data []byte, backup bool) error {
	script := "set -e\n"
	if backup {
		script += "if [ -e " + vmDaemonJSON + " ]; then cp -p " + vmDaemonJSON + " " + vmDaemonJSON + ".bak-knoll; fi\n"
	}
	if data == nil {
		script += "rm -f " + vmDaemonJSON + "\n"
	} else {
		script += "mkdir -p /etc/docker\ncat > " + vmDaemonJSON + ".tmp\nmv " + vmDaemonJSON + ".tmp " + vmDaemonJSON + "\n"
	}
	_, err := run(ctx, data, script)
	return err
}

// --- Rancher Desktop (moby, macOS and Linux): /etc/docker/daemon.json in its VM, kept over restarts by a
// provisioning script in override.yaml; runsc in ~/.rd/knoll-gvisor (the VM mounts the home folder).

type rancher struct {
	base
	dir      hostDir
	rdctl    string
	override string
}

const rancherMark = "# knoll-gvisor: added by Knoll"

func newRancher(env *GVisorEnv, arch string) *rancher {
	r := &rancher{
		base: base{env: env, flavor: model.GVisorRancherDesktop, name: "Rancher Desktop", arch: arch,
			config: "/etc/docker/daemon.json in the Rancher Desktop VM"},
		dir: hostDir{dir: filepath.Join(env.UserHome, ".rd", "knoll-gvisor")},
	}
	switch env.GOOS {
	case "darwin":
		r.override = filepath.Join(env.UserHome, "Library", "Application Support", "rancher-desktop", "lima", "_config", "override.yaml")
	case "linux":
		r.override = filepath.Join(env.UserHome, ".local", "share", "rancher-desktop", "lima", "_config", "override.yaml")
	default:
		r.problem = "Knoll adds gVisor to Rancher Desktop on macOS and Linux only."
		return r
	}
	var err error
	if r.rdctl, err = env.findTool("rdctl", filepath.Join(env.UserHome, ".rd", "bin", "rdctl")); err != nil {
		r.problem = "Knoll cannot find the rdctl command of Rancher Desktop."
	}
	return r
}

func (r *rancher) vm(ctx context.Context, stdin []byte, script string) ([]byte, error) {
	return r.env.runTool(ctx, stdin, r.rdctl, "shell", "sudo", "sh", "-c", script)
}

func (r *rancher) ReadConfig(ctx context.Context) ([]byte, error) { return vmReadConfig(ctx, r.vm) }

// WriteConfig changes the file in the VM now, and the provisioning script that writes it at each start.
func (r *rancher) WriteConfig(ctx context.Context, data []byte, backup bool) error {
	if err := vmWriteConfig(ctx, r.vm, data, backup); err != nil {
		return err
	}
	f := hostFile{path: r.override}
	old, err := f.read()
	if err != nil {
		return err
	}
	script := ""
	if data != nil {
		keys, err := configKeys(data)
		if err != nil {
			return err
		}
		if rts, _ := runtimesOf(keys); rts["runsc"] != nil {
			script = "#!/bin/sh\n" + rancherMark + "\nset -e\nmkdir -p /etc/docker\ncat > " + vmDaemonJSON + " <<'KNOLL_EOF'\n" +
				strings.TrimRight(string(data), "\n") + "\nKNOLL_EOF\n"
		}
	}
	out, err := setProvision(old, rancherMark, script)
	if err != nil {
		return fmt.Errorf("%s: %w", r.override, err)
	}
	return f.write(out, backup)
}
func (r *rancher) Install(_ context.Context, tarball, release string) (string, error) {
	return r.dir.install(tarball, release)
}
func (r *rancher) Owns(runsc string) (string, bool)           { return r.dir.owns(runsc) }
func (r *rancher) Prune(_ context.Context, keep string) error { return r.dir.prune(keep) }
func (r *rancher) Restart(ctx context.Context) error {
	_, err := r.vm(ctx, nil, "rc-service docker restart")
	return err
}
