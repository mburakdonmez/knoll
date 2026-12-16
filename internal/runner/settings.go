package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// config.json keys of the image settings.
const (
	configImageSource     = "image_source"
	configImageUpdateMode = "image_update_mode"
)

// Image update modes (image_update_mode).
const (
	imageUpdateAuto = "auto"
	imageUpdateAsk  = "ask"
	imageUpdateOff  = "off"
)

// Files in $KNOLL_HOME.
const (
	buildTimesFile   = "build-times.json"   // {"<engine>/<kind>/<version>": buildTime}
	imageUpdatesFile = "image-updates.json" // {"<engine>": "<app version>"}
)

// imageSource is the image_source setting: release (default) or build.
func (r *Runner) imageSource() string {
	var s string
	if _, err := configfile.Get(r.cfg.Home, configImageSource, &s); err != nil {
		r.log.Warn("read image_source", "err", err)
	}
	if s != model.ImageSourceBuild {
		return model.ImageSourceRelease
	}
	return s
}

// imageUpdateMode is the image_update_mode setting: auto, ask (default) or off.
func (r *Runner) imageUpdateMode() string {
	var s string
	if _, err := configfile.Get(r.cfg.Home, configImageUpdateMode, &s); err != nil {
		r.log.Warn("read image_update_mode", "err", err)
	}
	switch s {
	case imageUpdateAuto, imageUpdateOff:
		return s
	}
	return imageUpdateAsk
}

// buildTime is the timing of a successful build: seconds in total and per step.
type buildTime struct {
	Secs  int64     `json:"secs"`
	Steps []float64 `json:"steps"`
}

func buildTimeKey(engine string, kind model.DenKind) string {
	return engine + "/" + string(kind) + "/" + images.Version
}

// readJSONFile reads a JSON file of $KNOLL_HOME into v; a missing file is no error.
func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// writeJSONFile replaces a JSON file of $KNOLL_HOME atomically.
func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// buildTime is the last build of kind on engine for this image version; nil when unknown.
func (m *imageManager) buildTime(engine string, kind model.DenKind) *buildTime {
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	all := map[string]buildTime{}
	if err := readJSONFile(filepath.Join(m.r.cfg.Home, buildTimesFile), &all); err != nil {
		m.r.log.Warn("read build times", "err", err)
		return nil
	}
	if bt, ok := all[buildTimeKey(engine, kind)]; ok {
		return &bt
	}
	return nil
}

func (m *imageManager) recordBuildTime(engine string, kind model.DenKind, bt buildTime) {
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	path := filepath.Join(m.r.cfg.Home, buildTimesFile)
	all := map[string]buildTime{}
	if err := readJSONFile(path, &all); err != nil {
		m.r.log.Warn("read build times", "err", err)
	}
	all[buildTimeKey(engine, kind)] = bt
	if err := writeJSONFile(path, all); err != nil {
		m.r.log.Warn("save build times", "err", err)
	}
}

// imageUpdates reads image-updates.json: the app version whose images each engine got.
func (m *imageManager) imageUpdates() map[string]string {
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	out := map[string]string{}
	if err := readJSONFile(filepath.Join(m.r.cfg.Home, imageUpdatesFile), &out); err != nil {
		m.r.log.Warn("read image updates", "err", err)
	}
	return out
}

func (m *imageManager) recordImageUpdate(engine, version string) error {
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	path := filepath.Join(m.r.cfg.Home, imageUpdatesFile)
	all := map[string]string{}
	if err := readJSONFile(path, &all); err != nil {
		return err
	}
	all[engine] = version
	return writeJSONFile(path, all)
}

// forgetImageUpdate drops the record of engine, so the next check queues again.
func (m *imageManager) forgetImageUpdate(engine string) error {
	m.filesMu.Lock()
	defer m.filesMu.Unlock()
	path := filepath.Join(m.r.cfg.Home, imageUpdatesFile)
	all := map[string]string{}
	if err := readJSONFile(path, &all); err != nil {
		return err
	}
	if _, ok := all[engine]; !ok {
		return nil
	}
	delete(all, engine)
	return writeJSONFile(path, all)
}
