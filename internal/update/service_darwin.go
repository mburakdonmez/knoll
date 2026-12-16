package update

import (
	"os"
	"strconv"
	"strings"
)

// launchdTarget is the launchctl service target of this process when it is
// a launchd job, else "".
func launchdTarget() string {
	label := os.Getenv("XPC_SERVICE_NAME")
	if os.Getppid() != 1 || label == "" || label == "0" || strings.HasPrefix(label, "application.") {
		return ""
	}
	if uid := os.Getuid(); uid != 0 {
		return "gui/" + strconv.Itoa(uid) + "/" + label
	}
	return "system/" + label
}

// DetectService is the command that restarts this process when it is a
// launchd job, else "".
func DetectService() string {
	t := launchdTarget()
	switch {
	case t == "":
		return ""
	case strings.HasPrefix(t, "system/"):
		return "sudo launchctl kickstart -k " + t
	}
	return "launchctl kickstart -k " + t
}

// DetectServiceRestart restarts a launchd job with launchctl kickstart -k.
func DetectServiceRestart() ServiceRestart {
	t := launchdTarget()
	if t == "" {
		return ServiceRestart{}
	}
	cmd := []string{"launchctl", "kickstart", "-k", t}
	return ServiceRestart{Command: cmd, Restart: cmd}
}
