package autostart

import (
	"bytes"
	"path/filepath"
	"strings"
)

// DesktopFileName is the XDG autostart file of the app.
const DesktopFileName = "knoll.desktop"

const desktopMark = "X-Knoll-Managed=true"

func applyLinux(o Options, enabled bool) Status {
	dir := o.ConfigHome
	if dir == "" {
		dir = filepath.Join(o.Home, ".config")
	}
	path := filepath.Join(dir, "autostart", DesktopFileName)
	state, err := syncFile(path, desktopEntry(o.Exe), ownDesktopEntry, desktopEntryOff, enabled)
	if err != nil {
		return errorStatus(path, err)
	}
	st := Status{State: state, Entry: path, Command: o.Exe + " " + BackgroundFlag}
	switch state {
	case StateOn:
		st.Message = "Knoll starts when you log in."
	case StateUserOff:
		st.Message = "Turned off in the startup apps settings of your desktop. Turn Knoll on there to start it when you log in."
	case StateConflict:
		st.Message = "Another " + DesktopFileName + " that Knoll did not write is in the autostart folder. Knoll does not change it. Remove it to let Knoll add its own."
	default:
		return offStatus()
	}
	return st
}

func ownDesktopEntry(b []byte) bool { return hasLine(b, desktopMark) }

// desktopEntryOff: KDE writes Hidden=true, GNOME X-GNOME-Autostart-enabled=false.
func desktopEntryOff(b []byte) bool {
	return hasLine(b, "Hidden=true") || hasLine(b, "X-GNOME-Autostart-enabled=false")
}

func hasLine(b []byte, line string) bool {
	for l := range bytes.Lines(b) {
		if string(bytes.TrimSpace(l)) == line {
			return true
		}
	}
	return false
}

// desktopEntry is the autostart file. TryExec makes the desktop skip it when the app is gone.
func desktopEntry(exe string) string {
	return "# Written by the Knoll app (start_at_login). Knoll removes it when the setting is off.\n" +
		"[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=Knoll\n" +
		"Comment=Start Knoll in the background when you log in\n" +
		"Exec=" + escapeString(execArg(exe)) + " " + BackgroundFlag + "\n" +
		"TryExec=" + escapeString(exe) + "\n" +
		"Icon=com.mburakdonmez.knoll\n" +
		"Terminal=false\n" +
		"X-GNOME-Autostart-enabled=true\n" +
		desktopMark + "\n"
}

// execArg quotes one argument of Exec= as the Desktop Entry Specification asks.
func execArg(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\><~|&;$*?#()`") {
		return s
	}
	return `"` + strings.NewReplacer(`"`, `\"`, "`", "\\`", `$`, `\$`, `\`, `\\`).Replace(s) + `"`
}

// escapeString escapes a value of type string in a desktop file.
func escapeString(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`, "\r", `\r`).Replace(s)
}
