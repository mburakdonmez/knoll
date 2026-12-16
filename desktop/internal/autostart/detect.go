package autostart

import (
	"os"
	"path/filepath"
	"runtime"
)

// DetectOptions describes the running app: what the login entry starts and where the entry goes.
func DetectOptions() (Options, error) {
	o := Options{GOOS: runtime.GOOS}
	home, err := os.UserHomeDir()
	if err != nil {
		return o, err
	}
	o.Home = home
	exe, err := os.Executable()
	if err != nil {
		return o, err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	o.Exe = exe
	switch runtime.GOOS {
	case "darwin":
		o.LoginItem = newLoginItem()
	case "windows":
		o.RunKey = newRunKey()
	default:
		// An AppImage runs from a new mount point each time: the entry starts the AppImage file.
		if ai := os.Getenv("APPIMAGE"); filepath.IsAbs(ai) {
			o.Exe = ai
		}
		o.ConfigHome = os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(o.ConfigHome) {
			o.ConfigHome = filepath.Join(home, ".config")
		}
	}
	return o, nil
}
