// Command fakeupdater is a knoll binary for the tests of the updater of the new version.
package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
)

var (
	protocol = "2" // -X main.protocol
	broken   = ""  // -X main.broken=1: every call fails
	hangs    = ""  // -X main.hangs=<file>: --protocol makes this file and does not answer
)

func main() {
	if broken != "" {
		os.Exit(2)
	}
	switch args := strings.Join(os.Args[1:], " "); args {
	case "--version":
		fmt.Println("knoll version " + buildinfo.Version)
	case "update run --protocol":
		if hangs != "" {
			os.WriteFile(hangs, nil, 0o600)
			time.Sleep(time.Minute)
		}
		fmt.Println(protocol)
	default:
		fmt.Fprintln(os.Stderr, "fakeupdater: unknown arguments:", args)
		os.Exit(1)
	}
}
