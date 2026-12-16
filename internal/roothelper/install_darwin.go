package roothelper

import (
	"context"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const launchDaemons = "/Library/LaunchDaemons"

// plistText is the LaunchDaemon of the helper.
func plistText(o InstallOptions) string {
	esc := html.EscapeString
	var env strings.Builder
	for _, e := range o.Env {
		k, v, _ := strings.Cut(e, "=")
		fmt.Fprintf(&env, "\t\t<key>%s</key><string>%s</string>\n", esc(k), esc(v))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%[1]s</string>
	<key>ProgramArguments</key>
	<array><string>%[2]s</string><string>root-helper</string><string>serve</string><string>--config</string><string>%[3]s</string></array>
	<key>EnvironmentVariables</key>
	<dict>
%[4]s	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>StandardErrorPath</key><string>/var/log/knoll-root.log</string>
</dict>
</plist>
`, esc(o.Paths.Service), esc(o.Paths.Exe), esc(o.Paths.Config), env.String())
}

func installService(ctx context.Context, o InstallOptions) error {
	if err := validLabel(o.Paths.Service); err != nil {
		return err
	}
	path := filepath.Join(launchDaemons, o.Paths.Service+".plist")
	if err := os.WriteFile(path+".new", []byte(plistText(o)), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	if o.NoRestart {
		return nil // launchd reads the plist at the next start of the helper
	}
	exec.CommandContext(ctx, "launchctl", "bootout", "system/"+o.Paths.Service).Run()
	if out, err := exec.CommandContext(ctx, "launchctl", "bootstrap", "system", path).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Uninstall stops and removes the helper of p: its LaunchDaemon, binary, config and socket.
func Uninstall(ctx context.Context, p Paths) error {
	if err := validLabel(p.Service); err != nil {
		return err
	}
	exec.CommandContext(ctx, "launchctl", "bootout", "system/"+p.Service).Run()
	var errs []string
	for _, f := range []string{filepath.Join(launchDaemons, p.Service+".plist"), p.Exe, p.Config, p.Socket} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

func validLabel(label string) error {
	if !strings.HasPrefix(label, "com.mburakdonmez.knoll.root") || strings.ContainsAny(label, "/ ") {
		return fmt.Errorf("%q is not a com.mburakdonmez.knoll.root* label", label)
	}
	return nil
}
