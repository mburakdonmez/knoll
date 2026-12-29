//go:build !darwin || !cgo

// Package session tells a logout, restart or shutdown of the machine from a quit of the user.
package session

// Ends is false: Windows tells the end of a session with a window message, and Linux with a signal.
func Ends() bool { return false }
