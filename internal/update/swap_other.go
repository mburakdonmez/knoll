//go:build !darwin

package update

import "errors"

func swapDirs(a, b string) error { return errors.ErrUnsupported }
