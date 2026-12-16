//go:build !windows

package clipath

// NewUserEnv is only needed on Windows.
func NewUserEnv() UserEnv { return nil }
