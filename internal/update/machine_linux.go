package update

import "os"

// HostMachine is the machine id of this machine in Status, from the systemd machine id (or its D-Bus
// copy). "" when the machine has none.
func HostMachine() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			if id := machineHash(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}

// HostUnit is the systemd system service of this process, for example knoll-relay.service. "" when
// systemd did not start this process, and for a user service.
func HostUnit() string {
	if os.Getenv("INVOCATION_ID") == "" {
		return ""
	}
	b, _ := os.ReadFile("/proc/self/cgroup")
	return systemUnit(string(b))
}
