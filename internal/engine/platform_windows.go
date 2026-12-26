//go:build windows

package engine

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

// windowsPlatform runs Docker Engine and runsc in a WSL2 distribution, with
// the Docker API on 127.0.0.1 over mutual TLS.
type windowsPlatform struct {
	o   Options
	dir string // $KNOLL_HOME/engine
}

// The WSL2 VM shares one network namespace between distributions, so the
// defaults differ from a Linux engine that may run in another distribution.
func newPlatform(o Options) platform {
	if o.Subnet == DefaultSubnet {
		o.Subnet = "10.215.0.0/16"
	}
	if o.Bridge == DefaultBridge {
		o.Bridge = "knollwsl0"
	}
	return &windowsPlatform{o: o, dir: o.dir()}
}

func (p *windowsPlatform) tlsDir() string                    { return filepath.Join(p.dir, "tls") }
func (p *windowsPlatform) wslDir() string                    { return filepath.Join(p.dir, "wsl") }
func (p *windowsPlatform) images() string                    { return filepath.Join(p.dir, "images") }
func (p *windowsPlatform) resources() *model.EngineResources { return nil }

func (p *windowsPlatform) cfg(port int) linuxConfig {
	return linuxConfig{
		Name: p.o.Name, Group: p.o.Group, Bridge: p.o.Bridge, Subnet: p.o.Subnet,
		Firewall: firewallNft, Init: initForeground, TCP: fmt.Sprintf("127.0.0.1:%d", port),
	}
}

func (p *windowsPlatform) endpoint(port int) string { return fmt.Sprintf("tcp://127.0.0.1:%d", port) }

func (p *windowsPlatform) host() model.Capacity { return hostinfo.Capacity(p.o.Home) }

func (p *windowsPlatform) requirements(model.EngineResources) []model.Requirement {
	_, wslErr := exec.LookPath("wsl.exe")
	return []model.Requirement{
		req(model.RequirementOS, "Windows 10/11", new(true)),
		req(model.RequirementArch, "x86_64", new(runtime.GOARCH == "amd64")),
		req(model.RequirementOther, "WSL2", new(wslErr == nil)),
		diskReq(1024, p.host()),
	}
}

// wslOutput decodes wsl.exe's own messages, which are UTF-16LE.
func wslOutput(s string) string {
	if !strings.Contains(s, "\x00") || len(s)%2 != 0 {
		return s
	}
	u := make([]uint16, len(s)/2)
	for i := range u {
		u[i] = uint16(s[2*i]) | uint16(s[2*i+1])<<8
	}
	return strings.ReplaceAll(string(utf16.Decode(u)), "\r", "")
}

func (p *windowsPlatform) wsl(ctx context.Context, args ...string) (string, error) {
	out, err := run(ctx, []string{"WSL_UTF8=1"}, nil, "wsl.exe", args...)
	out = wslOutput(out)
	if err != nil && ctx.Err() == nil {
		return out, fmt.Errorf("wsl %s: %s", strings.Join(args, " "), lastLines(out, 4))
	}
	return out, err
}

func (p *windowsPlatform) root(ctx context.Context, script string) (string, error) {
	return p.wsl(ctx, "-d", p.o.Name, "-u", "root", "--exec", "/bin/sh", "-c", script)
}

func (p *windowsPlatform) registered(ctx context.Context) bool {
	out, err := p.wsl(ctx, "--list", "--quiet")
	if err != nil {
		return false
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == p.o.Name {
			return true
		}
	}
	return false
}

func (p *windowsPlatform) probe(ctx context.Context) probeResult {
	st, _ := loadState(p.dir)
	if !st.Installed || st.Port == 0 || !exists(filepath.Join(p.wslDir(), "ext4.vhdx")) {
		r := probeResult{Status: model.EngineNotInstalled}
		if exists(p.dir) {
			r.Detail = "Setup did not finish. Install again to continue."
		}
		return r
	}
	ep := p.endpoint(st.Port)
	err := pingDocker(ctx, ep, p.tlsDir())
	if err == nil {
		return probeResult{Status: model.EngineRunning, Endpoint: ep}
	}
	return probeResult{Status: model.EngineStopped, NoAnswer: noAnswer(err)}
}

// freePort returns the first free loopback port from want on.
func freePort(want int) (int, error) {
	for port := want; port < want+50; port++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			l.Close()
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free TCP port in %d-%d", want, want+49)
}

func (p *windowsPlatform) artifacts() ([]fetchItem, error) {
	da, err := dockerArtifact("x86_64")
	if err != nil {
		return nil, err
	}
	ga, err := gvisorArtifact("x86_64")
	if err != nil {
		return nil, err
	}
	return []fetchItem{{"alpine", alpineArtifact()}, {"docker", da}, {"gvisor", ga}}, nil
}

var downloadLabels = map[string]string{"alpine": "Alpine Linux", "docker": "Docker Engine", "gvisor": "gVisor"}

func (p *windowsPlatform) installPlan(bool) []stepSpec {
	items, err := p.artifacts()
	if err != nil {
		return nil
	}
	s := []stepSpec{{id: "wsl", label: "Check WSL2", secs: 2}}
	for _, it := range items {
		s = append(s, stepSpec{id: it.id, label: downloadLabels[it.id], bytes: it.a.Size})
	}
	return append(s,
		stepSpec{id: "certs", label: "Create certificates", secs: 2},
		stepSpec{id: "build", label: "Build the Linux system", secs: 10},
		stepSpec{id: "import", label: "Import the WSL distribution", secs: 15},
		stepSpec{id: "packages", label: "Install nftables", secs: 10},
	)
}

func (p *windowsPlatform) startPlan(model.EngineResources) []stepSpec {
	return []stepSpec{
		{id: "boot", label: "Start the WSL distribution", secs: 5},
		{id: "ready", label: "Wait for Docker Engine", secs: 5},
	}
}

func (p *windowsPlatform) install(ctx context.Context, _ model.EngineResources, thenStart bool, t *tracker) error {
	t.begin("wsl")
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return wslMissing()
	}
	if _, err := p.wsl(ctx, "--status"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return wslMissing()
	}
	t.done("wsl")
	items, err := p.artifacts()
	if err != nil {
		return err
	}
	paths, err := fetchAll(ctx, items, p.images(), t)
	if err != nil {
		return err
	}
	t.begin("certs")
	if err := ensureTLS(p.tlsDir()); err != nil {
		return err
	}
	st, _ := loadState(p.dir)
	if st.Port == 0 {
		if st.Port, err = freePort(p.o.Port); err != nil {
			return err
		}
	}
	t.done("certs")
	cfg := p.cfg(st.Port)
	if !p.registered(ctx) {
		t.begin("build")
		rootfs := filepath.Join(p.images(), "rootfs.tar")
		if err := p.buildRootfs(rootfs, cfg, paths); err != nil {
			return err
		}
		t.done("build")
		t.begin("import")
		if err := os.MkdirAll(p.wslDir(), 0o755); err != nil {
			return err
		}
		if _, err := p.wsl(ctx, "--import", p.o.Name, p.wslDir(), rootfs, "--version", "2"); err != nil {
			return err
		}
		os.Remove(rootfs)
	}
	t.done("build")
	t.done("import")
	t.begin("packages")
	setup := fmt.Sprintf("apk add --no-cache --quiet nftables && (getent group %[1]s >/dev/null || addgroup -S %[1]s)", cfg.Group)
	if _, err := p.root(ctx, setup); err != nil {
		return err
	}
	os.RemoveAll(p.images())
	st.Installed, st.Versions = true, versionsString()
	if err := saveState(p.dir, st); err != nil {
		return err
	}
	t.done("packages")
	if !thenStart {
		p.wsl(ctx, "--terminate", p.o.Name)
	}
	return nil
}

func wslMissing() error {
	return &helpError{
		msg: "WSL2 is not installed. Install it, restart Windows, then install again.",
		help: []model.HelpItem{
			commandHelp("In PowerShell as administrator", "wsl --install --no-distribution"),
			actionHelp("Install again", model.EngineActionInstall),
		},
	}
}

// wslConf isolates the distribution: no Windows drives, no Windows programs.
func wslConf(name string) string {
	return fmt.Sprintf(`[boot]
systemd=false
[automount]
enabled=false
mountFsTab=false
[interop]
enabled=false
appendWindowsPath=false
[network]
generateResolvConf=true
hostname=%s
[user]
default=root
`, name)
}

// buildRootfs writes the distribution: Alpine minirootfs, the Docker and
// gVisor binaries, the engine configuration and the server certificates.
func (p *windowsPlatform) buildRootfs(out string, cfg linuxConfig, paths []string) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	keepAll := func(name string) string { return name }
	if err := repack(tw, paths[0], "", keepAll); err != nil {
		return err
	}
	binPrefix := strings.TrimPrefix(cfg.bin(), "/")
	if err := repack(tw, paths[1], binPrefix, dockerMembers); err != nil {
		return err
	}
	if err := repack(tw, paths[2], binPrefix, gvisorMembers); err != nil {
		return err
	}
	fs, err := cfg.files()
	if err != nil {
		return err
	}
	fs = append(fs, file{Path: "/etc/wsl.conf", Mode: 0o644, Content: wslConf(cfg.Name)})
	for _, n := range []string{tlsCA, tlsServerCert, tlsServerKey} {
		b, err := os.ReadFile(filepath.Join(p.tlsDir(), n))
		if err != nil {
			return err
		}
		mode := int64(0o644)
		if n == tlsServerKey {
			mode = 0o600
		}
		fs = append(fs, file{Path: cfg.tlsDir() + "/" + n, Mode: mode, Content: string(b)})
	}
	if err := writeFiles(tw, fs); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return f.Close()
}

func (p *windowsPlatform) start(ctx context.Context, _ model.EngineResources, t *tracker) error {
	st, err := loadState(p.dir)
	if err != nil {
		return err
	}
	ep := p.endpoint(st.Port)
	if pingDocker(ctx, ep, p.tlsDir()) == nil {
		return nil
	}
	t.begin("boot")
	if _, err := fixConfig(ctx, p); err != nil {
		return err
	}
	cfg := p.cfg(st.Port)
	// This wsl.exe keeps the distribution alive while dockerd runs in it.
	cmd := exec.Command("wsl.exe", "-d", p.o.Name, "-u", "root", "--exec", cfg.prefix()+"/run.sh")
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	cmd.Process.Release()
	t.done("boot")
	t.begin("ready")
	if err := waitDocker(ctx, ep, p.tlsDir(), 90*time.Second); err != nil {
		if log, lerr := p.root(context.Background(), "tail -n 5 /var/log/"+cfg.Name+".log"); lerr == nil {
			return fmt.Errorf("%v: %s", err, lastLines(log, 5))
		}
		return err
	}
	t.done("ready")
	return nil
}

func (p *windowsPlatform) stop(ctx context.Context) error {
	st, _ := loadState(p.dir)
	cfg := p.cfg(st.Port)
	// Wait for dockerd to exit, then remove the network: wsl --terminate would
	// kill run.sh before its own cleanup, and the network namespace is shared.
	script := fmt.Sprintf(`pid=$(cat %[1]s 2>/dev/null)
if [ -n "$pid" ]; then
	kill -TERM "$pid" 2>/dev/null
	i=0
	while [ -e "/proc/$pid" ] && [ $i -lt 600 ]; do sleep 0.1; i=$((i+1)); done
fi
%[2]s/net-down.sh`, cfg.pidfile(), cfg.prefix())
	if _, err := p.root(ctx, script); err != nil {
		return err
	}
	_, err := p.wsl(ctx, "--terminate", p.o.Name)
	if err != nil && !p.registered(ctx) {
		return nil
	}
	return err
}

func (p *windowsPlatform) remove(ctx context.Context) error {
	if _, err := exec.LookPath("wsl.exe"); err == nil && p.registered(ctx) {
		p.stop(ctx)
		if _, err := p.wsl(ctx, "--unregister", p.o.Name); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(p.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// cleanup stops the distribution after a canceled start, and drops the
// half-built root file system after a canceled install. The downloads stay,
// and an imported distribution is reused by the next install.
func (p *windowsPlatform) cleanup(ctx context.Context, op string) error {
	os.Remove(filepath.Join(p.images(), "rootfs.tar"))
	if op == model.EngineActionStart {
		return p.stop(ctx)
	}
	return nil
}

// configPath is daemon.json in the distribution; the port does not change it.
func (p *windowsPlatform) configPath() string { return p.cfg(0).etc() + "/daemon.json" }

func (p *windowsPlatform) readConfig(ctx context.Context) ([]byte, time.Time, error) {
	out, err := p.root(ctx, statCat(p.configPath()))
	if err != nil {
		return nil, time.Time{}, err
	}
	return parseStatCat(out)
}

func (p *windowsPlatform) writeConfig(ctx context.Context, data []byte) error {
	write := fmt.Sprintf("echo %s | base64 -d > %[2]s.new && mv %[2]s.new %[2]s", base64.StdEncoding.EncodeToString(data), p.configPath())
	_, err := p.root(ctx, write)
	return err
}

// reload signals dockerd itself: run.sh stops dockerd on a HUP.
func (p *windowsPlatform) reload(ctx context.Context) error {
	_, err := p.root(ctx, "kill -HUP $(cat "+p.cfg(0).pidfile()+")")
	return err
}

func (p *windowsPlatform) restart(ctx context.Context) error {
	if err := p.stop(ctx); err != nil {
		return err
	}
	return p.start(ctx, model.EngineResources{}, nil)
}

// gvisorSys (builtin_gvisor.go): runsc lives in the WSL distribution.

func (p *windowsPlatform) gvisorLinux() (linuxConfig, string) { return p.cfg(0), "x86_64" }
func (p *windowsPlatform) engineDir() string                  { return p.dir }

func (p *windowsPlatform) gvisorStage(ctx context.Context, tarball string, script func(string) string) error {
	pr := gvisorTar(tarball)
	_, err := run(ctx, []string{"WSL_UTF8=1"}, pr, "wsl.exe", "-d", p.o.Name, "-u", "root", "--exec", "/bin/sh", "-c", script(""))
	pr.CloseWithError(err)
	return err
}

func (p *windowsPlatform) gvisorRoot(ctx context.Context, script string) error {
	_, err := p.root(ctx, script)
	return err
}

func (p *windowsPlatform) gvisorSwap(ctx context.Context, from, to, tarball string) error {
	return swapByScript(ctx, p, from, to, tarball)
}

func (p *windowsPlatform) gvisorRollback(ctx context.Context, from, to string) error {
	return rollbackByScript(ctx, p, from, to)
}

func (p *windowsPlatform) gvisorPrune(ctx context.Context, keep string) error {
	return pruneByScript(ctx, p, keep)
}

func (p *windowsPlatform) runscVersion(ctx context.Context, runsc string) (string, error) {
	return p.root(ctx, shellQuote(runsc)+" --version")
}
