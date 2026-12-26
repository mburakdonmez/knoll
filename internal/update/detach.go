package update

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// UpdaterHost is how the process that starts the updater runs.
type UpdaterHost struct {
	GOOS        string
	SystemdUnit string // the systemd unit of this process; "" when none
	SystemdUser bool   // the user manager runs SystemdUnit
	Root        bool
	SystemdRun  string // the systemd-run program; "" when none
}

// HostUpdaterHost describes this process.
func HostUpdaterHost(goos string) UpdaterHost {
	h := UpdaterHost{GOOS: goos, Root: os.Geteuid() == 0}
	if goos != "linux" || os.Getenv("INVOCATION_ID") == "" {
		return h
	}
	b, _ := os.ReadFile("/proc/self/cgroup")
	h.SystemdUnit, h.SystemdUser = systemdUnit(string(b))
	if p, err := exec.LookPath("systemd-run"); err == nil {
		h.SystemdRun = p
	}
	return h
}

// updaterEnvKeys are the variables a transient unit gets: systemd-run starts it with an empty environment.
var updaterEnvKeys = []string{"PATH", "HOME", "USER", "LANG", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", TokenEnv}

// UpdaterArgs are the arguments of `knoll update run`.
func UpdaterArgs(home, id string) []string {
	return []string{"update", "run", "--job", id, "--home", home}
}

// UpdaterLaunch starts the updater exe for run id, detached. Under a systemd service it is the transient unit named
// unit (systemd true): a service restart stops every process in the cgroup, also one in its own session.
func UpdaterLaunch(h UpdaterHost, exe, home, id, unit string, environ []string) (l Launch, systemd bool) {
	args := UpdaterArgs(home, id)
	if h.GOOS != "linux" || h.SystemdUnit == "" || h.SystemdRun == "" || (!h.SystemdUser && !h.Root) {
		return Launch{Path: exe, Args: args}, false
	}
	sd := []string{"--collect", "--quiet", "--unit=" + unit,
		"--description=Knoll updater", "--property=KillMode=process"}
	if h.SystemdUser {
		sd = append([]string{"--user"}, sd...)
	}
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "KNOLL_") || strings.HasPrefix(k, "HOMEBREW_") || containsString(updaterEnvKeys, k) {
			sd = append(sd, "--setenv="+kv)
		}
	}
	sd = append(sd, "--", exe)
	return Launch{Path: h.SystemdRun, Args: append(sd, args...)}, true
}

// updaterExeName is the name of the updater copy.
func updaterExeName(goos string) string {
	if goos == "windows" {
		return "knoll.exe"
	}
	return "knoll"
}

// UpdaterUnit is the transient systemd unit of the updater of run id; installed: the updater of this installation.
func UpdaterUnit(id string, installed bool) string {
	u := "knoll-updater-" + strings.ReplaceAll(id, "_", "-")
	if installed {
		u += "-installed"
	}
	return u
}

// InstalledUpdater copies exe (the installed knoll) into the folder of run id, so a swap of exe or an
// unmounted AppImage cannot touch it. It returns the copy.
func InstalledUpdater(exe, home, id, goos string) (string, error) {
	dir := filepath.Join(UpdaterDir(home, id), "installed")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cp := filepath.Join(dir, updaterExeName(goos))
	if err := copyFile(exe, cp, 0o755); err != nil {
		return "", fmt.Errorf("copy the updater: %w", err)
	}
	return cp, nil
}

// LaunchUpdater starts the updater binary exe for run id, detached, in the transient systemd unit unit when it can.
func LaunchUpdater(h UpdaterHost, exe, home, id, unit string) error {
	l, systemd := UpdaterLaunch(h, exe, home, id, unit, os.Environ())
	if !systemd {
		_, err := StartDetached(l)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, l.Path, l.Args...).CombinedOutput()
	if err == nil {
		return nil
	}
	// No user manager or bus after all: a child in its own session works until the service restarts.
	if _, err2 := StartDetached(Launch{Path: exe, Args: UpdaterArgs(home, id)}); err2 != nil {
		return fmt.Errorf("systemd-run: %v: %s; start: %w", err, strings.TrimSpace(string(out)), err2)
	}
	return nil
}

// InProcess is a Config.StartUpdater that runs the updater in this process, with sys (tests and embedders).
func InProcess(home string, sys UpdaterSys) func(exe, id string) error {
	return func(exe, id string) error {
		f, err := ReadRun(home, id)
		if err != nil {
			return err
		}
		u := &Updater{Home: home, Req: f.Request, Sys: sys, Exe: exe}
		go u.Run(context.Background())
		return nil
	}
}
