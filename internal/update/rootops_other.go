//go:build !linux && !darwin

package update

import "github.com/mburakdonmez/knoll/internal/roothelper"

func (o RootOps) addOS(roothelper.Handlers) {}
