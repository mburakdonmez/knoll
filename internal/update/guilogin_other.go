//go:build !darwin

package update

// HostGUILogin is true: only a macOS cask checks the desktop login before a remote upgrade.
func HostGUILogin() bool { return true }
