package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// A system install is a knoll binary that this user cannot replace, for example /usr/local/bin/knoll
// of `install.sh --system`. The updater replaces it with a few root commands (RootStep) and restarts
// the system services that run it. It never runs a Knoll binary as root.

// Ways to get root for a system install (RootAccess.Way), in the order Knoll tries them.
const (
	RootHelper = "helper"     // the root helper replaces the binary and restarts the services
	RootSetup  = "root-setup" // set up the root helper first (RootStep.Prompt: with one prompt), then RootHelper
	RootSudo   = "sudo"       // no root helper, but a sudo rule allows each root command without a password
	RootManual = "manual"     // nothing works without a question: set up the root helper (ManualCommand)
	// Ways of run files of Knoll 0.2.24 and older. The updater still runs them, and sets up the helper with the same root.
	RootPrompt = "sudo-prompt"
	RootPkexec = "pkexec"
)

// ManualCommand sets up the root helper on that machine (one password prompt); then Knoll updates from anywhere.
const ManualCommand = "knoll root-helper setup"

// Suffixes of the files next to the target of a system install.
const (
	rootNewSuffix    = ".new"
	rootBackupSuffix = ".knoll-backup"
)

// SystemStagePath is where the manager puts the checked new binary of a system install. The path does
// not change between versions, so that a sudo rule can name the exact command.
func SystemStagePath(home string) string { return filepath.Join(home, "updates", "system", "knoll") }

// RootTools are the programs of the root commands, with their full paths (a sudo rule names them).
type RootTools struct {
	Sudo      string `json:"sudo,omitempty"`
	Pkexec    string `json:"pkexec,omitempty"`
	Sh        string `json:"sh,omitempty"`
	Install   string `json:"install"`
	Mv        string `json:"mv"`
	Cp        string `json:"cp"`
	Rm        string `json:"rm"`
	Systemctl string `json:"systemctl,omitempty"`
}

// HostRootTools finds the programs on this machine.
func HostRootTools() RootTools {
	look := func(name string, paths ...string) string {
		for _, p := range paths {
			if isExecutable(p) {
				return p
			}
		}
		p, _ := exec.LookPath(name)
		return p
	}
	return RootTools{
		Sudo: look("sudo", "/usr/bin/sudo"), Pkexec: look("pkexec", "/usr/bin/pkexec"), Sh: look("sh", "/bin/sh"),
		Install: look("install", "/usr/bin/install"), Mv: look("mv", "/bin/mv", "/usr/bin/mv"),
		Cp: look("cp", "/bin/cp", "/usr/bin/cp"), Rm: look("rm", "/bin/rm", "/usr/bin/rm"),
		Systemctl: look("systemctl", "/usr/bin/systemctl", "/bin/systemctl"),
	}
}

// SystemUnit is a system service that runs the binary of a system install.
type SystemUnit struct {
	Name string `json:"name"` // for example knoll-relay.service
	// Relay is the relay listener of a relay host (http://127.0.0.1:7780): the health check reads the
	// version at /api/v1/relay/info. "": the check only waits until the service is active.
	Relay string `json:"relay,omitempty"`
}

// RootStep is the root part of a system install, in the run request (RunRequest.Root).
type RootStep struct {
	Way    string       `json:"way"`              // RootSudo, RootPrompt or RootPkexec
	Staged string       `json:"staged"`           // the checked new binary (SystemStagePath)
	Sum    string       `json:"sum,omitempty"`    // the SHA-256 of Staged
	Mode   uint32       `json:"mode"`             // the permissions of the target
	UID    int          `json:"uid"`              // the owner of the target
	GID    int          `json:"gid"`              // the group of the target
	Units  []SystemUnit `json:"units,omitempty"`  // the system services that run the target
	Tools  RootTools    `json:"tools"`            // the programs of the root commands
	Target string       `json:"target,omitempty"` // the binary to replace
	// Archive (RootHelper): the release archive that the helper checks and installs; SHA256SUMS and its signature are next to it.
	Archive string `json:"archive,omitempty"`
	// Prompt (RootSetup): the setup of the root helper asks for a password once. Not in the request.
	Prompt bool `json:"-"`
	// Refused is the root command that `sudo -n` refuses while it allows the commands before it: a
	// sudo rule that misses it. Only for the reason in the status; not in the request.
	Refused string `json:"-"`
}

// The root commands, without sudo or pkexec in front.
func (s *RootStep) backupCmd() []string {
	return []string{s.Tools.Cp, "-p", s.Target, s.Target + rootBackupSuffix}
}

func (s *RootStep) copyCmd() []string {
	return []string{s.Tools.Install, "-m", fmt.Sprintf("%04o", s.Mode&0o7777), "-o", strconv.Itoa(s.UID), "-g", strconv.Itoa(s.GID),
		s.Staged, s.Target + rootNewSuffix}
}

func (s *RootStep) swapCmd() []string {
	return []string{s.Tools.Mv, "-f", s.Target + rootNewSuffix, s.Target}
}

func (s *RootStep) dropNewCmd() []string { return []string{s.Tools.Rm, "-f", s.Target + rootNewSuffix} }

func (s *RootStep) restoreCmd() []string {
	return []string{s.Tools.Mv, "-f", s.Target + rootBackupSuffix, s.Target}
}

func (s *RootStep) dropBackupCmd() []string {
	return []string{s.Tools.Rm, "-f", s.Target + rootBackupSuffix}
}

func (s *RootStep) restartCmd(unit string) []string {
	return []string{s.Tools.Systemctl, "restart", unit}
}

// Commands are all root commands that an update can run: a sudo rule must allow each of them.
func (s *RootStep) Commands() [][]string {
	cmds := [][]string{s.backupCmd(), s.copyCmd(), s.swapCmd(), s.dropNewCmd(), s.restoreCmd(), s.dropBackupCmd()}
	for _, u := range s.Units {
		cmds = append(cmds, s.restartCmd(u.Name))
	}
	return cmds
}

// argv is the root command c as this way runs it; pkexec runs a list of commands in one shell (one dialog).
func (s *RootStep) argv(cmds ...[]string) Command {
	switch s.Way {
	case RootPkexec:
		var b strings.Builder
		b.WriteString("set -e")
		for _, c := range cmds {
			b.WriteByte('\n')
			for i, a := range c {
				if i > 0 {
					b.WriteByte(' ')
				}
				b.WriteString(shellQuote(a))
			}
		}
		return Command{Path: s.Tools.Pkexec, Args: []string{"--disable-internal-agent", s.Tools.Sh, "-c", b.String()}}
	case RootPrompt:
		return Command{Path: s.Tools.Sudo, Args: cmds[0]}
	}
	return Command{Path: s.Tools.Sudo, Args: append([]string{"-n"}, cmds[0]...)}
}

// runRoot runs the root commands in order: one sudo each, or one pkexec for all.
func (s *RootStep) runRoot(ctx context.Context, run Runner, line func(string), cmds ...[]string) error {
	if s.Way == RootPkexec {
		return runTail(ctx, run, s.argv(cmds...), line)
	}
	for _, c := range cmds {
		if err := runTail(ctx, run, s.argv(c), line); err != nil {
			return err
		}
	}
	return nil
}

// RootAccess is how a system install gets root.
type RootAccess struct {
	Way     string
	Prompt  bool   // RootSetup: the setup asks for a password once
	Refused string // the command that `sudo -n` refuses after it allowed the ones before it
}

// RootSystem is what the root step can use on this machine.
type RootSystem struct {
	Tools       RootTools
	RootHelper  bool // the root helper answers this user, and may replace the target
	SetupSilent bool // the root helper can be set up without a prompt (root, sudo -n)
	SetupPrompt bool // the root helper can be set up with one prompt on this desktop or terminal
}

// HostRootSystem is the RootSystem of this machine through r for the system install at target; terminal:
// the caller runs in a terminal. A helper that may not replace target needs a setup that adds it.
func HostRootSystem(r *Root, target string, terminal bool) RootSystem {
	s := RootSystem{Tools: HostRootTools()}
	ctx := context.Background()
	if s.RootHelper = r.Ready(ctx, roothelper.OpBinaryInstall, target); !s.RootHelper {
		s.SetupSilent, s.SetupPrompt = r.setupWays(ctx, terminal)
	}
	return s
}

// NewRootStep is the root step of the system install of p, with the way that works now. units finds the
// system services of the target (nil: none); pid is the process that asks; prompt allows a password dialog.
func NewRootStep(ctx context.Context, run Runner, p Plan, home string, sys RootSystem,
	units func(ctx context.Context, target string, pid int) ([]SystemUnit, error), pid int, prompt bool) (*RootStep, error) {
	s := &RootStep{Target: p.Target, Staged: SystemStagePath(home), Tools: sys.Tools, Mode: 0o755}
	var errs []error
	if mode, uid, gid, err := fileOwner(p.Target); err == nil {
		s.Mode, s.UID, s.GID = mode, uid, gid
	} else {
		errs = append(errs, fmt.Errorf("read the owner of %s: %w", p.Target, err))
	}
	if units != nil {
		u, err := units(ctx, p.Target, pid)
		if err != nil {
			errs = append(errs, err)
		}
		s.Units = u
	}
	a := ChooseRootAccess(ctx, run, sys, s, prompt)
	s.Way, s.Prompt, s.Refused = a.Way, a.Prompt, a.Refused
	return s, errors.Join(errs...)
}

// HostUnits finds the system services of a system install on this machine: systemd on Linux, none elsewhere.
func HostUnits(run Runner) func(ctx context.Context, target string, pid int) ([]SystemUnit, error) {
	if runtime.GOOS != "linux" {
		return nil
	}
	return func(ctx context.Context, target string, pid int) ([]SystemUnit, error) {
		return DiscoverUnits(ctx, run, target, pid)
	}
}

// rootWayLabel names the way in a step label.
func rootWayLabel(way string) string {
	switch way {
	case RootPkexec:
		return "pkexec"
	case RootSudo, RootPrompt:
		return "sudo"
	}
	return "root helper"
}

// ChooseRootAccess picks the way to run the root step of s. prompt allows the one-time setup of the root
// helper with a password dialog (Update now in a local session, `knoll update`). It runs only `sudo -n -l`.
func ChooseRootAccess(ctx context.Context, run Runner, sys RootSystem, s *RootStep, prompt bool) RootAccess {
	if run == nil {
		run = ExecRunner
	}
	switch {
	case sys.RootHelper:
		return RootAccess{Way: RootHelper}
	case sys.SetupSilent:
		return RootAccess{Way: RootSetup}
	}
	t := sys.Tools
	if t.Install == "" || t.Mv == "" || t.Cp == "" || t.Rm == "" || (len(s.Units) > 0 && t.Systemctl == "") {
		if prompt && sys.SetupPrompt {
			return RootAccess{Way: RootSetup, Prompt: true}
		}
		return RootAccess{Way: RootManual}
	}
	refused := ""
	if t.Sudo != "" {
		ok := true
		for i, c := range s.Commands() {
			if run(ctx, Command{Path: t.Sudo, Args: append([]string{"-n", "-l"}, c...)}, nil) != nil {
				if i > 0 { // sudo allows the commands before it: a rule that misses this one
					refused = strings.Join(c, " ")
				}
				ok = false
				break
			}
		}
		if ok {
			return RootAccess{Way: RootSudo}
		}
	}
	if prompt && sys.SetupPrompt {
		return RootAccess{Way: RootSetup, Prompt: true, Refused: refused}
	}
	return RootAccess{Way: RootManual, Refused: refused}
}

// systemDetail is the one line of the system install s for the UI, when it gets root this way.
func systemDetail(s *RootStep, way string) string {
	dir := filepath.Dir(s.Target)
	switch way {
	case RootManual:
		return fmt.Sprintf("Knoll cannot write to %s, and its root access is not set up yet: set up root access on this machine once", dir)
	case RootSetup:
		if s.Prompt {
			return fmt.Sprintf("Installed in %s: Knoll sets up its root access first (one password prompt), then never asks again", dir)
		}
	}
	how := "its root helper"
	if way == RootSudo {
		how = "sudo"
	}
	text := fmt.Sprintf("Installed in %s: Knoll replaces it with %s", dir, how)
	if n := unitNames(s.Units); n != "" {
		text += " and restarts " + n
	}
	return text
}

// unitNames is "a.service", "a.service and b.service" or "3 services".
func unitNames(units []SystemUnit) string {
	switch len(units) {
	case 0:
		return ""
	case 1:
		return units[0].Name
	case 2:
		return units[0].Name + " and " + units[1].Name
	}
	return fmt.Sprintf("%d services", len(units))
}

// FileSum is the SHA-256 of the file at path, in hex.
func FileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DiscoverUnits finds the active system services whose ExecStart runs target (systemd only). pid is the
// process that asked for the update: its own unit restarts the usual way, so it is not in the list.
func DiscoverUnits(ctx context.Context, run Runner, target string, pid int) ([]SystemUnit, error) {
	if run == nil {
		run = ExecRunner
	}
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		return nil, nil // no systemd
	}
	list, err := output(ctx, run, Command{Path: systemctl, Args: []string{
		"list-units", "--type=service", "--state=active", "--no-legend", "--plain", "--no-pager"}})
	if err != nil {
		return nil, fmt.Errorf("list the services: %w", err)
	}
	var names []string
	for _, line := range strings.Split(list, "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasSuffix(f[0], ".service") {
			names = append(names, f[0])
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	show, err := output(ctx, run, Command{Path: systemctl, Args: append([]string{
		"show", "-p", "Id", "-p", "ExecStart", "-p", "Environment", "-p", "MainPID", "--"}, names...)})
	if err != nil {
		return nil, fmt.Errorf("read the services: %w", err)
	}
	return parseUnits(show, target, pid), nil
}

// unitInfo is one unit of `systemctl show`.
type unitInfo struct {
	id      string
	path    string   // ExecStart path
	argv    []string // ExecStart argv
	env     []string
	mainPID int
}

// parseUnits reads the output of `systemctl show -p Id -p ExecStart -p Environment -p MainPID` (units
// separated by an empty line) and returns the units that run target, except the one of pid.
func parseUnits(show, target string, pid int) []SystemUnit {
	var out []SystemUnit
	for _, block := range strings.Split(strings.ReplaceAll(show, "\r", ""), "\n\n") {
		var u unitInfo
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				u.id = v
			case "ExecStart":
				if u.path == "" {
					u.path, u.argv = execStart(v)
				}
			case "Environment":
				u.env = strings.Fields(v)
			case "MainPID":
				u.mainPID, _ = strconv.Atoi(v)
			}
		}
		if u.id == "" || u.path == "" || !samePath(u.path, target) || (pid > 0 && u.mainPID == pid) {
			continue
		}
		out = append(out, SystemUnit{Name: u.id, Relay: relayURL(u.argv, u.env)})
	}
	return out
}

// execStart reads the path and the argv of an ExecStart value:
// "{ path=/usr/local/bin/knoll ; argv[]=/usr/local/bin/knoll serve ; ignore_errors=no ; ... }".
func execStart(v string) (string, []string) {
	field := func(key string) string {
		i := strings.Index(v, key)
		if i < 0 {
			return ""
		}
		rest := v[i+len(key):]
		if j := strings.Index(rest, " ;"); j >= 0 {
			rest = rest[:j]
		}
		return strings.TrimSpace(rest)
	}
	return field("path="), strings.Fields(field("argv[]="))
}

// defaultRelayListen is the relay listener of `knoll serve --relay-host` without --relay-listen (server.DefaultRelayListen).
// A relay home from before listens on 0.0.0.0:7780 (server.LegacyRelayListen): the same URL on this machine.
const defaultRelayListen = "127.0.0.1:7780"

// relayURL is the relay listener of a unit that runs `knoll serve --relay-host`, as a URL on this machine; "" otherwise.
func relayURL(argv, env []string) string {
	relay, listen := false, ""
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "KNOLL_RELAY_HOST":
			relay = v == "1" || v == "true"
		case "KNOLL_RELAY_LISTEN":
			listen = v
		}
	}
	for i, a := range argv {
		switch {
		case a == "--relay-host" || a == "--relay-host=true":
			relay = true
		case a == "--relay-host=false":
			relay = false
		case a == "--relay-listen" && i+1 < len(argv):
			listen = argv[i+1]
		case strings.HasPrefix(a, "--relay-listen="):
			listen = strings.TrimPrefix(a, "--relay-listen=")
		}
	}
	if !relay {
		return ""
	}
	if listen == "" {
		listen = defaultRelayListen
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// RelayVersion is the version that the relay at url answers (GET /api/v1/relay/info).
func RelayVersion(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(url, "/")+"/api/v1/relay/info", nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /api/v1/relay/info: %s", resp.Status)
	}
	var info model.RelayInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", err
	}
	if info.Version == "" {
		return "", errors.New("no version in /api/v1/relay/info")
	}
	return info.Version, nil
}
