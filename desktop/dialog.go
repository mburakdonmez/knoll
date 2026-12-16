//go:build desktop

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// saveDialogHandler serves POST /api/v1/desktop/save-dialog: the native save
// (or folder) dialog for recordings, screenshots and downloads.
func (d *desktop) saveDialogHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req model.SaveDialogRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		dir := expandHome(req.DefaultDir)
		if dir != "" {
			_ = os.MkdirAll(dir, 0o755)
		}
		var path string
		var err error
		if req.Folder {
			dlg := d.app.Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).CanCreateDirectories(true).SetTitle(req.Title)
			if dir != "" {
				dlg.SetDirectory(dir)
			}
			if d.window != nil {
				dlg.AttachToWindow(d.window)
			}
			path, err = dlg.PromptForSingleSelection()
		} else {
			dlg := d.app.Dialog.SaveFile().CanCreateDirectories(true).SetMessage(req.Title).SetFilename(req.DefaultName)
			if dir != "" {
				dlg.SetDirectory(dir)
			}
			if d.window != nil {
				dlg.AttachToWindow(d.window)
			}
			path, err = dlg.PromptForSingleSelection()
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(model.SaveDialogResponse{Path: path, Canceled: path == ""})
	})
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return p
}
