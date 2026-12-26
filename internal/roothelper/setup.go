package roothelper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Ways to get root once for the setup of the helper (SetupWay).
const (
	SetupRoot     = "root"     // this process is root (an elevated admin on Windows): no prompt
	SetupSudo     = "sudo"     // sudo -n works: no prompt
	SetupTerminal = "terminal" // sudo asks for the password in this terminal
	SetupPkexec   = "pkexec"   // polkit asks for the password on the Linux desktop
	SetupAdmin    = "admin"    // macOS asks for an administrator password (osascript)
	SetupUAC      = "uac"      // the Windows UAC dialog
)

// DefaultExe is the knoll CLI that a setup runs as root when SetupOptions.Exe is "": the desktop app
// sets it to its bundled knoll. "" is this executable.
var DefaultExe string

// The errors of a setup whose context ended while sudo had the terminal, for example at its password question.
var (
	ErrQuestionEnded   = errors.New("sudo did not finish")
	ErrEndedAfterSetup = errors.New("sudo set up the root helper, but the command did not go on")
)

// SetupSystem is what the setup can use on this machine (HostSetupSystem).
type SetupSystem struct {
	Root           bool
	Sudo           string // the sudo program, "" when missing
	SudoNoPassword bool   // `sudo -n true` works
	Pkexec         string
	Graphical      bool // Linux: DISPLAY or WAYLAND_DISPLAY, so a polkit agent can ask
	GUILogin       bool // macOS: the user has a desktop session, so the admin dialog can show
	Windows        bool
	UID            int
	SID            string // Windows
	Name           string
}

// SetupOptions is one setup of the helper for the user of this process.
type SetupOptions struct {
	Exe      string   // the knoll binary that `root-helper install` runs (a root-owned copy becomes the helper)
	Binaries []string // Knoll binaries that the helper may replace (a system install)
	Prompt   bool     // a password dialog may open on this desktop
	Terminal bool     // sudo may ask in this terminal
	Install  []string // more `root-helper install` flags: a test helper (--config, --socket, --exe, --service, --env)
	Client   *Client  // the helper to wait for (default Default())
	Sys      *SetupSystem
	// Run runs argv as root; terminal: with this terminal. Default: exec (ShellExecute runas for SetupUAC).
	Run func(ctx context.Context, way string, argv []string) error
}

// installArgs is the `knoll root-helper install` command line for the user of s.
func installArgs(o SetupOptions, s SetupSystem) []string {
	argv := []string{o.Exe, "root-helper", "install"}
	if s.Windows {
		argv = append(argv, "--user", s.SID)
	} else {
		argv = append(argv, "--user", strconv.Itoa(s.UID))
	}
	if s.Name != "" {
		argv = append(argv, "--name", s.Name)
	}
	for _, b := range o.Binaries {
		argv = append(argv, "--binary", b)
	}
	return append(argv, o.Install...)
}

// ChooseSetup picks the way to run the setup as root: the argv, or "" and why nothing works here.
func ChooseSetup(o SetupOptions, s SetupSystem) (way string, argv []string, reason string) {
	install := installArgs(o, s)
	switch {
	case s.Root:
		return SetupRoot, install, ""
	case s.SudoNoPassword && s.Sudo != "":
		return SetupSudo, append([]string{s.Sudo, "-n"}, install...), ""
	case o.Terminal && s.Windows:
		return SetupUAC, install, ""
	case o.Terminal && s.Sudo != "":
		return SetupTerminal, append([]string{s.Sudo}, install...), ""
	}
	if o.Prompt {
		switch {
		case s.Windows:
			return SetupUAC, install, ""
		case s.Pkexec != "" && s.Graphical:
			return SetupPkexec, append([]string{s.Pkexec}, install...), ""
		case s.GUILogin:
			script := "do shell script " + appleString(shellJoin(install)) + " with administrator privileges"
			return SetupAdmin, []string{"/usr/bin/osascript", "-e", script}, ""
		}
	}
	switch {
	case s.Windows:
		return "", nil, "Nobody can answer the administrator prompt on this machine now: log in to its desktop, or run knoll root-helper setup there once"
	case s.Pkexec != "" || s.Sudo != "":
		return "", nil, "Root access needs a password once, and nobody can type it on this machine now: log in to its desktop, or run knoll root-helper setup in a terminal there"
	}
	return "", nil, "This machine has neither sudo nor pkexec: run knoll root-helper setup as root there once"
}

// Setup sets up the helper with the first way that works, then waits until it answers this user.
func Setup(ctx context.Context, o SetupOptions) (string, error) {
	if o.Exe == "" {
		o.Exe = DefaultExe
	}
	if o.Exe == "" {
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		o.Exe = exe
	}
	var s SetupSystem
	if o.Sys != nil {
		s = *o.Sys
	} else {
		s = HostSetupSystem(ctx)
	}
	way, argv, reason := ChooseSetup(o, s)
	if way == "" {
		return "", errors.New(reason)
	}
	run := o.Run
	if run == nil {
		run = runElevated
	}
	if err := run(ctx, way, argv); err != nil {
		return way, setupError(way, err)
	}
	c := o.Client
	if c == nil {
		c = Default()
	}
	wait := 30 * time.Second
	if way == SetupUAC {
		wait = 3 * time.Minute // ShellExecute returns before the user answers the dialog
	}
	if err := waitReady(ctx, c, wait); err != nil {
		return way, err
	}
	if _, err := c.Ping(ctx); err != nil {
		return way, err
	}
	return way, nil
}

// setupError tells a dismissed password dialog from a failed setup.
func setupError(way string, err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		switch {
		case way == SetupPkexec && (ee.ExitCode() == 126 || ee.ExitCode() == 127):
			return errors.New("the password dialog was closed, or the password was wrong: root access is not set up")
		case way == SetupAdmin && strings.Contains(string(ee.Stderr), "-128"):
			return errors.New("the administrator dialog was canceled: root access is not set up")
		}
	}
	return fmt.Errorf("set up the Knoll root helper: %w", err)
}

// Status is the state of the helper for this user, and how a setup would get root here. A helper that
// answers is missing too when it tells that it may not replace one of o.Binaries: a setup adds them.
func Status(ctx context.Context, c *Client, o SetupOptions, s SetupSystem) model.RootHelperStatus {
	if c == nil {
		c = Default()
	}
	if DefaultPaths().Socket == "" && os.Getenv(SocketEnv) == "" {
		return model.RootHelperStatus{State: model.RootHelperUnsupported, Reason: "This system has no root helper"}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	nc := *c
	nc.Wait = 0
	p, err := nc.Ping(ctx)
	st := model.RootHelperStatus{State: model.RootHelperMissing}
	switch {
	case err == nil:
		refused := p.Refused(o.Binaries)
		if len(refused) == 0 {
			return model.RootHelperStatus{State: model.RootHelperReady, Version: p.Version}
		}
		st.Version = p.Version
		st.Reason = fmt.Sprintf("The root helper of this machine may not replace %s yet", strings.Join(refused, ", "))
	case IsCode(err, CodeDenied):
		st.Reason = "The root helper of this machine does not allow this user yet"
	}
	way, _, reason := ChooseSetup(o, s)
	switch way {
	case "":
		st.Reason = reason
	case SetupRoot, SetupSudo:
		st.Setup = model.RootSetupSilent
	default:
		st.Setup = model.RootSetupPrompt
	}
	return st
}

// shellJoin quotes argv for sh.
func shellJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// appleString is s as an AppleScript string literal.
func appleString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
