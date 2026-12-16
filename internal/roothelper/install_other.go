//go:build !linux && !darwin && !windows

package roothelper

import (
	"context"
	"errors"
)

func installService(context.Context, InstallOptions) error {
	return errors.New("no root helper on this system")
}

// Uninstall: no helper on this system.
func Uninstall(context.Context, Paths) error { return errors.New("no root helper on this system") }
