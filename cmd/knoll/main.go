// Command knoll runs dens (isolated Linux environments) for people and
// AI agents: runner, local UI and API server, CLI, MCP server and relay.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
)

var rootCmd = &cobra.Command{
	Use:           "knoll",
	Short:         "Isolated desktop and shell environments (dens) for people and AI agents",
	Version:       buildinfo.Version,
	SilenceUsage:  true,
	SilenceErrors: true,
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "knoll:", err)
		code := 1
		if ee, ok := errors.AsType[*exitError](err); ok {
			code = ee.code
		}
		os.Exit(code)
	}
}
