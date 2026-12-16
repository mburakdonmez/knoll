package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// The updater of a system install (method system): it replaces the root-owned binary with the root
// commands of RunRequest.Root, restarts the system services that run it, and puts the copy back on a failure.

// root is the root step of the run, with its target.
func (u *Updater) root() (*RootStep, error) {
	s := u.Req.Root
	if s == nil {
		return nil, errors.New("the request of a system install has no root step")
	}
	c := *s
	if c.Target == "" {
		c.Target = u.Req.Target
	}
	return &c, nil
}

// systemBackup keeps a copy of the old binary next to it: <target>.knoll-backup, owned by root.
func (u *Updater) systemBackup(ctx context.Context) error {
	s, err := u.root()
	if err != nil {
		return err
	}
	u.note("Copying %s to %s%s", s.Target, s.Target, rootBackupSuffix)
	if s.Way == RootHelper {
		args := roothelper.BinaryArgs{Target: s.Target}
		err = u.helperCall(ctx, roothelper.OpBinaryBackup, args)
		if roothelper.IsCode(err, roothelper.CodeRefused) {
			// A helper of Knoll 0.2.27 or older does not tell its binaries, and its setup may not have
			// added the target: a setup adds it (once), then the helper may replace it.
			u.note("The root helper may not replace %s yet: setting up the root access of Knoll for it (once)", s.Target)
			if serr := u.Sys.Root.Run(ctx, []string{s.Target}, u.Req.DebAsk, false); serr != nil {
				return fmt.Errorf("%w (set up the root access: %v)", err, serr)
			}
			err = u.helperCall(ctx, roothelper.OpBinaryBackup, args)
		}
	} else {
		err = s.runRoot(ctx, u.Sys.Run, u.line, s.backupCmd())
	}
	if err != nil {
		return err
	}
	u.backup = s.Target + rootBackupSuffix
	return nil
}

// systemInstall copies the checked new binary next to the target as root, checks the copy, and
// renames it over the target in one step.
func (u *Updater) systemInstall(ctx context.Context) error {
	s, err := u.root()
	if err != nil {
		return err
	}
	if s.Way == RootHelper {
		return u.helperInstall(ctx, s)
	}
	if s.Sum != "" {
		if got, err := FileSum(s.Staged); err != nil || got != s.Sum {
			return fmt.Errorf("the new knoll (%s) changed after its check", s.Staged)
		}
	}
	u.note("Copying the new knoll to %s%s as root", s.Target, rootNewSuffix)
	if err := s.runRoot(ctx, u.Sys.Run, u.line, s.copyCmd()); err != nil {
		return err
	}
	// The copy is root-owned now: check it before it takes the place of the target.
	newFile := s.Target + rootNewSuffix
	check := func() error {
		if s.Sum != "" {
			if got, err := FileSum(newFile); err != nil || got != s.Sum {
				return fmt.Errorf("the copy %s does not have the checksum of the release", newFile)
			}
		}
		return checkVersionRun(ctx, u.Sys.Run, newFile, u.to)
	}
	if err := check(); err != nil {
		if rerr := s.runRoot(ctx, u.Sys.Run, u.line, s.dropNewCmd()); rerr != nil {
			u.Log.Warn("remove the new copy", "err", rerr)
		}
		return err
	}
	u.changed = true
	if err := s.runRoot(ctx, u.Sys.Run, u.line, s.swapCmd()); err != nil {
		return err
	}
	os.Remove(s.Staged) // the target has it now
	u.legacySetup(ctx, s)
	return nil
}

// helperInstall has the root helper check the release archive and put its knoll at the target.
func (u *Updater) helperInstall(ctx context.Context, s *RootStep) error {
	u.note("The root helper checks the signature of %s and installs it at %s", filepath.Base(s.Archive), s.Target)
	u.changed = true // the helper may have replaced the target before an error
	err := u.helperCall(ctx, roothelper.OpBinaryInstall, roothelper.BinaryArgs{Target: s.Target, Archive: s.Archive, Version: u.to.String()})
	if err != nil {
		return err
	}
	os.Remove(s.Staged)
	return checkVersionRun(ctx, u.Sys.Run, s.Target, u.to)
}

// legacySetup sets up the root helper with the root of a run file of Knoll 0.2.24 or older (a sudo or
// pkexec prompt, still valid): the next updates need no password.
func (u *Updater) legacySetup(ctx context.Context, s *RootStep) {
	if s.Way != RootPkexec && s.Way != RootPrompt {
		return
	}
	cmd := []string{s.Target, "root-helper", "install", "--user", strconv.Itoa(os.Getuid()), "--binary", s.Target}
	for _, unit := range s.Units {
		cmd = append(cmd, "--unit", unit.Name)
	}
	if err := s.runRoot(ctx, u.Sys.Run, u.line, cmd); err != nil {
		u.Log.Warn("set up the root helper", "err", err)
		return
	}
	u.note("Set up the root access of Knoll: the next updates need no password")
}

// helperCall runs op of the root helper; its output goes to the run log.
func (u *Updater) helperCall(ctx context.Context, op string, args any) error {
	return u.Sys.Root.client().Call(ctx, op, args, nil, u.line)
}

// restartUnits restarts the system services that run the binary, and waits until each answers with v.
func (u *Updater) restartUnits(ctx context.Context, v Version) error {
	s, err := u.root()
	if err != nil {
		return err
	}
	var cmds [][]string
	for _, unit := range s.Units {
		u.note("Restarting %s", unit.Name)
		if s.Way == RootHelper {
			if err := u.helperCall(ctx, roothelper.OpServiceRestart, roothelper.ServiceArgs{Name: unit.Name}); err != nil {
				return fmt.Errorf("restart the services: %w", err)
			}
			continue
		}
		cmds = append(cmds, s.restartCmd(unit.Name))
	}
	if err := s.runRoot(ctx, u.Sys.Run, u.line, cmds...); err != nil {
		return fmt.Errorf("restart the services: %w", err)
	}
	for _, unit := range s.Units {
		if err := u.unitHealthy(ctx, s, unit, v); err != nil {
			return err
		}
	}
	return nil
}

// crashRestarts is how many automatic restarts of systemd after the restart of the update mean that
// the new version stops right after each start: the update fails at once, not after the health timeout.
const crashRestarts = 2

// unitState reads NRestarts (the automatic restarts of systemd) and ActiveState of a system service.
func (u *Updater) unitState(ctx context.Context, s *RootStep, unit string) (int, string, error) {
	out, err := output(ctx, u.Sys.Run, Command{Path: s.Tools.Systemctl, Args: []string{"show", "-p", "NRestarts", "-p", "ActiveState", "--", unit}})
	if err != nil {
		return 0, "", err
	}
	n, state := 0, ""
	for _, line := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "NRestarts":
			n, _ = strconv.Atoi(v)
		case "ActiveState":
			state = v
		}
	}
	return n, state, nil
}

// unitHealthy waits until a relay answers with version v, or until another service stays active.
// A service that systemd starts again and again after the restart, or that failed, fails the check
// at once. The count starts at the first check: `systemctl restart` sets NRestarts back to 0.
func (u *Updater) unitHealthy(ctx context.Context, s *RootStep, unit SystemUnit, v Version) error {
	timeout := u.Req.HealthTimeout
	if timeout <= 0 {
		timeout = DefaultHealthTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last, active, restarts := "", 0, -1
	for {
		if n, state, err := u.unitState(ctx, s, unit.Name); err == nil {
			if restarts < 0 || n < restarts {
				restarts = n
			}
			switch {
			case state == "failed":
				return fmt.Errorf("%s failed after its start on v%s", unit.Name, v)
			case n-restarts >= crashRestarts:
				return fmt.Errorf("%s stops right after each start on v%s (systemd started it again %d times)", unit.Name, v, n-restarts)
			}
		}
		if unit.Relay != "" {
			hctx, hcancel := context.WithTimeout(ctx, 5*time.Second)
			got, err := u.Sys.RelayVersion(hctx, unit.Relay)
			hcancel()
			if err == nil {
				if gv, ok := ParseVersion(got); ok && gv == v {
					u.note("%s answers with v%s", unit.Name, v)
					return nil
				}
				last = "it reports " + got
			} else {
				last = err.Error()
			}
		} else {
			err := u.Sys.Run(ctx, Command{Path: s.Tools.Systemctl, Args: []string{"is-active", "--quiet", unit.Name}}, nil)
			if err == nil {
				// Active at two checks in a row: the service did not stop right after its start.
				if active++; active >= 2 {
					u.note("%s runs", unit.Name)
					return nil
				}
				last = "it just started"
			} else {
				active, last = 0, "it is not active"
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not answer with v%s within %s (%s)", unit.Name, v, timeout.Round(time.Second), last)
		case <-time.After(u.Sys.Poll):
		}
	}
}

// systemRestore puts the copy back over the target, as root.
func (u *Updater) systemRestore(ctx context.Context) error {
	s, err := u.root()
	if err != nil {
		return err
	}
	if s.Way == RootHelper {
		return u.helperCall(ctx, roothelper.OpBinaryRestore, roothelper.BinaryArgs{Target: s.Target})
	}
	return s.runRoot(ctx, u.Sys.Run, u.line, s.restoreCmd())
}

// dropSystemBackup removes the copy next to the target (after a success, a rollback, or a run that changed nothing).
func (u *Updater) dropSystemBackup() {
	s, err := u.root()
	if err != nil || u.backup == "" {
		return
	}
	if s.Way == RootHelper {
		err = u.helperCall(context.Background(), roothelper.OpBinaryDropBackup, roothelper.BinaryArgs{Target: s.Target})
	} else {
		err = s.runRoot(context.Background(), u.Sys.Run, u.line, s.dropBackupCmd())
	}
	if err != nil {
		u.Log.Warn("remove the copy of the old version", "err", err)
	}
}

// isSystem: the run replaces a system install.
func isSystem(r RunRequest) bool { return r.Method == model.UpdateMethodSystem }
