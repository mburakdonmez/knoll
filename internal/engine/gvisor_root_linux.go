package engine

import (
	"context"

	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// helperGVisorRoot does the root steps of the gVisor driver of Docker Engine with the root helper.
type helperGVisorRoot struct{}

func (helperGVisorRoot) ReadConfig(ctx context.Context, path string) ([]byte, bool, error) {
	var r roothelper.DockerConfigResult
	err := rootCall(ctx, roothelper.OpDockerConfigRead, roothelper.DockerConfigArgs{Path: path}, &r)
	return r.Data, r.Exists, err
}

func (helperGVisorRoot) WriteConfig(ctx context.Context, path string, data []byte, backup bool) error {
	return rootCall(ctx, roothelper.OpDockerConfigSet, roothelper.DockerConfigArgs{Path: path, Data: data, Remove: data == nil, Backup: backup}, nil)
}

func (helperGVisorRoot) InstallRunsc(ctx context.Context, tarball, release string) (string, error) {
	var r roothelper.GVisorResult
	err := rootCall(ctx, roothelper.OpGVisorInstall, roothelper.GVisorArgs{Tarball: tarball, Release: release}, &r)
	return r.Runsc, err
}

func (helperGVisorRoot) PruneRunsc(ctx context.Context, keep string) error {
	return rootCall(ctx, roothelper.OpGVisorPrune, roothelper.GVisorArgs{Keep: keep}, nil)
}

func (helperGVisorRoot) RestartUnit(ctx context.Context, unit string) error {
	return rootCall(ctx, roothelper.OpDockerRestart, roothelper.DockerRestartArgs{Unit: unit}, nil)
}
