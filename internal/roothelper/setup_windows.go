package roothelper

import (
	"context"
	"errors"
	"os/exec"
	"os/user"
	"strings"

	"golang.org/x/sys/windows"
)

// HostSetupSystem finds the ways to root of this machine.
func HostSetupSystem(context.Context) SetupSystem {
	s := SetupSystem{Windows: true, Root: windows.GetCurrentProcessToken().IsElevated()}
	if u, err := user.Current(); err == nil {
		s.SID, s.Name = u.Uid, u.Username
	}
	return s
}

// runElevated runs argv as an administrator: at once when elevated, else with the UAC dialog
// (ShellExecute runas). The dialog does not block: Setup waits for the helper.
func runElevated(ctx context.Context, way string, argv []string) error {
	if way == SetupRoot {
		out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
		if err != nil {
			return errors.New(err.Error() + ": " + lastLine(string(out)))
		}
		return nil
	}
	args := make([]string, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = windows.EscapeArg(a)
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(argv[0])
	params, _ := windows.UTF16PtrFromString(strings.Join(args, " "))
	return windows.ShellExecute(0, verb, file, params, nil, windows.SW_HIDE)
}
