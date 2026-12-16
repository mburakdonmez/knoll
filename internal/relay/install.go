package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
	"github.com/mburakdonmez/knoll/scripts"
)

// The relay serves its install scripts, the signed release files of its own version and its images
// release images-<imgver>, so a new machine needs no GitHub token (docs/relay.md#add-a-node).

// releaseRetry is how long a failed SHA256SUMS load is kept before a new try.
const releaseRetry = time.Minute

// releaseCache is one release that the relay serves.
type releaseCache struct {
	mu       sync.Mutex
	sums     *update.SignedSums // nil until loaded
	rel      *update.Release    // nil until a file must be downloaded
	err      error              // the last failure, kept for releaseRetry
	failedAt time.Time
	files    map[string]*sync.Mutex // one download at a time per file
	verified map[string]bool        // files checked against SHA256SUMS
}

// releaseVersion is the release that this relay serves; false for a development build.
func (rl *Relay) releaseVersion() (update.Version, bool) {
	v, ok := update.ParseVersion(rl.cfg.Version)
	return v, ok && rl.cfg.Version != "" && rl.cfg.Version != "dev"
}

// servedTags are the releases that this relay serves: its app release and
// its images release. nil for a development build.
func (rl *Relay) servedTags() []string {
	v, ok := rl.releaseVersion()
	if !ok {
		return nil
	}
	return []string{"v" + v.String(), update.ImagesTag(images.Version)}
}

// served is the cache of tag; nil when the relay does not serve tag.
func (rl *Relay) served(tag string) *releaseCache {
	switch tags := rl.servedTags(); {
	case len(tags) == 0:
		return nil
	case tag == tags[0]:
		return &rl.releases
	case tag == tags[1]:
		return &rl.imageRelease
	}
	return nil
}

func (rl *Relay) releaseSource() *update.Source {
	if rl.cfg.ReleaseSource != nil {
		return rl.cfg.ReleaseSource()
	}
	s, _ := update.LoadSettings(rl.cfg.Home)
	return update.NewSource(s)
}

func (rl *Relay) releaseDir(tag string) string {
	return filepath.Join(rl.cfg.Home, "release-cache", tag)
}

// signedSums is the verified SHA256SUMS of tag, a release that the relay
// serves: from the cache, else from the release source.
func (rl *Relay) signedSums(ctx context.Context, tag string) (*update.SignedSums, error) {
	c := rl.served(tag)
	if c == nil {
		return nil, errors.New("this relay is a development build: it serves no release files")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sums != nil {
		return c.sums, nil
	}
	if c.err != nil && rl.cfg.Now().Sub(c.failedAt) < releaseRetry {
		return nil, c.err
	}
	src := rl.releaseSource()
	dir := rl.releaseDir(tag)
	// The cache: SHA256SUMS and its signature, checked again with the keys of this build.
	if sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS")); err == nil {
		if sig, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS.sig")); err == nil {
			if files, err := update.VerifySums(sums, sig, src.Keys); err == nil {
				c.sums = &update.SignedSums{Files: files, Sums: sums, Sig: sig}
				return c.sums, nil
			}
		}
	}
	ss, rel, err := rl.fetchSums(ctx, src, tag)
	if err != nil {
		c.err, c.failedAt = err, rl.cfg.Now()
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS"), ss.Sums, 0o600)
		_ = os.WriteFile(filepath.Join(dir, "SHA256SUMS.sig"), ss.Sig, 0o600)
	}
	rl.pruneReleases()
	c.sums, c.rel, c.err = ss, rel, nil
	return ss, nil
}

func (rl *Relay) fetchSums(ctx context.Context, src *update.Source, tag string) (*update.SignedSums, *update.Release, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rel, err := lookupRelease(ctx, src, tag)
	if err != nil {
		return nil, nil, releaseErr(tag, err)
	}
	ss, err := src.SignedSums(ctx, rel)
	if err != nil {
		return nil, nil, releaseErr(tag, err)
	}
	return ss, rel, nil
}

// lookupRelease is the release of tag: v<version>, or a tag such as images-<imgver>.
func lookupRelease(ctx context.Context, src *update.Source, tag string) (*update.Release, error) {
	if v, ok := update.ParseVersion(tag); ok {
		return src.ByVersion(ctx, v)
	}
	return src.ByTag(ctx, tag)
}

// releaseErr names the operator's fix for a release source failure.
func releaseErr(tag string, err error) error {
	name := "Knoll " + tag
	if !strings.HasPrefix(tag, "v") {
		name = "the release " + tag
	}
	if errors.As(err, new(*update.AuthError)) {
		return fmt.Errorf("the relay cannot read %s from GitHub: %w. The relay operator sets an update token on the relay host (update_token in config.json, or KNOLL_RELEASE_TOKEN)", name, err)
	}
	return fmt.Errorf("the relay cannot read %s: %w", name, err)
}

// pruneReleases removes the cached files of the releases that the relay no longer serves.
func (rl *Relay) pruneReleases() {
	root := filepath.Join(rl.cfg.Home, "release-cache")
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	keep := rl.servedTags()
	for _, e := range entries {
		if !slices.Contains(keep, e.Name()) {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				rl.log.Warn("remove old release files", "dir", e.Name(), "err", err)
			}
		}
	}
}

// releaseFile is the path of a checked file of the release tag, downloaded on first use.
func (rl *Relay) releaseFile(ctx context.Context, tag string, ss *update.SignedSums, name string) (string, error) {
	c := rl.served(tag)
	sum := ss.Files[name]
	path := filepath.Join(rl.releaseDir(tag), name)
	c.mu.Lock()
	if c.files == nil {
		c.files, c.verified = map[string]*sync.Mutex{}, map[string]bool{}
	}
	fm := c.files[name]
	if fm == nil {
		fm = &sync.Mutex{}
		c.files[name] = fm
	}
	done := c.verified[name]
	c.mu.Unlock()
	if done {
		return path, nil
	}
	fm.Lock()
	defer fm.Unlock()
	if update.VerifyFile(path, sum) != nil {
		rel, err := rl.release(ctx, c, tag)
		if err != nil {
			return "", err
		}
		// Download checks the file against SHA256SUMS before it renames it to path.
		if err := rl.releaseSource().Download(ctx, rel, name, sum, path, nil); err != nil {
			return "", releaseErr(tag, err)
		}
		rl.log.Info("release file cached", "file", name, "release", tag)
	}
	c.mu.Lock()
	c.verified[name] = true
	c.mu.Unlock()
	return path, nil
}

// release is the release of tag with its download URLs.
func (rl *Relay) release(ctx context.Context, c *releaseCache, tag string) (*update.Release, error) {
	c.mu.Lock()
	rel := c.rel
	c.mu.Unlock()
	if rel != nil {
		return rel, nil
	}
	rel, err := lookupRelease(ctx, rl.releaseSource(), tag)
	if err != nil {
		return nil, releaseErr(tag, err)
	}
	c.mu.Lock()
	c.rel = rel
	c.mu.Unlock()
	return rel, nil
}

func (rl *Relay) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	b := scripts.InstallSh
	if strings.HasSuffix(r.URL.Path, ".ps1") {
		b = scripts.InstallPs1
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

// handleReleaseFile is GET /releases/download/{tag}/{name} and
// /releases/latest/download/{name}: only the relay's version and its images
// release, only the files in their signed SHA256SUMS.
func (rl *Relay) handleReleaseFile(w http.ResponseWriter, r *http.Request) {
	tags := rl.servedTags()
	if len(tags) == 0 {
		http.Error(w, "this relay is a development build: it serves no release files", http.StatusNotFound)
		return
	}
	tag := tags[0]
	if t := r.PathValue("tag"); t != "" {
		tag = t
	}
	if rl.served(tag) == nil {
		http.Error(w, fmt.Sprintf("this relay serves only Knoll %s and its images %s: use /releases/download/%s/", tags[0], tags[1], tags[0]), http.StatusNotFound)
		return
	}
	name := r.PathValue("name")
	ss, err := rl.signedSums(r.Context(), tag)
	if err != nil {
		rl.log.Warn("release files", "release", tag, "err", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch name {
	case "SHA256SUMS", "SHA256SUMS.sig":
		b := ss.Sums
		if name == "SHA256SUMS.sig" {
			b = ss.Sig
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(b)
		return
	}
	if _, listed := ss.Files[name]; !listed || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == ".." {
		http.Error(w, "no such file in "+tag, http.StatusNotFound)
		return
	}
	path, err := rl.releaseFile(r.Context(), tag, ss, name)
	if err != nil {
		rl.log.Warn("release file", "file", name, "err", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		rl.log.Error("open release file", "file", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// handleInstallInfo is GET /api/v1/relay/install: the URLs of the install
// commands, and whether the relay can serve its release files.
func (rl *Relay) handleInstallInfo(w http.ResponseWriter, r *http.Request, _ *caller) {
	base := rl.publicURL(r)
	info := model.InstallInfo{ScriptURL: base + "/install.sh", PSScriptURL: base + "/install.ps1", ReleaseBase: base + "/releases"}
	var ss *update.SignedSums
	err := errors.New("this relay is a development build: it serves no release files")
	if v, ok := rl.releaseVersion(); ok {
		info.Version = v.String()
		ss, err = rl.signedSums(r.Context(), "v"+v.String())
	}
	if err != nil {
		info.Error = err.Error()
	} else {
		info.Ready = true
		for name := range ss.Files {
			info.Files = append(info.Files, name)
		}
		slices.Sort(info.Files)
	}
	writeJSON(w, http.StatusOK, info)
}

// handleAdminPairing is POST /api/v1/admin/teams/{team}/pairings: the
// operator makes a pairing code for any team.
func (rl *Relay) handleAdminPairing(w http.ResponseWriter, r *http.Request, c *caller) {
	t, ok := rl.adminTeamByPath(w, r)
	if !ok {
		return
	}
	p, err := rl.store.createPairing(r.Context(), t.ID, c.user.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
