package update

import (
	"context"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// Root is the way of this process to the root helper, and to its one-time setup.
type Root struct {
	Client *roothelper.Client                                                   // nil: roothelper.Default()
	System func(ctx context.Context) roothelper.SetupSystem                     // nil: roothelper.HostSetupSystem
	Setup  func(ctx context.Context, o roothelper.SetupOptions) (string, error) // nil: roothelper.Setup
	Exe    string                                                               // the knoll binary that the setup runs as root; "" is this executable
}

func (r *Root) client() *roothelper.Client {
	if r == nil || r.Client == nil {
		return roothelper.Default()
	}
	return r.Client
}

// Ready reports whether the helper answers this user, has op, and does not tell that it may not replace one of binaries.
func (r *Root) Ready(ctx context.Context, op string, binaries ...string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c := *r.client()
	c.Wait = 0
	p, err := c.Ping(ctx)
	return err == nil && p.Has(op) && len(p.Refused(binaries)) == 0
}

func (r *Root) system(ctx context.Context) roothelper.SetupSystem {
	if r != nil && r.System != nil {
		return r.System(ctx)
	}
	return roothelper.HostSetupSystem(ctx)
}

// setupWays reports whether a setup works without a prompt, and whether it works with one.
func (r *Root) setupWays(ctx context.Context, terminal bool) (silent, prompt bool) {
	s := r.system(ctx)
	way, _, _ := roothelper.ChooseSetup(roothelper.SetupOptions{}, s)
	if way != "" {
		return true, true
	}
	way, _, _ = roothelper.ChooseSetup(roothelper.SetupOptions{Prompt: true, Terminal: terminal}, s)
	return false, way != ""
}

// Status is the state of the helper for the update status.
func (r *Root) Status(ctx context.Context, binaries []string) *model.RootHelperStatus {
	st := roothelper.Status(ctx, r.client(), roothelper.SetupOptions{Prompt: true, Binaries: binaries}, r.system(ctx))
	return &st
}

// Run sets up the helper once: prompt allows a password dialog, terminal a sudo prompt in this terminal.
func (r *Root) Run(ctx context.Context, binaries []string, prompt, terminal bool) error {
	o := roothelper.SetupOptions{Binaries: binaries, Prompt: prompt, Terminal: terminal, Client: r.client()}
	if r != nil {
		o.Exe = r.Exe
	}
	if r != nil && r.System != nil {
		s := r.System(ctx)
		o.Sys = &s
	}
	setup := roothelper.Setup
	if r != nil && r.Setup != nil {
		setup = r.Setup
	}
	_, err := setup(ctx, o)
	return err
}
