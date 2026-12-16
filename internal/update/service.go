package update

import "strings"

// ExitCodeRestart is the exit code of `knoll serve` after an update under
// systemd. Restart=always and Restart=on-failure start the new binary.
const ExitCodeRestart = 75

// ServiceRestart is how `knoll serve` under a service manager runs its new
// binary after an update: exit with ExitCode, or start Command, which stops
// and starts this process. The zero value: the user restarts the service.
type ServiceRestart struct {
	ExitCode int
	Command  []string
	Restart  []string // restarts the service from outside (the updater, after a rollback)
}

// systemdUnit finds the unit in a /proc/self/cgroup text; user is true for a
// unit of the user manager.
func systemdUnit(cgroup string) (unit string, user bool) {
	for _, line := range strings.Split(strings.TrimSpace(cgroup), "\n") {
		parts := strings.Split(line, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			u := parts[i]
			if !strings.HasSuffix(u, ".service") || strings.HasPrefix(u, "user@") {
				continue
			}
			return u, strings.Contains(line, "/user@")
		}
	}
	return "", false
}

// systemdRestart finds the unit in a /proc/self/cgroup text and returns the command that restarts it.
func systemdRestart(cgroup string) string {
	unit, user := systemdUnit(cgroup)
	switch {
	case unit == "":
		return "restart the knoll service"
	case user:
		return "systemctl --user restart " + unit
	}
	return "sudo systemctl restart " + unit
}

// restartsOnExit reports whether a systemd Restart= value starts the unit
// again after an exit with ExitCodeRestart.
func restartsOnExit(policy string) bool {
	switch strings.TrimSpace(policy) {
	case "always", "on-failure":
		return true
	}
	return false
}
