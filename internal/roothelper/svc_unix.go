//go:build !windows

package roothelper

import "context"

// RunService: only Windows has a service manager protocol; systemd and launchd run serve as is.
func RunService(string, func(ctx context.Context) error) (bool, error) { return false, nil }
