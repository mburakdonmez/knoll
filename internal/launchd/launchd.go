// Package launchd reads the launchd service of a user that runs `knoll serve` on macOS (scripts/install.sh --service).
package launchd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	Run  Runner
}

// ThisUser is the user of this process.
func ThisUser() (User, error) {
	home, err := os.UserHomeDir()
	return User{Home: home, Run: Exec}, err
}

// Plist is the file of the installed service.
func (u User) Plist() string {
	return filepath.Join(u.Home, "Library", "LaunchAgents", Label+".plist")
}

// OffPlist is the file of a service that `knoll move-server --to app` turned off. launchd does not read it.
func (u User) OffPlist() string { return u.Plist() + ".off" }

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

// InstalledFor reports whether the service is installed and runs with the state folder knollHome.
func (u User) InstalledFor(ctx context.Context, knollHome string) (bool, error) {
	if _, err := os.Stat(u.Plist()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	s, err := u.Read(ctx, u.Plist())
	if err != nil {
		return false, err
	}
	return SameFolder(s.Home, knollHome), nil
}

// Installed is InstalledFor for the user of this process. Only macOS has launchd.
func Installed(ctx context.Context, knollHome string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	u, err := ThisUser()
	if err != nil {
		return false
	}
	ok, err := u.InstalledFor(ctx, knollHome)
	if err != nil && ctx.Err() == nil {
		slog.Warn("cannot read the launchd service of knoll serve", "err", err)
	}
	return ok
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
