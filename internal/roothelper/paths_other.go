//go:build !linux && !darwin && !windows

package roothelper

// DefaultPaths: no helper on this system.
func DefaultPaths() Paths { return Paths{} }
