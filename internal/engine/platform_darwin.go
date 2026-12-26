//go:build darwin

package engine

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

// darwinPlatform runs Docker Engine and runsc in a Lima VM (vz).
type darwinPlatform struct {
	o   Options
	dir string // $KNOLL_HOME/engine

	once        sync.Once
	unsupported string
}

func newPlatform(o Options) platform { return &darwinPlatform{o: o, dir: o.dir()} }

func (p *darwinPlatform) limactl() string  { return filepath.Join(p.dir, "bin", "limactl") }
func (p *darwinPlatform) limaHome() string { return filepath.Join(p.dir, "lima") }
func (p *darwinPlatform) instDir() string  { return filepath.Join(p.limaHome(), p.o.Instance) }
func (p *darwinPlatform) sock() string     { return filepath.Join(p.dir, "docker.sock") }
func (p *darwinPlatform) endpoint() string { return "unix://" + p.sock() }
func (p *darwinPlatform) images() string   { return filepath.Join(p.dir, "images") }
func (p *darwinPlatform) limaMarker() string {
	return filepath.Join(p.dir, "bin", ".lima-version")
}

// guestCfg is the Docker Engine setup inside the VM. The VM runs nothing
// else, so dockerd manages iptables itself.
func (p *darwinPlatform) guestCfg(owner string) linuxConfig {
	return linuxConfig{
		Name: p.o.Name, Group: p.o.Group, Owner: owner, Bridge: "docker0", Subnet: p.o.Subnet,
		Firewall: firewallDocker, Init: initSystemd, PortRange: guestPortRange(),
	}
}

// hostArm64 is true on Apple silicon, also when this binary runs under Rosetta.
func hostArm64() bool {
	if runtime.GOARCH == "arm64" {
		return true
	}
	v, err := unix.SysctlUint32("sysctl.proc_translated")
	return err == nil && v == 1
}

func (p *darwinPlatform) check() string {
	p.once.Do(func() {
		v, err := unix.Sysctl("kern.osproductversion")
		if err != nil {
			return
		}
		major, _ := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
		if major > 0 && major < 13 {
			p.unsupported = "The built-in engine needs macOS 13 or later (this Mac runs " + v + ")."
		}
	})
	return p.unsupported
}

func (p *darwinPlatform) host() model.Capacity { return hostinfo.Capacity(p.o.Home) }

func (p *darwinPlatform) requirements(res model.EngineResources) []model.Requirement {
	h := p.host()
	arch := "Intel"
	if hostArm64() {
		arch = "Apple silicon"
	}
	var virt *bool
	if v, err := unix.SysctlUint32("kern.hv_support"); err == nil {
		virt = new(v == 1)
	}
	return []model.Requirement{
		req(model.RequirementOS, "macOS 13+", new(p.check() == "")),
		req(model.RequirementArch, arch, new(true)),
		req(model.RequirementOther, "Virtualization", virt),
		req(model.RequirementCPU, fmt.Sprintf("%d CPUs", res.CPUs), new(h.CPUs >= res.CPUs)),
		req(model.RequirementMemory, fmt.Sprintf("%d GB memory", res.MemoryMB/1024), new(h.MemoryMB >= res.MemoryMB)),
		diskReq(3*1024, h),
	}
}

func (p *darwinPlatform) resources() *model.EngineResources {
	st, _ := loadState(p.dir)
	r := mergeResources(defaultResources(), st.Resources)
	return &r
}

func (p *darwinPlatform) env() []string {
	return []string{"LIMA_HOME=" + p.limaHome()}
}

func (p *darwinPlatform) lima(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	return run(ctx, p.env(), stdin, p.limactl(), args...)
}

// guest runs a command in the VM as the default user.
func (p *darwinPlatform) guest(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	return p.lima(ctx, stdin, append([]string{"shell", "--workdir=/", p.o.Instance}, args...)...)
}

// hostAgentAlive tells whether Lima's host agent (the VM) runs.
func (p *darwinPlatform) hostAgentAlive() bool {
	b, err := os.ReadFile(filepath.Join(p.instDir(), "ha.pid"))
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func (p *darwinPlatform) probe(ctx context.Context) probeResult {
	if msg := p.check(); msg != "" {
		return probeResult{Status: model.EngineUnsupported, Detail: msg}
	}
	st, _ := loadState(p.dir)
	if !st.Installed || !exists(p.limactl()) || !exists(filepath.Join(p.instDir(), "lima.yaml")) {
		r := probeResult{Status: model.EngineNotInstalled}
		if exists(p.dir) {
			r.Detail = "Setup did not finish. Install again to continue."
		}
		return r
	}
	err := pingDocker(ctx, p.endpoint(), "")
	if err == nil {
		return probeResult{Status: model.EngineRunning, Endpoint: p.endpoint()}
	}
	if p.hostAgentAlive() {
		return probeResult{Status: model.EngineError, Detail: "The VM runs, but Docker Engine does not answer.", NoAnswer: noAnswer(err)}
	}
	return probeResult{Status: model.EngineStopped, NoAnswer: noAnswer(err)}
}

// artifacts are the downloads for this Mac: Lima, the VM image, Docker and gVisor.
func (p *darwinPlatform) artifacts() (lima, vm, docker, gvisor artifact, guestArch string, err error) {
	limaArch, guestArch := "x86_64", "x86_64"
	if hostArm64() {
		limaArch, guestArch = "arm64", "aarch64"
	}
	if lima, err = limaArtifact(limaArch); err != nil {
		return
	}
	if vm, err = debianArtifact(guestArch); err != nil {
		return
	}
	if docker, err = dockerArtifact(guestArch); err != nil {
		return
	}
	gvisor, err = gvisorArtifact(guestArch)
	return
}

func (p *darwinPlatform) limaInstalled() bool {
	b, err := os.ReadFile(p.limaMarker())
	return err == nil && string(b) == limaVersion && exists(p.limactl())
}

func (p *darwinPlatform) vmCreated() bool { return exists(filepath.Join(p.instDir(), "lima.yaml")) }

func (p *darwinPlatform) installPlan(thenStart bool) []stepSpec {
	la, vm, da, ga, _, err := p.artifacts()
	if err != nil {
		return nil
	}
	lima := !p.limaInstalled()
	var s []stepSpec
	if lima {
		s = append(s, stepSpec{id: "lima", label: "Lima", bytes: la.Size})
	}
	s = append(s,
		stepSpec{id: "image", label: "Debian image", bytes: vm.Size},
		stepSpec{id: "docker", label: "Docker Engine", bytes: da.Size},
		stepSpec{id: "gvisor", label: "gVisor", bytes: ga.Size},
	)
	if lima {
		s = append(s, stepSpec{id: "unpack", label: "Unpack Lima", secs: 2})
	}
	if !p.vmCreated() {
		s = append(s, stepSpec{id: "create", label: "Create the VM", secs: 5})
	}
	s = append(s,
		stepSpec{id: "boot", label: "Start the VM", secs: 40},
		stepSpec{id: "copy", label: "Copy Docker and gVisor", secs: 8},
		stepSpec{id: "setup", label: "Set up Docker Engine", secs: 25},
		stepSpec{id: "ready", label: "Wait for Docker Engine", secs: 5},
	)
	if !thenStart {
		s = append(s, stepSpec{id: "halt", label: "Stop the VM", secs: 8})
	}
	return s
}

func (p *darwinPlatform) startPlan(res model.EngineResources) []stepSpec {
	var s []stepSpec
	if cur := p.resources(); cur != nil && *cur != res {
		s = append(s, stepSpec{id: "resize", label: "Apply CPUs, memory and disk", secs: 3})
	}
	return append(s,
		stepSpec{id: "boot", label: "Start the VM", secs: 30},
		stepSpec{id: "ready", label: "Wait for Docker Engine", secs: 5},
	)
}

func (p *darwinPlatform) install(ctx context.Context, res model.EngineResources, thenStart bool, t *tracker) error {
	if msg := p.check(); msg != "" {
		return errors.New(msg)
	}
	la, vm, da, ga, guestArch, err := p.artifacts()
	if err != nil {
		return err
	}
	needLima := !p.limaInstalled()
	items := []fetchItem{{"image", vm}, {"docker", da}, {"gvisor", ga}}
	if needLima {
		items = append([]fetchItem{{"lima", la}}, items...)
	}
	paths, err := fetchAll(ctx, items, p.images(), t)
	if err != nil {
		return err
	}
	if needLima {
		t.begin("unpack")
		if err := p.unpackLima(paths[0]); err != nil {
			return err
		}
		t.done("unpack")
		paths = paths[1:]
	}
	if !p.vmCreated() {
		t.begin("create")
		yml := limaConfig{
			Arch: guestArch, Image: paths[0], Digest: "sha512:" + vm.SHA512, Resources: res,
			GuestSock: p.guestCfg("").socket(), HostSock: p.sock(), VMType: "vz",
		}.yaml()
		yp := filepath.Join(p.dir, "state", "lima.yaml")
		if err := os.MkdirAll(filepath.Dir(yp), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(yp, []byte(yml), 0o600); err != nil {
			return err
		}
		if _, err := p.lima(ctx, nil, "create", "--tty=false", "--name="+p.o.Instance, yp); err != nil {
			return err
		}
		t.done("create")
	}
	t.begin("boot")
	if _, err := p.lima(ctx, nil, "start", "--tty=false", "--timeout=10m", p.o.Instance); err != nil {
		return err
	}
	owner, err := p.guest(ctx, nil, "id", "-un")
	if err != nil {
		return err
	}
	t.done("boot")
	cfg := p.guestCfg(strings.TrimSpace(owner))
	t.begin("copy")
	if err := p.copyBinaries(ctx, cfg, paths[1], paths[2]); err != nil {
		return err
	}
	t.done("copy")
	t.begin("setup")
	script, err := cfg.setupScript("")
	if err != nil {
		return err
	}
	if _, err := p.guest(ctx, strings.NewReader(script), "sudo", "sh", "-s"); err != nil {
		return err
	}
	if _, err := p.guest(ctx, nil, "sudo", "systemctl", "enable", "--now", cfg.unit()); err != nil {
		return err
	}
	t.done("setup")
	t.begin("ready")
	if err := waitDocker(ctx, p.endpoint(), "", 2*time.Minute); err != nil {
		return err
	}
	// The VM has its own disk now; the downloads are no longer needed.
	os.RemoveAll(p.images())
	if err := saveState(p.dir, engineState{Installed: true, Versions: versionsString(), Resources: &res}); err != nil {
		return err
	}
	t.done("ready")
	if !thenStart {
		t.begin("halt")
		_, err := p.lima(ctx, nil, "stop", p.o.Instance)
		return err
	}
	return nil
}

// unpackLima unpacks limactl and its guest agents into the engine dir.
func (p *darwinPlatform) unpackLima(tgz string) error {
	keep := func(name string) string {
		if strings.HasPrefix(name, "share/doc/") || strings.HasPrefix(name, "share/man/") {
			return ""
		}
		return name
	}
	if err := extract(tgz, p.dir, keep); err != nil {
		return err
	}
	os.Remove(tgz)
	return os.WriteFile(p.limaMarker(), []byte(limaVersion), 0o644)
}

// copyBinaries streams the Docker and gVisor binaries into the VM as one tar.
func (p *darwinPlatform) copyBinaries(ctx context.Context, cfg linuxConfig, dockerTgz, gvisorTbz string) error {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := repack(tw, dockerTgz, "", dockerMembers)
		if err == nil {
			err = repack(tw, gvisorTbz, "", gvisorMembers)
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	bin := cfg.bin()
	script := fmt.Sprintf("rm -rf %[1]s %[2]s && mkdir -p %[1]s && tar -x -f - -C %[1]s && chown -R root:root %[1]s", bin, cfg.gvisorDir())
	_, err := p.guest(ctx, pr, "sudo", "sh", "-c", script)
	pr.CloseWithError(err)
	return err
}

func (p *darwinPlatform) start(ctx context.Context, res model.EngineResources, t *tracker) error {
	if pingDocker(ctx, p.endpoint(), "") == nil {
		return nil // install left it running
	}
	st, err := loadState(p.dir)
	if err != nil {
		return err
	}
	cur := mergeResources(defaultResources(), st.Resources)
	if res != cur {
		t.begin("resize")
		set := fmt.Sprintf(`.cpus = %d | .memory = "%dMiB"`, res.CPUs, res.MemoryMB)
		if res.DiskGB > cur.DiskGB {
			set += fmt.Sprintf(` | .disk = "%dGiB"`, res.DiskGB)
		} else {
			res.DiskGB = cur.DiskGB // a VM disk cannot shrink
		}
		if _, err := p.lima(ctx, nil, "edit", "--tty=false", "--set="+set, p.o.Instance); err != nil {
			return err
		}
		st.Resources = &res
		if err := saveState(p.dir, st); err != nil {
			return err
		}
		t.done("resize")
	}
	t.begin("boot")
	if _, err := p.lima(ctx, nil, "start", "--tty=false", "--timeout=10m", p.o.Instance); err != nil {
		return err
	}
	t.done("boot")
	t.begin("ready")
	if err := waitDocker(ctx, p.endpoint(), "", 2*time.Minute); err != nil {
		return err
	}
	t.done("ready")
	return nil
}

func (p *darwinPlatform) stop(ctx context.Context) error {
	if !exists(p.limactl()) {
		return nil
	}
	_, err := p.lima(ctx, nil, "stop", p.o.Instance)
	return err
}

func (p *darwinPlatform) remove(ctx context.Context) error {
	if exists(p.limactl()) && exists(p.instDir()) {
		p.lima(ctx, nil, "stop", "--force", p.o.Instance)
		if _, err := p.lima(ctx, nil, "delete", "--force", p.o.Instance); err != nil {
			return err
		}
	}
	return os.RemoveAll(p.dir)
}

// cleanup stops the VM of a canceled start. After a canceled install it
// deletes the half-made VM; the downloads and Lima stay for the next install.
func (p *darwinPlatform) cleanup(ctx context.Context, op string) error {
	if !exists(p.limactl()) || !exists(p.instDir()) {
		return nil
	}
	st, _ := loadState(p.dir)
	if op == model.EngineActionStart || st.Installed {
		if _, err := p.lima(ctx, nil, "stop", p.o.Instance); err != nil {
			_, err = p.lima(ctx, nil, "stop", "--force", p.o.Instance)
			return err
		}
		return nil
	}
	p.lima(ctx, nil, "stop", "--force", p.o.Instance)
	_, err := p.lima(ctx, nil, "delete", "--force", p.o.Instance)
	return err
}

func (p *darwinPlatform) configPath() string { return p.guestCfg("").etc() + "/daemon.json" }

func (p *darwinPlatform) readConfig(ctx context.Context) ([]byte, time.Time, error) {
	out, err := p.guest(ctx, nil, "sudo", "sh", "-c", statCat(p.configPath()))
	if err != nil {
		return nil, time.Time{}, err
	}
	return parseStatCat(out)
}

func (p *darwinPlatform) writeConfig(ctx context.Context, data []byte) error {
	write := fmt.Sprintf("cat > %[1]s.new && mv %[1]s.new %[1]s", p.configPath())
	_, err := p.guest(ctx, bytes.NewReader(data), "sudo", "sh", "-c", write)
	return err
}

func (p *darwinPlatform) reload(ctx context.Context) error {
	_, err := p.guest(ctx, nil, "sudo", "systemctl", "kill", "-s", "HUP", "--kill-whom=main", p.guestCfg("").unit())
	return err
}

func (p *darwinPlatform) restart(ctx context.Context) error {
	if _, err := p.guest(ctx, nil, "sudo", "systemctl", "restart", p.guestCfg("").unit()); err != nil {
		return err
	}
	return waitDocker(ctx, p.endpoint(), "", 2*time.Minute)
}

// gvisorSys (builtin_gvisor.go): runsc lives in the VM.

func (p *darwinPlatform) gvisorLinux() (linuxConfig, string) {
	_, _, _, _, arch, _ := p.artifacts()
	return p.guestCfg(""), arch
}

func (p *darwinPlatform) engineDir() string { return p.dir }

func (p *darwinPlatform) gvisorStage(ctx context.Context, tarball string, script func(string) string) error {
	pr := gvisorTar(tarball)
	_, err := p.guest(ctx, pr, "sudo", "sh", "-c", script(""))
	pr.CloseWithError(err)
	return err
}

func (p *darwinPlatform) gvisorRoot(ctx context.Context, script string) error {
	_, err := p.guest(ctx, nil, "sudo", "sh", "-c", script)
	return err
}

func (p *darwinPlatform) gvisorSwap(ctx context.Context, from, to, tarball string) error {
	return swapByScript(ctx, p, from, to, tarball)
}

func (p *darwinPlatform) gvisorRollback(ctx context.Context, from, to string) error {
	return rollbackByScript(ctx, p, from, to)
}

func (p *darwinPlatform) gvisorPrune(ctx context.Context, keep string) error {
	return pruneByScript(ctx, p, keep)
}

func (p *darwinPlatform) runscVersion(ctx context.Context, runsc string) (string, error) {
	return p.guest(ctx, nil, runsc, "--version")
}
