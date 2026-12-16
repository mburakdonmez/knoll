package update

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// GitHubAPI is the API URL of the repository whose releases Knoll updates from.
const GitHubAPI = "https://api.github.com/repos/mburakdonmez/knoll"

// Source env vars.
const (
	BaseEnv  = "KNOLL_UPDATE_BASE"   // a mirror: <base>/download/<tag>/ and <base>/latest/download/
	TokenEnv = "KNOLL_RELEASE_TOKEN" // GitHub token, when the setting update_token is empty
)

// ErrNotFound means that the release or the file does not exist (HTTP 404).
var ErrNotFound = errors.New("HTTP 404")

// ImagesTag is the tag of the release with the den images of images.Version
// imgver. Each app release of that images.Version uses it (docs/releasing.md).
func ImagesTag(imgver string) string { return "images-" + imgver }

// Source reads releases from GitHub or from a mirror.
type Source struct {
	API    string // GitHub API URL of the repository; used when Mirror is empty
	Mirror string // KNOLL_UPDATE_BASE
	Token  string // sent to the API and the mirror
	Keys   []ed25519.PublicKey
	HTTP   *http.Client
	// Files opens the files of a FilesRelease: the hub of a remote upgrade sends them.
	Files FilesFunc
}

// FilesFunc opens a release file by name; size is -1 when unknown.
type FilesFunc func(ctx context.Context, name string) (rc io.ReadCloser, size int64, err error)

// filesURL marks the asset URLs of a FilesRelease.
const filesURL = "files:"

// Release is one version that the source offers, or a release with a Tag
// that is not a version (ImagesTag).
type Release struct {
	Version     Version // zero when Tag is set
	Tag         string  // a tag that is not a version; "" for v<Version>
	Prerelease  bool
	PublishedAt time.Time
	Notes       string
	URL         string            // web page
	assets      map[string]string // name -> download URL
	files       bool              // every file comes from Source.Files
}

// Name is the tag of the release: Tag, else v<Version>.
func (r *Release) Name() string {
	if r.Tag != "" {
		return r.Tag
	}
	return "v" + r.Version.String()
}

// FilesRelease is version v with its files from Source.Files in place of a download.
func FilesRelease(v Version) *Release {
	return &Release{Version: v, Prerelease: v.Pre != "", files: true}
}

// Asset is the download URL of a file of the release; "" when missing.
func (r *Release) Asset(name string) string {
	if r.files {
		return filesURL + name
	}
	return r.assets[name]
}

// AuthError means the source refused the request or hid the repository (a private one answers 404).
type AuthError struct {
	Status   int
	HasToken bool
}

func (e *AuthError) Error() string {
	if e.HasToken {
		return fmt.Sprintf("the release source refused the GitHub token (HTTP %d): check that it can read the repository", e.Status)
	}
	return fmt.Sprintf("the release source needs a GitHub token (HTTP %d): GitHub limits requests without a token, or the source is private", e.Status)
}

func (s *Source) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 0}
}

// Date sends a HEAD request to the source and reads the HTTP Date header of
// any answer. host names the source. It sends no token.
func (s *Source) Date(ctx context.Context) (host string, date time.Time, err error) {
	base := s.API
	if s.Mirror != "" {
		base = s.Mirror
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, base, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	host = req.URL.Host
	req.Header.Set("User-Agent", "knoll-updater")
	resp, err := s.client().Do(req)
	if err != nil {
		return host, time.Time{}, err
	}
	resp.Body.Close()
	if date, err = http.ParseTime(resp.Header.Get("Date")); err != nil {
		return host, time.Time{}, fmt.Errorf("%s sent no valid Date header", host)
	}
	return host, date, nil
}

func (s *Source) get(ctx context.Context, url, accept string, header http.Header) (*http.Response, error) {
	if name, ok := strings.CutPrefix(url, filesURL); ok {
		return s.open(ctx, name)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if s.Token != "" {
		// net/http drops this header on a redirect to another host (the asset store).
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	req.Header.Set("User-Agent", "knoll-updater")
	return s.client().Do(req)
}

// open answers a FilesRelease file like a download; the checks after it do not change.
func (s *Source) open(ctx context.Context, name string) (*http.Response, error) {
	if s.Files == nil {
		return nil, fmt.Errorf("%s comes from the hub: start the upgrade from the hub again", name)
	}
	rc, size, err := s.Files(ctx, name)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: rc, ContentLength: size}, nil
}

func (s *Source) getBytes(ctx context.Context, url, accept string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := s.get(ctx, url, accept, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := s.statusErr(resp, url); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func (s *Source) statusErr(resp *http.Response, url string) error {
	switch {
	case resp.StatusCode/100 == 2:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &AuthError{Status: resp.StatusCode, HasToken: s.Token != ""}
	case resp.StatusCode == http.StatusNotFound && s.Mirror == "" && strings.Contains(url, "/releases?"):
		// GitHub hides a private repository behind 404.
		return &AuthError{Status: resp.StatusCode, HasToken: s.Token != ""}
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("GET %s: %w", url, ErrNotFound)
	}
	return fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	Assets      []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"assets"`
}

func (g ghRelease) release() (*Release, bool) {
	v, ok := ParseVersion(g.TagName)
	if !ok || g.Draft {
		return nil, false
	}
	r := g.newRelease()
	r.Version, r.Prerelease = v, g.Prerelease || v.Pre != ""
	return r, true
}

func (g ghRelease) newRelease() *Release {
	r := &Release{Prerelease: g.Prerelease, PublishedAt: g.PublishedAt, Notes: g.Body, URL: g.HTMLURL, assets: map[string]string{}}
	for _, a := range g.Assets {
		r.assets[a.Name] = a.URL
	}
	return r
}

// Latest is the newest release of channel. stable takes the newest release
// that is not a pre-release, or the newest pre-release while none exists.
func (s *Source) Latest(ctx context.Context, channel string) (*Release, error) {
	if s.Mirror != "" {
		return s.mirrorRelease(ctx, "latest/download", Version{}, "")
	}
	b, err := s.getBytes(ctx, strings.TrimRight(s.API, "/")+"/releases?per_page=50", "application/vnd.github+json", 8<<20)
	if err != nil {
		return nil, err
	}
	var list []ghRelease
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("read the release list: %w", err)
	}
	var all []*Release
	for _, g := range list {
		if r, ok := g.release(); ok {
			all = append(all, r)
		}
	}
	return pick(all, channel), nil
}

// pick chooses the release for channel; nil when there is none.
func pick(all []*Release, channel string) *Release {
	sort.SliceStable(all, func(i, j int) bool { return all[i].Version.Compare(all[j].Version) > 0 })
	if channel != model.UpdateChannelBeta {
		for _, r := range all {
			if !r.Prerelease {
				return r
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
	return all[0]
}

// ByVersion is the release of version v.
func (s *Source) ByVersion(ctx context.Context, v Version) (*Release, error) {
	if s.Mirror != "" {
		return s.mirrorRelease(ctx, "download/v"+v.String(), v, "")
	}
	b, err := s.getBytes(ctx, strings.TrimRight(s.API, "/")+"/releases/tags/v"+v.String(), "application/vnd.github+json", 8<<20)
	if err != nil {
		return nil, err
	}
	var g ghRelease
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, fmt.Errorf("read release v%s: %w", v, err)
	}
	r, ok := g.release()
	if !ok {
		return nil, fmt.Errorf("v%s is not a published release", v)
	}
	return r, nil
}

// ByTag is the release of a tag that is not a version, for example ImagesTag.
// A missing release is ErrNotFound.
func (s *Source) ByTag(ctx context.Context, tag string) (*Release, error) {
	if s.Mirror != "" {
		return s.mirrorRelease(ctx, "download/"+tag, Version{}, tag)
	}
	b, err := s.getBytes(ctx, strings.TrimRight(s.API, "/")+"/releases/tags/"+tag, "application/vnd.github+json", 8<<20)
	if err != nil {
		return nil, err
	}
	var g ghRelease
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, fmt.Errorf("read release %s: %w", tag, err)
	}
	if g.Draft || g.TagName != tag {
		return nil, fmt.Errorf("%s is not a published release: %w", tag, ErrNotFound)
	}
	r := g.newRelease()
	r.Tag = tag
	return r, nil
}

var sumsVersion = regexp.MustCompile(`knoll_([0-9][0-9A-Za-z.\-]*)_(?:darwin|linux|windows)_`)

// mirrorRelease reads the SHA256SUMS of a mirror directory. For a release
// without a tag, the version comes from the file names when want is zero.
func (s *Source) mirrorRelease(ctx context.Context, dir string, want Version, tag string) (*Release, error) {
	base := strings.TrimRight(s.Mirror, "/") + "/" + dir + "/"
	b, err := s.getBytes(ctx, base+"SHA256SUMS", "", 1<<20)
	if err != nil {
		return nil, err
	}
	sums, err := ParseSums(b)
	if err != nil {
		return nil, err
	}
	r := &Release{Version: want, Tag: tag, URL: base, assets: map[string]string{"SHA256SUMS": base + "SHA256SUMS", "SHA256SUMS.sig": base + "SHA256SUMS.sig"}}
	found := want != Version{} || tag != ""
	for name := range sums {
		r.assets[name] = base + name
		if m := sumsVersion.FindStringSubmatch(name); m != nil && !found {
			if v, ok := ParseVersion(m[1]); ok {
				r.Version, found = v, true
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("%sSHA256SUMS names no knoll archive", base)
	}
	r.Prerelease = tag != "" || r.Version.Pre != ""
	return r, nil
}

// Sums downloads SHA256SUMS and SHA256SUMS.sig of r and checks the signature.
func (s *Source) Sums(ctx context.Context, r *Release) (map[string]string, error) {
	ss, err := s.SignedSums(ctx, r)
	if err != nil {
		return nil, err
	}
	return ss.Files, nil
}

// SignedSums is a SHA256SUMS whose signature verified, with the file and its signature.
type SignedSums struct {
	Files     map[string]string // name -> SHA-256
	Sums, Sig []byte            // SHA256SUMS and SHA256SUMS.sig as downloaded
}

// SignedSums downloads SHA256SUMS and SHA256SUMS.sig of r and checks the signature.
func (s *Source) SignedSums(ctx context.Context, r *Release) (*SignedSums, error) {
	sumsURL, sigURL := r.Asset("SHA256SUMS"), r.Asset("SHA256SUMS.sig")
	if sumsURL == "" || sigURL == "" {
		return nil, fmt.Errorf("%s has no signed SHA256SUMS: it was released before the updater, update it by hand", r.Name())
	}
	sums, err := s.getBytes(ctx, sumsURL, "application/octet-stream", 1<<20)
	if err != nil {
		return nil, err
	}
	sig, err := s.getBytes(ctx, sigURL, "application/octet-stream", 4<<10)
	if err != nil {
		return nil, err
	}
	files, err := VerifySums(sums, sig, s.Keys)
	if err != nil {
		return nil, err
	}
	return &SignedSums{Files: files, Sums: sums, Sig: sig}, nil
}

// ProgressFunc gets the bytes written so far and the total size (0 when unknown).
type ProgressFunc func(done, total int64)

// Download fetches asset name of r into dst and checks it against sum. A
// partial dst+".part" from an earlier try is resumed with a Range request.
func (s *Source) Download(ctx context.Context, r *Release, name, sum, dst string, progress ProgressFunc) error {
	if err := VerifyFile(dst, sum); err == nil {
		return nil
	}
	url := r.Asset(name)
	if url == "" {
		return fmt.Errorf("%s has no file %s", r.Name(), name)
	}
	return s.DownloadURL(ctx, url, sum, dst, progress)
}

// DownloadURL fetches url into dst+".part" (three tries, resumed with a Range
// request), checks it against sum, and renames it to dst.
func (s *Source) DownloadURL(ctx context.Context, url, sum, dst string, progress ProgressFunc) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	part := dst + ".part"
	for attempt := 0; ; attempt++ {
		err := s.fetch(ctx, url, part, progress)
		if err == nil {
			break
		}
		if attempt >= 2 || ctx.Err() != nil || errors.As(err, new(*AuthError)) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	if err := VerifyFile(part, sum); err != nil {
		os.Remove(part) // a bad file must not be resumed
		return err
	}
	return os.Rename(part, dst)
}

func (s *Source) fetch(ctx context.Context, url, part string, progress ProgressFunc) error {
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	h := http.Header{}
	if have > 0 {
		h.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := s.get(ctx, url, "application/octet-stream", h)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var total int64
	switch {
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		return nil // complete already; the checksum decides
	case resp.StatusCode == http.StatusPartialContent && have > 0:
		if resp.ContentLength >= 0 {
			total = have + resp.ContentLength
		}
	case resp.StatusCode == http.StatusOK:
		if err := f.Truncate(0); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		have, total = 0, max(resp.ContentLength, 0)
	default:
		return s.statusErr(resp, url)
	}
	if progress != nil {
		progress(have, total)
	}
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			have += int64(n)
			if progress != nil {
				progress(have, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if total > 0 && have != total {
		return fmt.Errorf("download of %s ended at %d of %d bytes", url, have, total)
	}
	return f.Sync()
}

// source is the release source of a download: the hub's files once after UpgradeFrom, else the settings.
func (m *Manager) source() *Source {
	m.mu.Lock()
	src := m.hubSrc
	m.hubSrc = nil
	m.mu.Unlock()
	if src != nil {
		return src
	}
	return m.cfg.NewSource(m.settings())
}

// useHub makes v, with its files from the hub, the update of the next job
// when this node cannot read the releases. undo puts the state back; nil
// when the node downloads itself.
func (m *Manager) useHub(ctx context.Context, v Version, files FilesFunc) (undo func()) {
	p := m.cfg.Plan
	// Homebrew downloads the release itself, with the token of this node.
	if files == nil || v.Compare(m.current) <= 0 || m.unsupported() != "" || p.Method == model.UpdateMethodHomebrew || p.Asset(v) == "" {
		return nil
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	busy := m.installed || (m.rel != nil && !m.rel.files) ||
		m.state == model.UpdateDownloading || m.state == model.UpdateInstalling || m.state == model.UpdateChecking || m.state == model.UpdateReady
	m.mu.Unlock()
	if busy {
		return nil
	}
	if err := m.check(ctx); err == nil || ctx.Err() != nil {
		return nil
	}
	src := m.cfg.NewSource(m.settings())
	src.Files = files
	m.mu.Lock()
	defer m.mu.Unlock()
	state, msg, auth, rel := m.state, m.err, m.auth, m.rel
	if m.staged != nil {
		m.staged.Discard()
	}
	m.state, m.err, m.auth, m.rel, m.hubSrc = model.UpdateAvailable, "", false, FilesRelease(v), src
	m.sums, m.file, m.staged, m.verified, m.updater = nil, "", nil, false, updaterFile{}
	m.log.Info("update from the hub's files", "current", m.current, "version", v)
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.hubSrc == src {
			m.state, m.err, m.auth, m.rel, m.hubSrc = state, msg, auth, rel, nil
		}
	}
}

// HubFiles are the release files of v that a node of plan p reads from the hub, in the order it reads them:
// the signed sums, the update, and the CLI archive with the updater of v when the update has none.
func (p Plan) HubFiles(v Version) []string {
	files := []string{"SHA256SUMS", "SHA256SUMS.sig", p.Asset(v)}
	if u := p.UpdaterAsset(v); u != "" && u != p.Asset(v) {
		files = append(files, u)
	}
	return files
}
