package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// RootOps are the engine operations of the root helper: the built-in engine service and the gVisor
// steps of Docker Engine. Each one checks its arguments; release files must match the checksums built into Knoll.
type RootOps struct {
	Proc      string // default /proc: the running dockerd processes
	GVisorDir string // default linuxGVisorDir
	UnitDir   string // default /etc/systemd/system
	// DaemonJSON is the daemon.json of the built-in engine name (default /etc/<name>/daemon.json).
	DaemonJSON func(name string) string
	// Run runs a program as root; line gets each output line (default exec).
	Run func(ctx context.Context, stdin []byte, line func(string), name string, args ...string) error
}

// Add puts the operations into h.
func (o RootOps) Add(h roothelper.Handlers) {
	h[roothelper.OpEngineSetup] = o.engineSetup
	h[roothelper.OpEngineSystemctl] = o.engineSystemctl
	h[roothelper.OpEngineRemove] = o.engineRemove
	h[roothelper.OpEngineConfig] = o.engineConfig
	h[roothelper.OpEngineReload] = o.engineReload
	h[roothelper.OpEngineGVisorSwap] = o.engineGVisorSwap
	h[roothelper.OpEngineGVisorRollback] = o.engineGVisorRollback
	h[roothelper.OpEngineGVisorPrune] = o.engineGVisorPrune
	h[roothelper.OpDockerConfigRead] = o.dockerConfigRead
	h[roothelper.OpDockerConfigSet] = o.dockerConfigSet
	h[roothelper.OpDockerRestart] = o.dockerRestart
	h[roothelper.OpGVisorInstall] = o.gvisorInstall
	h[roothelper.OpGVisorPrune] = o.gvisorPrune
}

func (o RootOps) withDefaults() RootOps {
	if o.Proc == "" {
		o.Proc = "/proc"
	}
	if o.GVisorDir == "" {
		o.GVisorDir = linuxGVisorDir
	}
	if o.UnitDir == "" {
		o.UnitDir = "/etc/systemd/system"
	}
	if o.DaemonJSON == nil {
		o.DaemonJSON = func(name string) string { return linuxConfig{Name: name}.etc() + "/daemon.json" }
	}
	if o.Run == nil {
		o.Run = execRoot
	}
	return o
}

func execRoot(ctx context.Context, stdin []byte, line func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" && line != nil {
			line(l)
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %v: %s", name, err, lastLines(string(out), 3))
	}
	return nil
}

var (
	engineNameRe = regexp.MustCompile(`^knoll-[a-z0-9][a-z0-9-]{0,39}$`)
	groupNameRe  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	bridgeNameRe = regexp.MustCompile(`^[a-z0-9_-]{1,15}$`)
	releaseRe    = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$`)
	unitRe       = regexp.MustCompile(`^[A-Za-z0-9@_.:-]+\.service$`)
)

// engineConfig is the linuxConfig of the host engine of a, for the caller as the owner of its socket.
func (o RootOps) engineCfg(c *roothelper.Call, a roothelper.EngineArgs, full bool) (linuxConfig, error) {
	if !engineNameRe.MatchString(a.Name) {
		return linuxConfig{}, refused("%q is not a name of the built-in engine", a.Name)
	}
	cfg := linuxConfig{Name: a.Name, Group: a.Group, Bridge: a.Bridge, Subnet: a.Subnet, Firewall: firewallNft, Init: initSystemd, Polkit: true}
	if c.Caller.UID != 0 {
		cfg.Owner = c.Caller.Name
	}
	if !groupNameRe.MatchString(a.Group) {
		return cfg, refused("%q is not a group name", a.Group)
	}
	if full {
		if !bridgeNameRe.MatchString(a.Bridge) {
			return cfg, refused("%q is not a bridge name", a.Bridge)
		}
		if _, _, err := cfg.network(); err != nil {
			return cfg, refused("%v", err)
		}
	}
	return cfg, nil
}

// installed refuses a unit that the setup of the built-in engine did not write.
func (o RootOps) installed(name string) error {
	if !engineNameRe.MatchString(name) {
		return refused("%q is not a name of the built-in engine", name)
	}
	if _, err := os.Stat(filepath.Join(o.UnitDir, name+".service")); err != nil {
		return refused("%s.service is not set up", name)
	}
	return nil
}

// copyCaller copies the regular file src (not a link, owned by uid or root) into dir.
func copyCaller(src, dir string, uid int) (string, error) {
	if !filepath.IsAbs(src) || filepath.Clean(src) != src {
		return "", refused("%q is not a clean absolute path", src)
	}
	f, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", refused("%v", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || (int(st.Uid) != uid && st.Uid != 0) {
		return "", refused("%s is not a regular file of the caller", src)
	}
	dst := filepath.Join(dir, filepath.Base(src))
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, f)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return dst, err
}

// checkedArtifact copies a downloaded release file and checks it against one of the artifacts.
func checkedArtifact(c *roothelper.Call, src, dir string, arts ...artifact) (string, error) {
	for _, a := range arts {
		if filepath.Base(src) != a.Name {
			continue
		}
		cp, err := copyCaller(src, dir, c.Caller.UID)
		if err != nil {
			return "", err
		}
		if err := verifyFile(cp, a); err != nil {
			return "", roothelper.Errorf(roothelper.CodeSignature, "%v", err)
		}
		return cp, nil
	}
	return "", refused("%s is not a release file that this Knoll pins", filepath.Base(src))
}

func (o RootOps) engineSetup(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	cfg, err := o.engineCfg(c, a, true)
	if err != nil {
		return nil, err
	}
	da, ga, err := (&linuxPlatform{}).artifacts()
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "knoll-engine-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	docker, err := checkedArtifact(c, a.Docker, work, da)
	if err != nil {
		return nil, err
	}
	gv, err := checkedArtifact(c, a.GVisor, work, ga)
	if err != nil {
		return nil, err
	}
	bin := filepath.Join(work, "bin")
	if err := extract(docker, bin, dockerMembers); err != nil {
		return nil, err
	}
	if err := extract(gv, bin, gvisorMembers); err != nil {
		return nil, err
	}
	c.Line("The checksums of " + da.Name + " and " + ga.Name + " verify")
	script, err := cfg.setupScript(bin)
	if err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, []byte(script), c.Line, "/bin/sh", "-s")
}

func (o RootOps) engineSystemctl(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if !slices.Contains([]string{"start", "stop", "restart"}, a.Verb) {
		return nil, refused("%q is not start, stop or restart", a.Verb)
	}
	if err := o.installed(a.Name); err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, nil, c.Line, "systemctl", "--no-ask-password", a.Verb, a.Name+".service")
}

func (o RootOps) engineRemove(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	cfg, err := o.engineCfg(c, a, false)
	if err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, []byte(cfg.removeScript()), c.Line, "/bin/sh", "-s")
}

// engineConfig writes the daemon.json of the built-in engine. It accepts only the file that
// fixDaemonJSON makes of the current one: the runsc arguments of this Knoll.
func (o RootOps) engineConfig(_ context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if err := o.installed(a.Name); err != nil {
		return nil, err
	}
	path := o.DaemonJSON(a.Name)
	cur, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fixed, _, err := fixDaemonJSON(cur)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(fixed, a.Config) {
		return nil, refused("the new daemon.json changes more than the runsc arguments of this Knoll")
	}
	return nil, writeRootFile(path, a.Config, false)
}

func (o RootOps) engineReload(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if err := o.installed(a.Name); err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, nil, c.Line, "systemctl", "--no-ask-password", "kill", "-s", "HUP", "--kill-whom=main", a.Name+".service")
}

// gvisorReleases checks the engine and the release names of a gVisor step of the built-in engine.
func (o RootOps) gvisorReleases(a *roothelper.EngineArgs, releases ...string) (linuxConfig, error) {
	if err := o.installed(a.Name); err != nil {
		return linuxConfig{}, err
	}
	for _, r := range releases {
		if !gvisorReleaseRe.MatchString(r) {
			return linuxConfig{}, refused("%q is not a gVisor release", r)
		}
	}
	return linuxConfig{Name: a.Name}, nil
}

// engineGVisorSwap places the gVisor release that this Knoll pins (its archive checked against the
// built-in checksum) and points bin/runsc of the built-in engine to it.
func (o RootOps) engineGVisorSwap(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	cfg, err := o.gvisorReleases(&a, a.From, a.To)
	if err != nil {
		return nil, err
	}
	if a.To != gvisorRelease {
		return nil, refused("gVisor %s is not the release that this helper pins (%s)", a.To, gvisorRelease)
	}
	art, err := gvisorArtifact(linuxArch())
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "knoll-gvisor-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	tarball, err := checkedArtifact(c, a.GVisor, work, art)
	if err != nil {
		return nil, err
	}
	src := filepath.Join(work, "src")
	if err := unpackRunsc(tarball, src); err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, []byte(cfg.gvisorSwapScript(a.From, a.To, src)), c.Line, "/bin/sh", "-s")
}

func (o RootOps) engineGVisorRollback(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	cfg, err := o.gvisorReleases(&a, a.From, a.To)
	if err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, []byte(cfg.gvisorRollbackScript(a.From, a.To)), c.Line, "/bin/sh", "-s")
}

func (o RootOps) engineGVisorPrune(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.EngineArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	cfg, err := o.gvisorReleases(&a, a.To)
	if err != nil {
		return nil, err
	}
	return nil, o.Run(ctx, []byte(cfg.gvisorPruneScript(a.To)), c.Line, "/bin/sh", "-s")
}

// writeRootFile writes data to path: in place when it exists (keeps its mode and owner), else as a new
// root-owned 0644 file.
func writeRootFile(path string, data []byte, inPlace bool) error {
	if inPlace {
		if _, err := os.Stat(path); err == nil {
			return os.WriteFile(path, data, 0o644)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".knoll-new"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// dockerds are the daemon configs of the running dockerd processes of system units, with their unit.
func (o RootOps) dockerds() map[string]string {
	out := map[string]string{}
	ents, err := os.ReadDir(o.Proc)
	if err != nil {
		return out
	}
	for _, e := range ents {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(o.Proc, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "dockerd" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(o.Proc, e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		_, config := dockerdArgs(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"))
		cg, err := os.ReadFile(filepath.Join(o.Proc, e.Name(), "cgroup"))
		if err != nil {
			continue
		}
		if unit, user := serviceUnit(string(cg)); unit != "" && !user {
			out[config] = unit
		}
	}
	return out
}

func (o RootOps) dockerConfigPath(c *roothelper.Call) (roothelper.DockerConfigArgs, error) {
	var a roothelper.DockerConfigArgs
	if err := c.Decode(&a); err != nil {
		return a, err
	}
	if _, ok := o.dockerds()[a.Path]; !ok || !filepath.IsAbs(a.Path) {
		return a, refused("%s is not the daemon config of a running Docker Engine service", a.Path)
	}
	return a, nil
}

func (o RootOps) dockerConfigRead(_ context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	a, err := o.dockerConfigPath(c)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(a.Path)
	if errors.Is(err, os.ErrNotExist) {
		return roothelper.DockerConfigResult{}, nil
	}
	if err != nil {
		return nil, err
	}
	return roothelper.DockerConfigResult{Exists: true, Data: b}, nil
}

// dockerConfigSet writes the daemon config. The change may only touch runtimes: a runsc of this
// Knoll (in GVisorDir), or a runtime of the current config or of its .bak-knoll copy.
func (o RootOps) dockerConfigSet(_ context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	a, err := o.dockerConfigPath(c)
	if err != nil {
		return nil, err
	}
	cur, err := os.ReadFile(a.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	exists := err == nil
	bak, _ := os.ReadFile(a.Path + ".bak-knoll")
	next := a.Data
	if a.Remove {
		next = nil
	}
	if err := checkDockerConfig(cur, next, bak, o.GVisorDir); err != nil {
		return nil, err
	}
	if a.Backup && exists {
		if err := writeRootFile(a.Path+".bak-knoll", cur, false); err != nil {
			return nil, err
		}
	}
	if a.Remove {
		if err := os.Remove(a.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, nil
	}
	return nil, writeRootFile(a.Path, next, true)
}

func (o RootOps) dockerRestart(ctx context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.DockerRestartArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	ok := false
	for _, unit := range o.dockerds() {
		ok = ok || unit == a.Unit
	}
	if !ok || !unitRe.MatchString(a.Unit) {
		return nil, refused("%q is not the unit of a running Docker Engine", a.Unit)
	}
	return nil, o.Run(ctx, nil, c.Line, "systemctl", "--no-ask-password", "restart", a.Unit)
}

func (o RootOps) gvisorInstall(_ context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.GVisorArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if !releaseRe.MatchString(a.Release) {
		return nil, refused("%q is not a gVisor release", a.Release)
	}
	var arts []artifact
	for _, arch := range []string{"x86_64", "aarch64"} {
		if art, err := gvisorArtifact(arch); err == nil {
			arts = append(arts, art)
		}
	}
	work, err := os.MkdirTemp("", "knoll-gvisor-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	tarball, err := checkedArtifact(c, a.Tarball, work, arts...)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.GVisorDir, 0o755); err != nil {
		return nil, err
	}
	dest := filepath.Join(o.GVisorDir, a.Release)
	if err := unpackRunsc(tarball, dest); err != nil {
		return nil, err
	}
	if err := filepath.Walk(dest, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(p, fi.Mode().Perm()&^0o022)
	}); err != nil {
		return nil, err
	}
	c.Line("Installed gVisor " + a.Release + " in " + dest)
	return roothelper.GVisorResult{Runsc: filepath.Join(dest, "runsc")}, nil
}

func (o RootOps) gvisorPrune(_ context.Context, c *roothelper.Call) (any, error) {
	o = o.withDefaults()
	var a roothelper.GVisorArgs
	if err := c.Decode(&a); err != nil {
		return nil, err
	}
	if a.Keep == "" {
		return nil, os.RemoveAll(o.GVisorDir)
	}
	if !releaseRe.MatchString(a.Keep) {
		return nil, refused("%q is not a gVisor release", a.Keep)
	}
	ents, err := os.ReadDir(o.GVisorDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if e.Name() != a.Keep {
			if err := os.RemoveAll(filepath.Join(o.GVisorDir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}
