// Command knoll runs dens (isolated Linux environments) for people and
// AI agents: runner, local UI and API server, CLI, MCP server and relay.
package main

import (
	"context"
	"errors"
	"io"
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

func init() { rootCmd.SetVersionTemplate(buildinfo.VersionLine() + "\n") }

// printError prints the error that ends the process.
func printError(w io.Writer, err error) { sayln(w, "knoll:", err) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCmd.ExecuteContext(ctx)
	stop()
	if err != nil {
		printError(os.Stderr, commandError(rootCmd, os.Args[1:], err))
		code := 1
		if ee, ok := errors.AsType[*exitError](err); ok {
			code = ee.code
		}
		os.Exit(code)
	}
}
