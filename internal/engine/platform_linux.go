//go:build linux

package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"time"

	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// linuxPlatform runs static Docker Engine and runsc as a systemd system service.
type linuxPlatform struct {
	o   Options
	dir string // $KNOLL_HOME/engine
	cfg linuxConfig
}

func newPlatform(o Options) platform {
	owner := ""
	if u, err := user.Current(); err == nil && u.Uid != "0" {
		owner = u.Username
	}
	return &linuxPlatform{o: o, dir: o.dir(), cfg: linuxConfig{
		Name:     o.Name,
		Group:    o.Group,
		Owner:    owner,
		Bridge:   o.Bridge,
		Subnet:   o.Subnet,
		Firewall: firewallNft,
		Init:     initSystemd,
		Polkit:   true,
	}}
}

func linuxArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return ""
}

func (p *linuxPlatform) host() model.Capacity { return hostinfo.Capacity(p.o.Home) }

func (p *linuxPlatform) requirements(model.EngineResources) []model.Requirement {
	arch := linuxArch()
	label := arch
	if arch == "" {
		label = runtime.GOARCH
	}
	_, nftErr := exec.LookPath("nft")
	var root *bool
	if os.Geteuid() == 0 {
		root = new(true)
	}
	return []model.Requirement{
		req(model.RequirementOS, "systemd", new(exists("/run/systemd/system"))),
		req(model.RequirementArch, label, new(arch != "")),
		req(model.RequirementOther, "nftables", new(nftErr == nil)),
		req(model.RequirementOther, "Root once", root),
		diskReq(600, p.host()),
	}
}

func (p *linuxPlatform) resources() *model.EngineResources { return nil }
func (p *linuxPlatform) endpoint() string                  { return "unix://" + p.cfg.socket() }
func (p *linuxPlatform) images() string                    { return filepath.Join(p.dir, "images") }

func (p *linuxPlatform) probe(ctx context.Context) probeResult {
	if linuxArch() == "" {
		return probeResult{Status: model.EngineUnsupported, Detail: "The built-in engine needs an x86_64 or arm64 CPU."}
	}
	if !exists("/run/systemd/system") {
		return probeResult{Status: model.EngineUnsupported, Detail: "The built-in engine needs systemd. Use an existing Docker engine instead."}
	}
	if !exists(p.cfg.unitPath()) || !exists(p.cfg.bin()+"/dockerd") {
		r := probeResult{Status: model.EngineNotInstalled}
		if exists(p.images()) {
			r.Detail = "Downloaded. The system service is not set up yet."
		}
		return r
	}
	err := pingDocker(ctx, p.endpoint(), "")
	if err == nil {
		return probeResult{Status: model.EngineRunning, Endpoint: p.endpoint()}
	}
	if errors.Is(err, fs.ErrPermission) {
		return probeResult{
			Status: model.EngineError,
			Detail: "No permission to use " + p.cfg.socket() + ". Sign out and in again, so that your user is in the group " + p.cfg.Group + ".",
			Help:   []model.HelpItem{actionHelp("Check again", model.EngineActionRefresh)},
			Ping:   err,
		}
	}
	return probeResult{Status: model.EngineStopped, Ping: err}
}

func (p *linuxPlatform) artifacts() (docker, gvisor artifact, err error) {
	if docker, err = dockerArtifact(linuxArch()); err != nil {
		return
	}
	gvisor, err = gvisorArtifact(linuxArch())
	return
}

func (p *linuxPlatform) installPlan(bool) []stepSpec {
	da, ga, err := p.artifacts()
	if err != nil {
		return nil
	}
	return []stepSpec{
		{id: "docker", label: "Docker Engine", bytes: da.Size},
		{id: "gvisor", label: "gVisor", bytes: ga.Size},
		{id: "service", label: "Check, unpack and set up the system service", secs: 12},
	}
}

func (p *linuxPlatform) startPlan(model.EngineResources) []stepSpec {
	return []stepSpec{
		{id: "start", label: "Start the service", secs: 4},
		{id: "ready", label: "Wait for Docker Engine", secs: 4},
	}
}

func (p *linuxPlatform) install(ctx context.Context, _ model.EngineResources, _ bool, t *tracker) error {
	if _, err := exec.LookPath("nft"); err != nil {
		return &helpError{
			msg: "nftables (nft) is not installed.",
			help: []model.HelpItem{
				commandHelp("Install nftables", "sudo apt install nftables"),
				actionHelp("Install again", model.EngineActionInstall),
			},
		}
	}
	da, ga, err := p.artifacts()
	if err != nil {
		return err
	}
	paths, err := fetchAll(ctx, []fetchItem{{"docker", da}, {"gvisor", ga}}, p.images(), t)
	if err != nil {
		return err
	}
	t.begin("service")
	args := roothelper.EngineArgs{Name: p.cfg.Name, Group: p.cfg.Group, Bridge: p.cfg.Bridge, Subnet: p.cfg.Subnet, Docker: paths[0], GVisor: paths[1]}
	if err := rootCall(ctx, roothelper.OpEngineSetup, args, nil); err != nil {
		return err
	}
	os.RemoveAll(p.images()) // the root helper has its own checked copy now
	if err := saveState(p.dir, engineState{Installed: true, Versions: versionsString()}); err != nil {
		return err
	}
	t.done("service")
	return nil
}

func (p *linuxPlatform) start(ctx context.Context, _ model.EngineResources, t *tracker) error {
	t.begin("start")
	if err := p.systemctl(ctx, "start"); err != nil {
		return err
	}
	t.done("start")
	t.begin("ready")
	if err := waitDocker(ctx, p.endpoint(), "", 90*time.Second); err != nil {
		return err
	}
	t.done("ready")
	return nil
}

func (p *linuxPlatform) stop(ctx context.Context) error {
	return p.systemctl(ctx, "stop")
}

// systemctl runs a verb on the unit: through polkit (the rule setup installed), else through the root helper.
func (p *linuxPlatform) systemctl(ctx context.Context, verb string) error {
	if _, err := run(ctx, nil, nil, "systemctl", "--no-ask-password", verb, p.cfg.unit()); err == nil {
		return nil
	}
	return rootCall(ctx, roothelper.OpEngineSystemctl, roothelper.EngineArgs{Name: p.cfg.Name, Verb: verb}, nil)
}

func (p *linuxPlatform) remove(ctx context.Context) error {
	if exists(p.cfg.unitPath()) || exists(p.cfg.prefix()) || exists(p.cfg.etc()) || exists(p.cfg.dataRoot()) {
		if err := rootCall(ctx, roothelper.OpEngineRemove, roothelper.EngineArgs{Name: p.cfg.Name, Group: p.cfg.Group}, nil); err != nil {
			return err
		}
	}
	return os.RemoveAll(p.dir)
}

// cleanup stops the service after a canceled start. The downloads stay.
func (p *linuxPlatform) cleanup(ctx context.Context, op string) error {
	if op == model.EngineActionStart {
		return p.systemctl(ctx, "stop")
	}
	return nil
}

func (p *linuxPlatform) readConfig(context.Context) ([]byte, time.Time, error) {
	path := p.cfg.etc() + "/daemon.json"
	fi, err := os.Stat(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	b, err := os.ReadFile(path)
	return b, fi.ModTime(), err
}

func (p *linuxPlatform) writeConfig(ctx context.Context, data []byte) error {
	return rootCall(ctx, roothelper.OpEngineConfig, roothelper.EngineArgs{Name: p.cfg.Name, Config: data}, nil)
}

func (p *linuxPlatform) reload(ctx context.Context) error {
	return rootCall(ctx, roothelper.OpEngineReload, roothelper.EngineArgs{Name: p.cfg.Name}, nil)
}

func (p *linuxPlatform) restart(ctx context.Context) error {
	if err := p.systemctl(ctx, "restart"); err != nil {
		return err
	}
	return waitDocker(ctx, p.endpoint(), "", 90*time.Second)
}

// gvisorRoot does the root steps of the gVisor driver of Docker Engine through the root helper.
var gvisorRoot GVisorRoot = helperGVisorRoot{}

// gvisorSys (builtin_gvisor.go): runsc lives on this host; the root helper does each root step.

func (p *linuxPlatform) gvisorLinux() (linuxConfig, string) { return p.cfg, linuxArch() }
func (p *linuxPlatform) engineDir() string                  { return p.dir }

func (p *linuxPlatform) gvisorSwap(ctx context.Context, from, to, tarball string) error {
	return rootCall(ctx, roothelper.OpEngineGVisorSwap, roothelper.EngineArgs{Name: p.cfg.Name, From: from, To: to, GVisor: tarball}, nil)
}

func (p *linuxPlatform) gvisorRollback(ctx context.Context, from, to string) error {
	return rootCall(ctx, roothelper.OpEngineGVisorRollback, roothelper.EngineArgs{Name: p.cfg.Name, From: from, To: to}, nil)
}

func (p *linuxPlatform) gvisorPrune(ctx context.Context, keep string) error {
	return rootCall(ctx, roothelper.OpEngineGVisorPrune, roothelper.EngineArgs{Name: p.cfg.Name, To: keep}, nil)
}

func (p *linuxPlatform) runscVersion(ctx context.Context, runsc string) (string, error) {
	return run(ctx, nil, nil, runsc, "--version")
}
