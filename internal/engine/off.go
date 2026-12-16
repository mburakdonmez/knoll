package engine

import (
	"context"
	"fmt"

	"github.com/mburakdonmez/knoll/internal/model"
)

// OffDetail is the detail of the built-in engine when the node turned it off (--builtin-engine=off).
const OffDetail = "Built-in runtime: off (set by the node)"

// Off is the built-in engine of a node that turned it off: a test node, or a host that manages its own
// engine. It never probes, installs, starts, upgrades or reloads anything: it touches no file, service
// or socket of the host.
func Off() Manager { return off{} }

type off struct{}

func (off) Info(context.Context) model.Engine {
	return model.Engine{
		ID: model.EngineBuiltin, Name: engineName, Description: engineDescription,
		Status: model.EngineUnsupported, Detail: OffDetail, Isolations: []string{}, Actions: []string{},
	}
}

func (off) Do(context.Context, model.EngineActionRequest) error {
	return fmt.Errorf("%w: %s", ErrConflict, OffDetail)
}

func (off) DockerHost(context.Context) (string, error) {
	return "", fmt.Errorf("%w: %s", ErrNotRunning, OffDetail)
}
