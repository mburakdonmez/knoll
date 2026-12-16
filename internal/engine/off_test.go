package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// The engine of --builtin-engine=off has no platform: no probe, no upgrade of the configuration (upgradeLocked),
// no systemctl, no read of /etc/knoll-engine. Every action is refused, and it has no Docker endpoint.
func TestOffTouchesNothing(t *testing.T) {
	m := Off()
	if _, ok := m.(*builtin); ok {
		t.Fatal("Off is the built-in engine")
	}
	ctx := context.Background()
	e := m.Info(ctx)
	if e.ID != model.EngineBuiltin || e.Status != model.EngineUnsupported || e.Detail != OffDetail || len(e.Actions) != 0 {
		t.Fatalf("info %+v", e)
	}
	for _, a := range []string{model.EngineActionInstall, model.EngineActionStart, model.EngineActionSetDefault} {
		if err := m.Do(ctx, model.EngineActionRequest{Action: a}); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if h, err := m.DockerHost(ctx); h != "" || !errors.Is(err, ErrNotRunning) {
		t.Errorf("docker host %q %v", h, err)
	}
}
