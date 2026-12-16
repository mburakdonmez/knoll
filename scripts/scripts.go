// Package scripts holds the install scripts. A relay serves them at
// /install.sh and /install.ps1 (internal/relay/install.go).
package scripts

import _ "embed"

// InstallSh is install.sh: the knoll CLI on macOS and Linux.
//
//go:embed install.sh
var InstallSh []byte

// InstallPs1 is install.ps1: the knoll CLI on Windows.
//
//go:embed install.ps1
var InstallPs1 []byte
