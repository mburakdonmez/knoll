//go:build !darwin || !cgo

package autostart

// newLoginItem: only macOS has SMAppService.
func newLoginItem() LoginItem { return nil }

// WatchLaunch: only macOS starts the app at login without BackgroundFlag. It returns false: f never runs.
func WatchLaunch(f func(loginItem bool)) bool { return false }
