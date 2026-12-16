package roothelper

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const systemdDir = "/etc/systemd/system"

// unitText is the systemd unit of the helper.
func unitText(o InstallOptions) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nDescription=Knoll root helper (closed list of root operations for Knoll)\nAfter=local-fs.target\n\n[Service]\n")
	fmt.Fprintf(&b, "ExecStart=%s root-helper serve --config %s\n", systemdQuote(o.Paths.Exe), systemdQuote(o.Paths.Config))
	b.WriteString("Restart=always\nRestartSec=1\n")
	for _, e := range o.Env {
		fmt.Fprintf(&b, "Environment=%s\n", systemdQuote(e))
	}
	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func installService(ctx context.Context, o InstallOptions) error {
	if err := validUnit(o.Paths.Service); err != nil {
		return err
	}
	path := filepath.Join(systemdDir, o.Paths.Service)
	if err := os.WriteFile(path+".new", []byte(unitText(o)), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	steps := [][]string{{"daemon-reload"}, {"enable", o.Paths.Service}, {"restart", o.Paths.Service}}
	if o.NoRestart {
		steps = steps[:2]
	}
	for _, args := range steps {
		if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// Uninstall stops and removes the helper of p: its unit, binary, config and socket.
func Uninstall(ctx context.Context, p Paths) error {
	if err := validUnit(p.Service); err != nil {
		return err
	}
	exec.CommandContext(ctx, "systemctl", "disable", "--now", p.Service).Run()
	var errs []string
	for _, f := range []string{filepath.Join(systemdDir, p.Service), p.Exe, p.Config, p.Socket} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	exec.CommandContext(ctx, "systemctl", "daemon-reload").Run()
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

func validUnit(name string) error {
	if !strings.HasPrefix(name, "knoll-root") || !strings.HasSuffix(name, ".service") || strings.ContainsAny(name, "/ ") {
		return fmt.Errorf("%q is not a knoll-root*.service unit", name)
	}
	return nil
}
