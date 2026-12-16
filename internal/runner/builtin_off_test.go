package runner

import (
	"context"
	"testing"

	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/model"
)

// --builtin-engine=off gives the runner the engine that touches nothing, not the one of this OS.
func TestBuiltinOff(t *testing.T) {
	m := builtinManager(t.TempDir(), true)
	if e := m.Info(context.Background()); e.Status != model.EngineUnsupported || e.Detail != engine.OffDetail {
		t.Fatalf("off: %+v", e)
	}
}
