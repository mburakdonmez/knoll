package autostart

import (
	"path"
	"strings"
)

// RunKey is the user's startup programs: HKCU\Software\Microsoft\Windows\CurrentVersion\Run,
// and the switch of Task Manager → Startup apps (…\Explorer\StartupApproved\Run).
type RunKey interface {
	Value(name string) (value string, ok bool, err error)
	SetValue(name, value string) error
	DeleteValue(name string) error
	UserDisabled(name string) (bool, error)
}

// RunValueName is the name of the app's value in the Run key.
const RunValueName = "Knoll"

const runEntry = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\` + RunValueName

func applyWindows(o Options, enabled bool) Status {
	if o.RunKey == nil {
		return Status{State: StateUnsupported, Message: "Knoll cannot read the startup programs of Windows."}
	}
	rk := o.RunKey
	want := `"` + o.Exe + `" ` + BackgroundFlag
	cur, ok, err := rk.Value(RunValueName)
	if err != nil {
		return errorStatus(runEntry, err)
	}
	if ok && !ownRunValue(cur, o.Exe) {
		if !enabled {
			return offStatus()
		}
		return Status{State: StateConflict, Entry: runEntry, Command: cur,
			Message: "Another program uses the startup entry \"" + RunValueName + "\". Knoll does not change it. Remove it to let Knoll add its own."}
	}
	if !enabled {
		if ok {
			if err := rk.DeleteValue(RunValueName); err != nil {
				return errorStatus(runEntry, err)
			}
		}
		return offStatus()
	}
	// Task Manager keeps its own switch; a new path does not turn it back on.
	if !ok || cur != want {
		if err := rk.SetValue(RunValueName, want); err != nil {
			return errorStatus(runEntry, err)
		}
	}
	off, err := rk.UserDisabled(RunValueName)
	if err != nil {
		return errorStatus(runEntry, err)
	}
	if off {
		return Status{State: StateUserOff, Entry: runEntry, Command: want,
			Message: "Turned off in Task Manager → Startup apps. Turn Knoll on there to start it when you log in."}
	}
	return Status{State: StateOn, Entry: runEntry, Command: want, Message: "Knoll starts when you log in."}
}

// ownRunValue: the value starts an app with the same file name as exe, with only BackgroundFlag.
// A new install folder keeps the entry the app's own.
func ownRunValue(value, exe string) bool {
	prog, args := splitCommand(value)
	return strings.EqualFold(winBase(prog), winBase(exe)) && args == BackgroundFlag
}

func splitCommand(cmd string) (prog, args string) {
	cmd = strings.TrimSpace(cmd)
	if rest, ok := strings.CutPrefix(cmd, `"`); ok {
		prog, args, _ = strings.Cut(rest, `"`)
	} else {
		prog, args, _ = strings.Cut(cmd, " ")
	}
	return prog, strings.TrimSpace(args)
}

func winBase(p string) string { return path.Base(strings.ReplaceAll(p, `\`, "/")) }

// approvedOff reads a StartupApproved value: Task Manager sets an odd first byte (3) when the user turns the entry off.
func approvedOff(b []byte) bool { return len(b) > 0 && b[0]&1 == 1 }
