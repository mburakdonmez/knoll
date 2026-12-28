package main

import (
	"bytes"
	"testing"

	"github.com/mburakdonmez/knoll/internal/buildinfo"
)

// The updater of each version, also an old one, wants exactly this line from a new knoll and from a new AppImage.
func TestVersionLine(t *testing.T) {
	want := "knoll version " + buildinfo.Version
	if got := buildinfo.VersionLine(); got != want {
		t.Errorf("the desktop app prints %q, want %q", got, want)
	}
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetArgs([]string{"--version"})
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetArgs([]string{})
		rootCmd.Flags().Set("version", "false")
	})
	if err := rootCmd.Execute(); err != nil || out.String() != want+"\n" {
		t.Errorf("knoll --version prints %q, %v, want %q", out.String(), err, want+"\n")
	}
}
