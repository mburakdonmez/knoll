package roothelper

import (
	"context"
	"errors"
	"fmt"
	"os"

	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func serviceCommand(o InstallOptions) string {
	args := []string{o.Paths.Exe, "root-helper", "serve", "--config", o.Paths.Config}
	for i, a := range args {
		args[i] = windows.EscapeArg(a)
	}
	return strings.Join(args, " ")
}

func installService(ctx context.Context, o InstallOptions) error {
	if len(o.Env) > 0 {
		return errors.New("--env is not supported on Windows")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(o.Paths.Service)
	if err == nil && o.NoRestart {
		s.Close()
		return nil
	}
	if err == nil {
		stopService(s)
		cfg, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		cfg.BinaryPathName = serviceCommand(o)
		cfg.StartType = mgr.StartAutomatic
		if err := s.UpdateConfig(cfg); err != nil {
			s.Close()
			return err
		}
	} else {
		s, err = m.CreateService(o.Paths.Service, o.Paths.Exe, mgr.Config{
			DisplayName: "Knoll root helper", Description: "A closed list of administrator operations for Knoll.",
			StartType: mgr.StartAutomatic,
		}, "root-helper", "serve", "--config", o.Paths.Config)
		if err != nil {
			return err
		}
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 60); err != nil {
		return err
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return err
	}
	return s.Start()
}

func stopService(s *mgr.Service) {
	st, err := s.Control(svc.Stop)
	for i := 0; err == nil && st.State != svc.Stopped && i < 100; i++ {
		time.Sleep(100 * time.Millisecond)
		st, err = s.Query()
	}
}

// Uninstall stops and removes the helper service, its binary and its config.
func Uninstall(ctx context.Context, p Paths) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(p.Service); err == nil {
		stopService(s)
		err = s.Delete()
		s.Close()
		if err != nil {
			return err
		}
	}
	var errs []string
	for _, f := range []string{p.Exe, p.Exe + ".old", p.Config} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
