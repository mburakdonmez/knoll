package roothelper

import (
	"os"
	"path/filepath"
)

// DefaultPaths are the places of the helper on Windows: a LocalSystem service.
func DefaultPaths() Paths {
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return Paths{
		Config:  filepath.Join(pd, "Knoll", "root.json"),
		Socket:  `\\.\pipe\knoll-root`,
		Exe:     filepath.Join(pf, "Knoll", "knoll-root.exe"),
		Service: "KnollRoot",
	}
}
