//go:build desktop

package main

import (
	"log/slog"
	"os"
	"path/filepath"

	"github.com/mburakdonmez/knoll/desktop/internal/clipath"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// rootAskedFile marks that the app asked once for the setup of the root helper (also when it was canceled).
const rootAskedFile = "root-helper-asked"

// firstRootSetup sets up the root helper at the first start of the app: one admin prompt, then never
// again. A canceled prompt is not repeated: Update now asks again only when an update needs root.
func (d *desktop) firstRootSetup() {
	exe := clipath.Bundled()
	if d.hidden || exe == "" {
		return
	}

	marker := filepath.Join(d.home, rootAskedFile)
	if _, err := os.Stat(marker); err == nil {
		return
	}
	r := &update.Root{Exe: exe}
	if st := r.Status(d.ctx, nil); st.State != model.RootHelperMissing || st.Setup == "" {
		return
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		slog.Warn("root helper: cannot mark the first setup", "err", err)
		return
	}
	if err := r.Run(d.ctx, nil, true, false); err != nil {
		slog.Warn("root helper: the first setup did not finish", "err", err)
		return
	}
	slog.Info("root helper: set up")
}
