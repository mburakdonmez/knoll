//go:build !linux && !darwin && !windows

package update

// DetectService is "": no service manager is known on this OS.
func DetectService() string { return "" }

// DetectServiceRestart is the zero value: no service manager is known on this OS.
func DetectServiceRestart() ServiceRestart { return ServiceRestart{} }
