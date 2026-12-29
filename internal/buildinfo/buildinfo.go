// Package buildinfo holds values set at link time:
//
//	go build -ldflags "-X github.com/mburakdonmez/knoll/internal/buildinfo.Version=v0.1.0"
package buildinfo

import "strings"

// Version of this build.
var Version = "dev"

// VersionLine is the answer of knoll and of the desktop app to --version. The updaters of all versions compare it.
func VersionLine() string { return "knoll version " + Version }

// releaseMark is "knoll-release-version:<version>;" in release builds (scripts/lib.sh). The updater
// reads the version of a new binary from this text in its file, without a start.
var releaseMark string

func init() {
	if _, v, ok := strings.Cut(releaseMark, ":"); ok && Version == "dev" {
		Version = strings.TrimSuffix(v, ";")
	}
}
