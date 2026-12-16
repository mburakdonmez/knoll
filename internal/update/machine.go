package update

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// machineApp is the application part of the machine id in Status: other programs that derive an id
// from the same machine id get a different value.
const machineApp = "knoll-machine"

// machineHash is the machine id in Status for the raw machine id: an HMAC keyed with the raw id
// (like sd_id128_get_machine_app_specific), so the raw id stays on the machine. "" for an empty id.
func machineHash(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(raw))
	mac.Write([]byte(machineApp))
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// systemUnit is the systemd system service in a /proc/self/cgroup text: "" outside a service and for
// a service of a user manager (a node upgrade restarts only system services).
func systemUnit(cgroup string) string {
	unit, user := systemdUnit(cgroup)
	if user {
		return ""
	}
	return unit
}
