package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// How long the hub keeps the newest versions of the channels.
const (
	releasesTTL    = 30 * time.Minute
	releasesErrTTL = 2 * time.Minute
)

// releaseFilesDir is the folder in $KNOLL_HOME of the release files that the hub sends to nodes.
const releaseFilesDir = "release-files"

// hubReleases reads the releases with the update settings of this process,
// for the nodes of the hub that cannot read them (hub.Releases).
type hubReleases struct {
	home      string
	newSource func(update.Settings) *update.Source
	log       *slog.Logger

	mu     sync.Mutex
	latest model.LatestReleases
	until  time.Time

	dlMu sync.Mutex // one download into releaseFilesDir at a time
}

func (h *hubReleases) source() *update.Source {
	st, err := update.LoadSettings(h.home)
	if err != nil {
		h.log.Warn("read update settings", "err", err)
	}
	return h.newSource(st)
}

// forget drops the cached versions: the token changed.
func (h *hubReleases) forget() {
	h.mu.Lock()
	h.until = time.Time{}
	h.mu.Unlock()
}

// Latest is the newest version of each channel.
func (h *hubReleases) Latest(ctx context.Context) model.LatestReleases {
	h.mu.Lock()
	if time.Now().Before(h.until) {
		l := h.latest
		h.mu.Unlock()
		return l
	}
	h.mu.Unlock()
	src := h.source()
	now := time.Now().UTC()
	out := model.LatestReleases{CheckedAt: &now}
	for _, ch := range []string{model.UpdateChannelStable, model.UpdateChannelBeta} {
		r, err := src.Latest(ctx, ch)
		if err != nil {
			out = model.LatestReleases{CheckedAt: &now, Error: err.Error()}
			break
		}
		if r == nil {
			continue
		}
		if ch == model.UpdateChannelStable {
			out.Stable = r.Version.String()
		} else {
			out.Beta = r.Version.String()
		}
	}
	if ctx.Err() != nil {
		return out
	}
	ttl := releasesTTL
	if out.Error != "" {
		ttl = releasesErrTTL
	}
	h.mu.Lock()
	h.latest, h.until = out, time.Now().Add(ttl)
	h.mu.Unlock()
	return out
}

// Files reads the SHA256SUMS of version and checks its signature with the keys of this build.
func (h *hubReleases) Files(ctx context.Context, version string) (hub.ReleaseFiles, error) {
	v, ok := update.ParseVersion(version)
	if !ok {
		return nil, fmt.Errorf("%q is not a version", version)
	}
	src := h.source()
	rel, err := src.ByVersion(ctx, v)
	if err != nil {
		return nil, err
	}
	ss, err := src.SignedSums(ctx, rel)
	if err != nil {
		return nil, err
	}
	return &releaseFiles{h: h, src: src, rel: rel, ss: ss}, nil
}

// releaseFiles are the files of one release whose SHA256SUMS signature verified.
type releaseFiles struct {
	h   *hubReleases
	src *update.Source
	rel *update.Release
	ss  *update.SignedSums
}

// Open gives SHA256SUMS, its signature, or a release file that the hub
// downloaded once into releaseFilesDir and checked against SHA256SUMS.
func (f *releaseFiles) Open(ctx context.Context, name string) (io.ReadCloser, int64, error) {
	switch name {
	case "SHA256SUMS":
		return io.NopCloser(bytes.NewReader(f.ss.Sums)), int64(len(f.ss.Sums)), nil
	case "SHA256SUMS.sig":
		return io.NopCloser(bytes.NewReader(f.ss.Sig)), int64(len(f.ss.Sig)), nil
	}
	v := f.rel.Version
	sum, ok := f.ss.Files[name]
	if !ok || strings.ContainsAny(name, `/\`) {
		return nil, 0, fmt.Errorf("v%s has no %s in SHA256SUMS", v, name)
	}
	f.h.dlMu.Lock()
	defer f.h.dlMu.Unlock()
	root := filepath.Join(f.h.home, releaseFilesDir)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if e.Name() != v.String() {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
	dst := filepath.Join(root, v.String(), name)
	if err := f.src.Download(ctx, f.rel, name, sum, dst, nil); err != nil {
		return nil, 0, err
	}
	file, err := os.Open(dst)
	if err != nil {
		return nil, 0, err
	}
	st, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, 0, err
	}
	return file, st.Size(), nil
}
