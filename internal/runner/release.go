package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// How long the release info is kept, and how long a fetch may take.
const (
	releaseOKTTL   = 10 * time.Minute
	releaseFailTTL = time.Minute
	releaseTimeout = 10 * time.Second
)

// releaseManifest is knoll-images-<images.Version>.json of the images release.
type releaseManifest struct {
	Version string         `json:"version"`
	Images  []releaseImage `json:"images"`
}

// releaseImage is one image tarball of a release.
type releaseImage struct {
	Kind      string `json:"kind"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	File      string `json:"file"`
	Size      int64  `json:"size"`       // tarball bytes
	ImageSize int64  `json:"image_size"` // bytes on the engine
}

// releaseInfo is what the images release of this build offers. err says why
// the release source is not available; its text is shown to users as is.
type releaseInfo struct {
	src      *update.Source
	rel      *update.Release
	sums     map[string]string
	manifest releaseManifest
	err      error
	at       time.Time
}

// find is the tarball of kind for an engine architecture.
func (ri *releaseInfo) find(kind model.DenKind, arch string) (releaseImage, error) {
	if ri.err != nil {
		return releaseImage{}, ri.err
	}
	for _, im := range ri.manifest.Images {
		if im.Kind == string(kind) && im.OS == "linux" && im.Arch == arch {
			return im, nil
		}
	}
	return releaseImage{}, fmt.Errorf("Release %s has no %s image for linux/%s", ri.rel.Name(), kind, arch)
}

// releaseCache keeps the last release info. mu is held during a fetch, so
// only one fetch runs at a time.
type releaseCache struct {
	mu   sync.Mutex
	info *releaseInfo
}

// manifestName is the file name of the image manifest of this build.
func manifestName() string { return "knoll-images-" + images.Version + ".json" }

// releaseInfo returns the cached release info, fetching it when stale. It
// never fails: the result carries the reason when release is not available.
func (m *imageManager) releaseInfo(ctx context.Context) *releaseInfo {
	m.release.mu.Lock()
	defer m.release.mu.Unlock()
	if i := m.release.info; i != nil {
		ttl := releaseOKTTL
		if i.err != nil {
			ttl = releaseFailTTL
		}
		if time.Since(i.at) < ttl {
			return i
		}
	}
	// The result is cached: a caller that goes away must not cut the fetch.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	i := m.fetchRelease(fctx)
	i.at = time.Now()
	m.release.info = i
	if i.err != nil {
		m.r.log.Info("release images not available", "reason", i.err)
	}
	return i
}

// fetchRelease reads the den images of images.Version from the release
// images-<images.Version>. When that release does not exist, it reads the app
// release of this build: releases up to 0.2.7 carry their images themselves.
func (m *imageManager) fetchRelease(ctx context.Context) *releaseInfo {
	ri := &releaseInfo{}
	v, ok := update.CurrentVersion(m.r.cfg.Version)
	if !ok {
		ri.err = fmt.Errorf("Development build %s has no release images", m.r.cfg.Version)
		return ri
	}
	if m.r.deps.release == nil {
		ri.err = errors.New("This build has no release source")
		return ri
	}
	ri.src = m.r.deps.release(m.r.cfg.Home)
	tag := update.ImagesTag(images.Version)
	rel, err := ri.src.ByTag(ctx, tag)
	if errors.Is(err, update.ErrNotFound) {
		app, aerr := ri.src.ByVersion(ctx, v)
		switch {
		case aerr == nil && app.Asset(manifestName()) != "":
			rel, err = app, nil
		case aerr != nil && !errors.Is(aerr, update.ErrNotFound):
			ri.err = releaseReason(aerr, "v"+v.String(), ri.src)
			return ri
		}
	}
	if err != nil {
		ri.err = releaseReason(err, tag, ri.src)
		return ri
	}
	ri.rel = rel
	if ri.sums, err = ri.src.Sums(ctx, rel); err != nil {
		ri.err = releaseReason(err, rel.Name(), ri.src)
		return ri
	}
	name := manifestName()
	sum, ok := ri.sums[name]
	if !ok {
		ri.err = fmt.Errorf("Release %s has no den images", rel.Name())
		return ri
	}
	dst := filepath.Join(m.r.cfg.Home, "images", name)
	if err := ri.src.Download(ctx, rel, name, sum, dst, nil); err != nil {
		ri.err = releaseReason(err, rel.Name(), ri.src)
		return ri
	}
	b, err := os.ReadFile(dst)
	if err == nil {
		err = json.Unmarshal(b, &ri.manifest)
	}
	if err != nil {
		ri.err = fmt.Errorf("Release %s: bad image manifest: %v", rel.Name(), err)
		return ri
	}
	if ri.manifest.Version != images.Version {
		ri.err = fmt.Errorf("Release %s has images %s, this build needs %s", rel.Name(), ri.manifest.Version, images.Version)
	}
	return ri
}

// releaseReason turns a release source error about the release name (a tag)
// into a short reason for users.
func releaseReason(err error, name string, src *update.Source) error {
	var auth *update.AuthError
	var netErr net.Error
	var urlErr *url.Error
	switch {
	case errors.As(err, &auth) && auth.HasToken:
		return errors.New("The update token cannot read the release")
	case errors.As(err, &auth):
		return errors.New("GitHub refuses the release without a token (the limit for requests without a token, or a private fork): set an update token")
	case errors.Is(err, update.ErrSignature):
		return errors.New("The release signature does not verify")
	case errors.Is(err, update.ErrChecksum):
		return errors.New("A release file does not match SHA256SUMS")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr), errors.As(err, &urlErr):
		return errors.New("Offline: the release server does not answer")
	case errors.Is(err, update.ErrNotFound):
		if src.Token == "" && src.Mirror == "" {
			return fmt.Errorf("Release %s not found (a private fork or mirror needs an update token)", name)
		}
		return fmt.Errorf("Release %s not found", name)
	}
	return fmt.Errorf("Release %s: %v", name, err)
}
