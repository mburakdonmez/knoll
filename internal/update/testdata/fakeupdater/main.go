// Command fakeupdater is a knoll binary for the tests of the updater of the new version.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
)

var (
	protocol = "2" // -X main.protocol
	broken   = ""  // -X main.broken=1: every call fails
)

func main() {
	if broken != "" {
		os.Exit(2)
	}
	switch args := strings.Join(os.Args[1:], " "); args {
	case "--version":
		fmt.Println("knoll version " + buildinfo.Version)
	case "update run --protocol":
		fmt.Println(protocol)
	default:
		fmt.Fprintln(os.Stderr, "fakeupdater: unknown arguments:", args)
		os.Exit(1)
	}
}
