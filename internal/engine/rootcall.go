package engine

import (
	"context"
	"errors"
	"os"
	"runtime"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/roothelper"
)

// Tests replace these.
var (
	rootClient = roothelper.Default
	rootSetup  = roothelper.Setup
	rootLocal  = func(ctx context.Context, op string, args, result any) error {
		h := roothelper.Handlers{}
		addRootOps(h)
		if h[op] == nil {
			return errors.New("no root operation " + op + " on " + runtime.GOOS)
		}
		return roothelper.RunLocal(ctx, h[op], &roothelper.Config{}, args, result, nil)
	}
)

// rootCall runs op of the root helper. A Knoll that runs as root runs it in this process. Without a helper
// (or one that does not know op), it sets the helper up first: silently with sudo -n, else with one prompt.
func rootCall(ctx context.Context, op string, args, result any) error {
	if os.Geteuid() == 0 && runtime.GOOS != "windows" {
		return rootLocal(ctx, op, args, result)
	}
	c := rootClient()
	err := c.Call(ctx, op, args, result, nil)
	if !errors.Is(err, roothelper.ErrMissing) && !roothelper.IsCode(err, roothelper.CodeDenied) && !roothelper.IsCode(err, roothelper.CodeUnknown) {
		return err
	}
	if _, serr := rootSetup(ctx, roothelper.SetupOptions{Prompt: true, Client: c}); serr != nil {
		return &helpError{
			msg:  "Knoll needs root access once, for its root helper: " + serr.Error(),
			help: []model.HelpItem{commandHelp("Set up root access", "knoll root-helper setup"), actionHelp("Check again", model.EngineActionRefresh)},
		}
	}
	return c.Call(ctx, op, args, result, nil)
}

func addRootOps(h roothelper.Handlers) { RootOps{}.Add(h) }
