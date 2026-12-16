//go:build !windows

package autostart

// newRunKey: only Windows has the Run key.
func newRunKey() RunKey { return nil }
