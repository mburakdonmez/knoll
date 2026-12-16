//go:build !linux && !darwin && !windows

package engine

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// otherPlatform is an OS without a builtin engine.
type otherPlatform struct{}

func newPlatform(Options) platform { return otherPlatform{} }

var errUnsupported = errors.New("the built-in engine does not run on " + runtime.GOOS)

func (otherPlatform) requirements(model.EngineResources) []model.Requirement {
	return []model.Requirement{req(model.RequirementOS, "macOS, Linux or Windows", new(false))}
}
func (otherPlatform) host() model.Capacity { return model.Capacity{} }
func (otherPlatform) probe(context.Context) probeResult {
	return probeResult{Status: model.EngineUnsupported, Detail: "The built-in engine does not run on " + runtime.GOOS + ". Use an existing Docker engine instead."}
}
func (otherPlatform) installPlan(bool) []stepSpec                { return nil }
func (otherPlatform) startPlan(model.EngineResources) []stepSpec { return nil }
func (otherPlatform) install(context.Context, model.EngineResources, bool, *tracker) error {
	return errUnsupported
}
func (otherPlatform) start(context.Context, model.EngineResources, *tracker) error {
	return errUnsupported
}
func (otherPlatform) stop(context.Context) error            { return errUnsupported }
func (otherPlatform) remove(context.Context) error          { return errUnsupported }
func (otherPlatform) cleanup(context.Context, string) error { return nil }
func (otherPlatform) readConfig(context.Context) ([]byte, time.Time, error) {
	return nil, time.Time{}, errUnsupported
}
func (otherPlatform) writeConfig(context.Context, []byte) error { return errUnsupported }
func (otherPlatform) reload(context.Context) error              { return errUnsupported }
func (otherPlatform) restart(context.Context) error             { return errUnsupported }
func (otherPlatform) resources() *model.EngineResources         { return nil }
