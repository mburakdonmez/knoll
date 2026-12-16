//go:build !windows

package roothelper

import "os"

func prepareConfigDir(dir string) error { return os.MkdirAll(dir, 0o755) }

func writeConfigFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }
