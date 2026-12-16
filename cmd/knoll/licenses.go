package main

import (
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/spf13/cobra"

	"github.com/mburakdonmez/knoll"
)

func init() {
	rootCmd.AddCommand(licensesCmd())
}

// licenseFiles are the arguments of `knoll licenses`, with the file each one prints.
var licenseFiles = map[string]string{"license": "LICENSE", "notice": "NOTICE", "third-party": "THIRD_PARTY_LICENSES"}

func licensesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "licenses [license|notice|third-party]",
		Short: "Show the license of Knoll and the licenses of the software in it",
		Long: "Without an argument, show the license summary, the no-warranty statement and the NOTICE file. " +
			"license prints the Apache License 2.0, notice the NOTICE file, and third-party the licenses " +
			"of the Go modules and npm packages in Knoll (THIRD_PARTY_LICENSES).",
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: slices.Sorted(maps.Keys(licenseFiles)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return writeLicenses(cmd.OutOrStdout(), args)
		},
	}
}

func writeLicenses(w io.Writer, args []string) error {
	if len(args) == 1 {
		_, err := io.WriteString(w, knoll.Files[licenseFiles[args[0]]])
		return err
	}
	_, err := fmt.Fprintf(w, "%s\nThe full texts: knoll licenses license, knoll licenses notice, knoll licenses third-party.\n\n%s",
		knoll.Summary, knoll.Notice)
	return err
}
