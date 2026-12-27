// Package launchd reads the launchd service of a user that runs `knoll serve` on macOS (scripts/install.sh --service).
package launchd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Label is the name of the service. launchd knows a service only by its name: no code may use another one.
const Label = "com.mburakdonmez.knoll.serve"

// Runner runs a program and returns its stdout. Tests replace Exec.
type Runner func(ctx context.Context, program string, args ...string) (string, error)

// Exec runs program on this machine. The error has the first line of its stderr.
func Exec(ctx context.Context, program string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, program, args...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		err = fmt.Errorf("%s: %w: %s", filepath.Base(program), err, line)
	}
	return string(out), err
}

// User is where the service of a user can be.
type User struct {
	Home string // the home folder of the user
	UID  int
	Run  Runner
}

// ThisUser is the user of this process.
func ThisUser() (User, error) {
	home, err := os.UserHomeDir()
	return User{Home: home, UID: os.Getuid(), Run: Exec}, err
}

// Plist is the file of the installed service.
func (u User) Plist() string {
	return filepath.Join(u.Home, "Library", "LaunchAgents", Label+".plist")
}

// OffPlist is the file of a service that `knoll move-server --to app` turned off. launchd does not read it.
func (u User) OffPlist() string { return u.Plist() + ".off" }

// Log is the log file of a service that install.sh made.
func (u User) Log() string { return filepath.Join(u.Home, "Library", "Logs", "Knoll", "serve.log") }

// KnollHome is the state folder without --home and KNOLL_HOME.
func (u User) KnollHome() string { return filepath.Join(u.Home, ".knoll") }

// Service is what a plist starts.
type Service struct {
	Label   string
	Program string
	Args    []string          // after the program
	Env     map[string]string // it can have keys: show only the names
	Home    string            // the state folder: --home, KNOLL_HOME or the default
}

// Read reads the service in the file plist.
func (u User) Read(ctx context.Context, plist string) (*Service, error) {
	out, err := u.Run(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", plist)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", plist, err)
	}
	var p struct {
		Label                string
		Program              string
		ProgramArguments     []string
		EnvironmentVariables map[string]string
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return nil, fmt.Errorf("read %s: it is not the file of a service", plist) // the error of json can show a value
	}
	s := &Service{Label: p.Label, Program: p.Program, Env: p.EnvironmentVariables}
	if len(p.ProgramArguments) > 0 {
		s.Program, s.Args = cmp.Or(p.Program, p.ProgramArguments[0]), p.ProgramArguments[1:]
	}
	s.Home = cmp.Or(homeFlag(s.Args), s.Env["KNOLL_HOME"], u.KnollHome())
	return s, nil
}

// homeFlag is the value of the last --home in args.
func homeFlag(args []string) (home string) {
	for i, a := range args {
		if v, ok := strings.CutPrefix(a, "--home="); ok {
			home = v
		} else if a == "--home" && i+1 < len(args) {
			home = args[i+1]
		}
	}
	return home
}

// Target is the service in the commands of launchctl.
func (u User) Target() string { return u.Domain() + "/" + Label }

// Domain is the desktop login of the user in launchd.
func (u User) Domain() string { return "gui/" + strconv.Itoa(u.UID) }

// Job reports whether launchd has the service, and the process of it. pid is 0 when launchctl does not print one.
func (u User) Job(ctx context.Context) (loaded bool, pid int) {
	out, err := u.Run(ctx, "/bin/launchctl", "print", u.Target())
	for line := range strings.Lines(out) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "pid = "); ok {
			pid, _ = strconv.Atoi(v)
			break
		}
	}
	return err == nil, pid
}

// Loaded reports whether launchd has the service.
func (u User) Loaded(ctx context.Context) bool {
	loaded, _ := u.Job(ctx)
	return loaded
}

// StartCommand starts the installed service. launchd refuses kickstart for a service that it did not load.
func (u User) StartCommand(loaded bool) string {
	if loaded {
		return "launchctl kickstart -k " + u.Target()
	}
	return "launchctl bootstrap " + u.Domain() + " " + u.Plist()
}

// State is what an app finds of the service.
type State struct {
	Installed bool // the file is there for the state folder of the app, or nobody can read it
	Loaded    bool
	Service   *Service // nil when nobody can read the file
}

// Look finds the service for the state folder knollHome.
func (u User) Look(ctx context.Context, knollHome string) State {
	if _, err := os.Stat(u.Plist()); errors.Is(err, fs.ErrNotExist) {
		return State{}
	}
	s, err := u.Read(ctx, u.Plist())
	if err == nil && !SameFolder(s.Home, knollHome) {
		return State{}
	}
	return State{Installed: true, Loaded: u.Loaded(ctx), Service: s}
}

// SameFolder reports whether a and b are one folder, also through a link.
func SameFolder(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, aerr := filepath.EvalSymlinks(a)
	rb, berr := filepath.EvalSymlinks(b)
	return aerr == nil && berr == nil && ra == rb
}
