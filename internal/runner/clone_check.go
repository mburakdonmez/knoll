package runner

import (
	"archive/tar"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/distribution/reference"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
)

// cloneSectionMargin is added to twice the declared size of a section. Tests shorten it.
var cloneSectionMargin int64 = 1 << 30

// cloneSectionLimit is the most decoded bytes of a section: the declared size is an estimate without tar headers.
func cloneSectionLimit(declared int64) int64 {
	return 2*max(declared, 0) + cloneSectionMargin
}

// sectionLimit fails a read past the limit of a section.
type sectionLimit struct {
	r     io.Reader
	name  string
	left  int64
	limit int64
}

func (s *sectionLimit) Read(p []byte) (int, error) {
	if s.left <= 0 {
		// One more byte tells a section of exactly the limit from a longer one.
		var one [1]byte
		n, err := s.r.Read(one[:])
		if n > 0 {
			return 0, badRequest("section %s is larger than %d bytes, the limit for the size that the source node declared", s.name, s.limit)
		}
		return 0, err
	}
	if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.r.Read(p)
	s.left -= int64(n)
	return n, err
}

// cloneArchivePath is the file that holds the image archive of incoming clone id until it is loaded.
func (r *Runner) cloneArchivePath(id string) string {
	return filepath.Join(r.cfg.Home, "clones", id+".tar")
}

// Limits of the image archive check.
const (
	archiveMetaMax = 4 << 20 // manifest.json, index.json, repositories
	archiveHashMax = 4 << 20 // smaller files are hashed: their digests can be image ids
)

// archiveMeta are the files of a docker save archive that name images.
var archiveMeta = map[string]bool{"manifest.json": true, "index.json": true, "repositories": true, "oci-layout": true}

// imageArchive is what checkImageArchive found in a docker save archive.
type imageArchive struct {
	ids map[string]bool // image ids it can make: SHA-256 of small files (configs), blob digests (manifests)
}

// checkImageArchive reads a docker save archive to its end and refuses it unless loading it tags only ref.
func checkImageArchive(r io.Reader, ref string) (imageArchive, error) {
	out := imageArchive{ids: map[string]bool{}}
	want, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return out, badRequest("invalid image_ref %q: %v", ref, err)
	}
	tagged, ok := want.(reference.NamedTagged)
	if !ok {
		return out, badRequest("image_ref %q has no tag", ref)
	}
	refuse := func(format string, a ...any) error {
		return badRequest("the image archive of the clone is refused: "+format, a...)
	}
	tr := tar.NewReader(r)
	meta := map[string][]byte{}
	links := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, refuse("%v", err)
		}
		name, ok := archiveName(h.Name)
		if !ok {
			return out, refuse("entry %q is outside the archive", h.Name)
		}
		if p := linkedParent(name, links); p != "" {
			return out, refuse("entry %q is under the link %q", h.Name, p)
		}
		if archiveMeta[name] {
			if h.Typeflag != tar.TypeReg {
				return out, refuse("%s is not a regular file", name)
			}
			if _, dup := meta[name]; dup {
				return out, refuse("%s is in the archive twice", name)
			}
			if h.Size > archiveMetaMax {
				return out, refuse("%s is larger than %d bytes", name, archiveMetaMax)
			}
		}
		switch h.Typeflag {
		case tar.TypeReg:
			if archiveMeta[name] {
				data, err := io.ReadAll(tr)
				if err != nil {
					return out, refuse("%v", err)
				}
				meta[name] = data
			} else if h.Size <= archiveHashMax {
				sum := sha256.New()
				if _, err := io.Copy(sum, tr); err != nil {
					return out, refuse("%v", err)
				}
				out.ids["sha256:"+hex.EncodeToString(sum.Sum(nil))] = true
			}
		case tar.TypeDir, tar.TypeLink:
		case tar.TypeSymlink:
			links[name] = true
		default:
			return out, refuse("entry %q has type %q", h.Name, h.Typeflag)
		}
		if d, ok := strings.CutPrefix(name, "blobs/sha256/"); ok && !strings.Contains(d, "/") {
			out.ids["sha256:"+d] = true
		}
	}
	if err := checkManifestJSON(meta["manifest.json"], want); err != nil {
		return out, refuse("%v", err)
	}
	if raw, ok := meta["index.json"]; ok {
		if err := checkIndexJSON(raw, tagged); err != nil {
			return out, refuse("%v", err)
		}
	}
	if raw, ok := meta["repositories"]; ok {
		if err := checkRepositories(raw, want); err != nil {
			return out, refuse("%v", err)
		}
	}
	return out, nil
}

// archiveName is the clean name of a tar entry; false when it is absolute or leaves the archive.
func archiveName(name string) (string, bool) {
	if strings.HasPrefix(name, "/") {
		return "", false
	}
	c := path.Clean(name)
	if c == ".." || strings.HasPrefix(c, "../") {
		return "", false
	}
	return c, true
}

// linkedParent is the first parent of name that is a symbolic link entry: an extract writes through it.
func linkedParent(name string, links map[string]bool) string {
	for p := path.Dir(name); p != "." && p != "/"; p = path.Dir(p) {
		if links[p] {
			return p
		}
	}
	return ""
}

// sameRef reports whether two image references name the same repository and tag.
func sameRef(a string, want reference.Named) bool {
	n, err := reference.ParseNormalizedNamed(a)
	return err == nil && n.String() == want.String()
}

func checkManifestJSON(raw []byte, want reference.Named) error {
	if raw == nil {
		return errors.New("manifest.json is missing")
	}
	var m []struct {
		RepoTags []string
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("manifest.json: %v", err)
	}
	if len(m) != 1 {
		return fmt.Errorf("manifest.json has %d images, want 1", len(m))
	}
	if len(m[0].RepoTags) != 1 || !sameRef(m[0].RepoTags[0], want) {
		return fmt.Errorf("manifest.json tags %q, want only %s", m[0].RepoTags, reference.FamiliarString(want))
	}
	return nil
}

func checkIndexJSON(raw []byte, want reference.NamedTagged) error {
	var idx struct {
		Manifests []struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &idx); err != nil {
		return fmt.Errorf("index.json: %v", err)
	}
	if len(idx.Manifests) != 1 {
		return fmt.Errorf("index.json has %d manifests, want 1", len(idx.Manifests))
	}
	a := idx.Manifests[0].Annotations
	if v, ok := a["io.containerd.image.name"]; ok && !sameRef(v, want) {
		return fmt.Errorf("index.json names %q, want %s", v, reference.FamiliarString(want))
	}
	if v, ok := a["org.opencontainers.image.ref.name"]; ok && v != want.Tag() && !sameRef(v, want) {
		return fmt.Errorf("index.json names %q, want %s", v, reference.FamiliarString(want))
	}
	return nil
}

func checkRepositories(raw []byte, want reference.Named) error {
	var repos map[string]map[string]string
	if err := json.Unmarshal(raw, &repos); err != nil {
		return fmt.Errorf("repositories: %v", err)
	}
	n := 0
	for repo, tags := range repos {
		for tag := range tags {
			n++
			if !sameRef(repo+":"+tag, want) {
				return fmt.Errorf("repositories names %s:%s, want %s", repo, tag, reference.FamiliarString(want))
			}
		}
	}
	if n > 1 {
		return fmt.Errorf("repositories names %d tags, want 1", n)
	}
	return nil
}

// cloneImageRef checks the commit ref of an incoming clone: knoll-clone/<id>:<tag>.
func cloneImageRef(ref, id string) error {
	n, err := reference.ParseNormalizedNamed(ref)
	if err == nil {
		_, tagged := n.(reference.NamedTagged)
		_, digested := n.(reference.Digested)
		if tagged && !digested && reference.FamiliarName(n) == cloneRepository+id && reference.FamiliarString(n) == ref {
			return nil
		}
	}
	return badRequest("image_ref must be a %s%s:<tag> reference (got %q)", cloneRepository, id, ref)
}

// imageTags maps every tag of an engine to its image id.
func imageTags(ctx context.Context, be backend.Backend) (map[string]string, error) {
	imgs, err := be.AllImages(ctx)
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	out := map[string]string{}
	for _, im := range imgs {
		for _, t := range im.Tags {
			out[t] = im.ID
		}
	}
	return out, nil
}

// restoreTags fails and undoes a load that tagged an image of the archive with a tag other than ref, in the engine with
// this identity.
func (r *Runner) restoreTags(ctx context.Context, be backend.Backend, identity string, before map[string]string, a imageArchive, ref string) error {
	want, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return err
	}
	ours := a.ids
	if img, err := be.InspectImage(ctx, ref); err == nil {
		ours[img.ID] = true
	}
	after, err := imageTags(ctx, be)
	if err != nil {
		return err
	}
	var changed []string
	for tag, id := range after {
		if before[tag] != id && ours[id] && !sameRef(tag, want) {
			changed = append(changed, tag)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	sort.Strings(changed)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	cctx, end := r.whileAnswers(cctx, be)
	defer end()
	for _, tag := range changed {
		if err := stillEngine(cctx, be, identity); err != nil {
			return err // these can be tags of another engine
		}
		var err error
		if old, ok := before[tag]; ok {
			err = be.TagImage(cctx, old, tag)
		} else {
			err = be.RemoveImage(cctx, tag)
		}
		if err != nil {
			r.log.Error("restore an image tag after a clone load", "image", tag, "err", err)
		}
	}
	return badRequest("the image archive of the clone changed other images of this node (%s): Knoll restored them", strings.Join(changed, ", "))
}

// filterHomeTar checks each entry of the home tar of an incoming clone (docs/ARCHITECTURE.md).
// wait returns the first refusal; call stop when out is no longer read.
func filterHomeTar(src io.Reader) (out io.Reader, stop func(), wait func() error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := copyHomeTar(pw, src)
		pw.CloseWithError(err)
		done <- err
	}()
	return pr, func() { pr.CloseWithError(io.ErrClosedPipe) }, func() error { return <-done }
}

// errHomeTar marks a refused entry of a home tar.
type errHomeTar struct{ msg string }

func (e *errHomeTar) Error() string {
	return "the /home/knoll archive of the clone is refused: " + e.msg
}

func copyHomeTar(dst io.Writer, src io.Reader) error {
	refuse := func(format string, a ...any) error { return &errHomeTar{msg: fmt.Sprintf(format, a...)} }
	tr, tw := tar.NewReader(src), tar.NewWriter(dst)
	links := map[string]bool{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name, ok := homeEntryName(h.Name)
		if !ok {
			return refuse("entry %q is outside knoll/", h.Name)
		}
		if p := linkedParent(name, links); p != "" {
			return refuse("entry %q is under the symbolic link %q", h.Name, p)
		}
		out := &tar.Header{Typeflag: h.Typeflag, Name: name, Mode: h.Mode, Uid: h.Uid, Gid: h.Gid, Uname: h.Uname, Gname: h.Gname, ModTime: h.ModTime}
		switch h.Typeflag {
		case tar.TypeDir:
			out.Name += "/"
		case tar.TypeReg:
			out.Size = h.Size
			out.Mode &^= 0o6000
		case tar.TypeSymlink:
			out.Linkname = h.Linkname // resolved in the container at use; nothing is written through it
			links[name] = true
		case tar.TypeLink:
			target, ok := homeEntryName(h.Linkname)
			if !ok || target == "knoll" {
				return refuse("hard link %q points to %q outside knoll/", h.Name, h.Linkname)
			}
			if p := linkedParent(target, links); p != "" || links[target] {
				return refuse("hard link %q points through the symbolic link %q", h.Name, cmp.Or(p, target))
			}
			out.Linkname = target
		default:
			return refuse("entry %q has type %q: devices, FIFOs and other special files are not copied", h.Name, h.Typeflag)
		}
		if name == "knoll" && h.Typeflag != tar.TypeDir {
			return refuse("knoll is not a folder")
		}
		// Only user.* xattrs: dockerd writes them as root, so trusted.*, security.* and system.* (ACLs) never pass.
		for k, v := range h.PAXRecords {
			if x, ok := strings.CutPrefix(k, "SCHILY.xattr."); ok && strings.HasPrefix(x, "user.") {
				if out.PAXRecords == nil {
					out.PAXRecords = map[string]string{}
				}
				out.PAXRecords[k] = v
			}
		}
		if err := tw.WriteHeader(out); err != nil {
			return err
		}
		if out.Typeflag == tar.TypeReg {
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	}
	return tw.Close()
}

// homeEntryName is the clean name of a home tar entry: "knoll" or under "knoll/".
func homeEntryName(name string) (string, bool) {
	c, ok := archiveName(name)
	if !ok || (c != "knoll" && !strings.HasPrefix(c, "knoll/")) {
		return "", false
	}
	return c, true
}

// checkCloneManifest applies the checks of a create to what the source node
// sends. It returns the ports, with their protocol and name as SetPort stores them.
func checkCloneManifest(m model.CloneManifest) ([]model.Port, error) {
	for name, n := range m.Bytes {
		if n < 0 {
			return nil, badRequest("bytes of section %s must not be negative", name)
		}
	}
	if err := validateEnv(m.Env); err != nil {
		return nil, err
	}
	if err := validateLabels(userLabels(m.Den.Labels)); err != nil {
		return nil, err
	}
	if err := validateImageRef(m.Den.Image); err != nil {
		return nil, err
	}
	if d := m.Den.Display; d != nil {
		if err := validateDisplay(*d); err != nil {
			return nil, err
		}
	}
	ports := make([]model.Port, 0, len(m.Ports))
	seen := map[portKey]bool{}
	for _, p := range m.Ports {
		if err := validPort(p.Port); err != nil {
			return nil, err
		}
		proto, err := portProtocol(p.Protocol)
		if err != nil {
			return nil, err
		}
		if proto == model.PortProtocolUDP && p.HTTP {
			return nil, badRequest("HTTP needs a TCP port (port %d/udp)", p.Port)
		}
		name, err := portName(p.Name)
		if err != nil {
			return nil, err
		}
		k := portKey{port: p.Port, proto: proto}
		if seen[k] {
			return nil, badRequest("port %d/%s is listed twice", p.Port, proto)
		}
		seen[k] = true
		ports = append(ports, model.Port{Port: p.Port, Protocol: proto, Name: name, HTTP: p.HTTP, Enabled: p.Enabled})
	}
	return ports, nil
}

// cloneFromName is the name of the source den for the log of a clone; its id when the name is not valid.
func cloneFromName(m model.CloneManifest) string {
	if n := m.Den.Labels[labelCloneFromName]; model.ValidDenName(n) {
		return n
	}
	return m.Source
}
