//go:build windows

package forward

import "golang.org/x/sys/windows"

// stillActive is the exit code of a process that runs (STILL_ACTIVE).
const stillActive = 259

// processAlive reports whether process pid runs.
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return err == windows.ERROR_ACCESS_DENIED
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == stillActive
}
