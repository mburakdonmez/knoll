package update

import (
	_ "embed"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

//go:embed window.js
var windowJS []byte

// SnapshotsEnv makes the progress window write a PNG of each state to this folder, without a window (tests).
const SnapshotsEnv = "KNOLL_UPDATER_SNAPSHOTS"

// ProgressWindow shows the progress of a run file in a small window on macOS
// (osascript with AppKit), while the app is closed. The func it returns waits
// until the window closed itself after the end of the run, then ends it.
func ProgressWindow(runFile string) (closeWindow func()) {
	script := filepath.Join(filepath.Dir(runFile), "window.js")
	if err := os.WriteFile(script, windowJS, 0o600); err != nil {
		return nil
	}
	cmd := exec.Command("/usr/bin/osascript", "-l", "JavaScript", script, runFile)
	if err := cmd.Start(); err != nil {
		return nil
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	return func() {
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			cmd.Process.Kill()
			<-done
		}
		os.Remove(script)
	}
}
