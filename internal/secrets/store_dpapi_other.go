//go:build !windows

package secrets

import "errors"

var errNoDPAPI = errors.New("DPAPI works only on Windows")

func dpapiProtect([]byte) ([]byte, error)   { return nil, errNoDPAPI }
func dpapiUnprotect([]byte) ([]byte, error) { return nil, errNoDPAPI }
