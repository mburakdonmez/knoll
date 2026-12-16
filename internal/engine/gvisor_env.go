package engine

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// NewGVisorEnv returns the gVisor driver environment of this machine. Downloads go to
// $KNOLL_HOME/engine/images, next to the downloads of the built-in engine.
func NewGVisorEnv(home string) *GVisorEnv {
	user, _ := os.UserHomeDir()
	images := filepath.Join(home, "engine", "images")
	return &GVisorEnv{
		Home:     home,
		UserHome: user,
		GOOS:     runtime.GOOS,
		Proc:     "/proc",
		Getenv:   os.Getenv,
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			if stdin != nil {
				cmd.Stdin = bytes.NewReader(stdin)
			}
			hideWindow(cmd)
			return cmd.CombinedOutput()
		},
		Root: gvisorRoot,
		Download: func(ctx context.Context, arch string, t *Tracker, id string) (string, error) {
			a, err := gvisorArtifact(arch)
			if err != nil {
				return "", err
			}
			return fetch(ctx, a, images, t.inner(), id)
		},
		DownloadSize: func(arch string) int64 {
			a, err := gvisorArtifact(arch)
			if err != nil {
				return 0
			}
			return a.Size
		},
	}
}
