package update

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// The root step of a .deb of Knoll 0.2.24 and older: its updater may still use them once. The newer
// packages have the root helper instead.
const (
	DebHelperPath = "/usr/lib/knoll/knoll-update-helper"
	PolkitAction  = "org.knoll.update"
)

const systemctlPath = "/usr/bin/systemctl"

// UserServiceActive reports whether knoll.service of this user runs: an install of the .deb restarts it
// (DebHelper.restartUserService). When systemd does not tell it, the answer is true: then the update waits for the jobs.
// run nil is ExecRunner.
func UserServiceActive(ctx context.Context, run Runner) bool {
	if run == nil {
		run = ExecRunner
	}
	err := run(ctx, Command{Path: systemctlPath, Args: []string{"--user", "is-active", "--quiet", "knoll.service"}}, nil)
	var exit interface{ ExitCode() int }
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false // no systemd
	case errors.As(err, &exit):
		return exit.ExitCode() != 3 && exit.ExitCode() != 4 // 3: not active, 4: no such unit
	}
	return true
}

// DebSystem is what the root step of a .deb update can use on this machine.
type DebSystem struct {
	Helper      string // DebHelperPath when it is installed, else ""
	Pkexec      string // "" when missing
	Pkcheck     string
	Sudo        string
	PID         int  // the process that polkit checks: this one
	RootHelper  bool // the root helper answers this user
	SetupSilent bool // the root helper can be set up without a prompt (root, sudo -n)
	SetupPrompt bool // the root helper can be set up with one prompt on this desktop or terminal
}

// HostDebSystem is the DebSystem of this machine through r; terminal: the caller runs in a terminal.
func HostDebSystem(r *Root, terminal bool) DebSystem {
	look := func(name string) string {
		p, _ := exec.LookPath(name)
		return p
	}
	s := DebSystem{Pkexec: look("pkexec"), Pkcheck: look("pkcheck"), Sudo: look("sudo"), PID: os.Getpid()}
	if isExecutable(DebHelperPath) {
		s.Helper = DebHelperPath
	}
	ctx := context.Background()
	if s.RootHelper = r.Ready(ctx, roothelper.OpDebInstall); !s.RootHelper {
		s.SetupSilent, s.SetupPrompt = r.setupWays(ctx, terminal)
	}
	return s
}

// Ways to get root for dpkg (DebAccess.Way), in the order Knoll tries them.
const (
	DebRootHelper   = "root-helper" // the root helper installs the .deb
	DebSetup        = "root-setup"  // set up the root helper first (DebAccess.Prompt: with one prompt), then DebRootHelper
	DebPasswordless = "pkexec"      // a package of 0.2.24 or older: polkit allows its knoll-update-helper without a password
	DebSudo         = "sudo"        // a package of 0.2.24 or older: sudo -n allows its installer
	DebManual       = "manual"      // nothing works without a question: set up the root helper, or run the command
)

// DebAccess is how the .deb gets installed.
type DebAccess struct {
	Way    string
	Prompt bool     // DebSetup: the setup asks for a password once
	argv   []string // the command before the path of the .deb
	helper bool     // argv runs knoll-update-helper (not dpkg -i)
}

// RootSetup reports whether the install waits for (or starts with) the setup of the root helper.
func (a DebAccess) RootSetup() bool { return a.Way == DebManual || a.Way == DebSetup && a.Prompt }

// Command installs deb with argv; zero for the other ways.
func (a DebAccess) Command(deb string) Command {
	if len(a.argv) == 0 {
		return Command{}
	}
	return Command{Path: a.argv[0], Args: append(append([]string(nil), a.argv[1:]...), deb)}
}

// ChooseDebAccess picks the way to install a .deb. prompt allows the one-time setup of the root helper
// with a password dialog (never in auto mode). It runs pkcheck and `sudo -n -l`, nothing else.
func ChooseDebAccess(ctx context.Context, run Runner, s DebSystem, prompt bool) DebAccess {
	if run == nil {
		run = ExecRunner
	}
	switch {
	case s.RootHelper:
		return DebAccess{Way: DebRootHelper}
	case s.SetupSilent:
		return DebAccess{Way: DebSetup}
	}
	installer := []string{"/usr/bin/dpkg", "-i"}
	if s.Helper != "" {
		installer = []string{s.Helper}
	}
	if s.Helper != "" && s.Pkexec != "" && s.Pkcheck != "" {
		check := Command{Path: s.Pkcheck, Args: []string{"--action-id", PolkitAction, "--process", strconv.Itoa(s.PID)}}
		if run(ctx, check, nil) == nil {
			return DebAccess{Way: DebPasswordless, argv: []string{s.Pkexec, "--disable-internal-agent", s.Helper}, helper: true}
		}
	}
	if s.Sudo != "" {
		argv := append([]string{s.Sudo, "-n"}, installer...)
		if run(ctx, Command{Path: s.Sudo, Args: append([]string{"-n", "-l"}, installer...)}, nil) == nil {
			return DebAccess{Way: DebSudo, argv: argv, helper: s.Helper != ""}
		}
	}
	if prompt && s.SetupPrompt {
		return DebAccess{Way: DebSetup, Prompt: true}
	}
	return DebAccess{Way: DebManual}
}

// ErrManual means no way to install the .deb works without a question: set up the root helper first.
var ErrManual = errors.New("Knoll has no root access here: set up root access once (knoll root-helper setup), then update again")

// WriteSums puts SHA256SUMS and SHA256SUMS.sig into dir, next to the downloads: the root helper checks them.
func WriteSums(dir string, ss *SignedSums) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, b := range map[string][]byte{"SHA256SUMS": ss.Sums, "SHA256SUMS.sig": ss.Sig} {
		if err := writeFileAtomic(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Deb installs the verified .deb with a, then checks that the knoll next to p.Target reports v.
func (r PkgRun) Deb(ctx context.Context, p Plan, a DebAccess, deb string, v Version) error {
	r.step(StepInstall, -1)
	switch a.Way {
	case DebRootHelper:
		if err := r.Root.client().Call(ctx, roothelper.OpDebInstall, roothelper.DebArgs{Deb: deb}, nil, r.line); err != nil {
			return fmt.Errorf("install the package with the root helper: %w", err)
		}
	case DebPasswordless, DebSudo:
		if err := runTail(ctx, r.runner(), a.Command(deb), r.line); err != nil {
			return fmt.Errorf("install the package%s: %w", exitReason(err, a.helper), err)
		}
	default:
		return ErrManual
	}
	bin := "/usr/bin/knoll"
	if p.Target != "" {
		bin = filepath.Join(filepath.Dir(p.Target), "knoll")
	}
	r.step(StepVerify, -1)
	return checkVersionRun(ctx, r.runner(), bin, v)
}

// exitReason explains the exit status of pkexec and, when helper is set, of knoll-update-helper.
func exitReason(err error, helper bool) string {
	var ec interface{ ExitCode() int }
	if !errors.As(err, &ec) {
		return ""
	}
	code := ec.ExitCode()
	if code == 126 || code == 127 {
		return " (polkit did not allow it: no password was given)"
	}
	if !helper {
		return ""
	}
	switch code {
	case HelperUsage:
		return " (the helper refused its arguments)"
	case HelperFileRefused:
		return " (the helper refused the file: a link, not a file, or another owner)"
	case HelperSignatureRefused:
		return " (the helper refused the file: signature or checksum)"
	case HelperPackageRefused:
		return " (the helper refused the package: not knoll, or not newer)"
	}
	return ""
}

// HelperError is a refusal or failure of the release checks of the root helper (and of knoll-update-helper
// of 0.2.24 and older), with its exit code.
type HelperError struct {
	Code int
	Msg  string
}

func (e *HelperError) Error() string { return e.Msg }

func helperErr(code int, format string, args ...any) error {
	return &HelperError{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Size limits of the files the helper reads.
const (
	maxDeb  = 1 << 30
	maxSums = 1 << 20
	maxSig  = 4 << 10
)

// Exit codes of knoll-update-helper.
const (
	HelperFailed           = 1 // not root, dpkg failed, or another error
	HelperUsage            = 2 // not exactly one argument, or not an absolute path of a .deb
	HelperFileRefused      = 3 // a symlink, not a regular file, another owner, SHA256SUMS missing
	HelperSignatureRefused = 4 // the signature of SHA256SUMS or the checksum of the .deb does not verify
	HelperPackageRefused   = 5 // not the knoll package, or not newer than the installed one
)
