//go:build !linux

package engine

import "github.com/mburakdonmez/knoll/internal/roothelper"

// RootOps: the engine has no root operations on this system.
type RootOps struct{}

// Add puts nothing into h.
func (RootOps) Add(roothelper.Handlers) {}
