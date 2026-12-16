package update

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// DetectService is the command that restarts this process when it runs as a
// systemd service, else "".
func DetectService() string {
	if os.Getenv("INVOCATION_ID") == "" {
		return ""
	}
	b, _ := os.ReadFile("/proc/self/cgroup")
	return systemdRestart(string(b))
}

// DetectServiceRestart is ExitCodeRestart when this process is a systemd
// unit whose Restart= policy starts it again after that exit.
func DetectServiceRestart() ServiceRestart {
	if os.Getenv("INVOCATION_ID") == "" {
		return ServiceRestart{}
	}
	b, _ := os.ReadFile("/proc/self/cgroup")
	unit, user := systemdUnit(string(b))
	if unit == "" {
		return ServiceRestart{}
	}
	args := []string{"show", "-p", "Restart", "--value", unit}
	if user {
		args = append([]string{"--user"}, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil || !restartsOnExit(string(out)) {
		return ServiceRestart{}
	}
	restart := []string{"systemctl", "restart", unit}
	if user {
		restart = []string{"systemctl", "--user", "restart", unit}
	}
	return ServiceRestart{ExitCode: ExitCodeRestart, Restart: restart}
}
