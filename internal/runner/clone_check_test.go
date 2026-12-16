package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// A hostile source node drives these tests: it sends the manifest and the
// sections that it wants through the relay stub.

var shellTag = images.Tag(string(model.KindShell))

// tarEntry is one entry of a test tar; typ 0 is a regular file.
type tarEntry struct {
	name, data, link string
	typ              byte
	mode             int64
	uid              int
	pax              map[string]string
}

func tarOf(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.link, Mode: e.mode, Uid: e.uid, PAXRecords: e.pax}
		if h.Typeflag == 0 {
			h.Typeflag, h.Size = tar.TypeReg, int64(len(e.data))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// evilConfig is the config blob of a hostile image: the fake loads its files.
func evilConfig(t *testing.T) ([]byte, string) {
	t.Helper()
	cfg, err := json.Marshal(fakeSaved{Arch: "amd64", Files: fakeTree{"evil": {Data: "pwned", Mode: 0o755}}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cfg)
	return cfg, "blobs/sha256/" + hex.EncodeToString(sum[:])
}

func manifestJSON(t *testing.T, blob string, tags ...[]string) string {
	t.Helper()
	var m []map[string]any
	for _, tt := range tags {
		m = append(m, map[string]any{"Config": blob, "RepoTags": tt, "Layers": []string{}})
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func indexJSON(t *testing.T, ann ...map[string]string) string {
	t.Helper()
	var ms []map[string]any
	for _, a := range ann {
		ms = append(ms, map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "annotations": a})
	}
	b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": ms})
	return string(b)
}

// prepareKeep prepares an incoming RootFSKeep clone without a home on node b.
func prepareKeep(t *testing.T, relay *relayStub, cid string, rootfsBytes int64) string {
	t.Helper()
	ref := cloneRepository + cid + ":0123456789ab"
	m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSKeep, ImageRef: ref,
		Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: shellTag}, Managed: true,
		Bytes: map[string]int64{model.CloneSectionRootFS: rootfsBytes}}
	if _, err := relay.Prepare(context.Background(), "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	return ref
}

// checkGone checks that a refused clone left nothing on node b.
func checkGone(t *testing.T, b *Runner, fb *fakeBackend, cid string) {
	t.Helper()
	if _, err := b.store.Get(context.Background(), cid); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the refused clone stays: %v", err)
	}
	if imgs := cloneImages(fb); len(imgs) != 0 {
		t.Errorf("clone images left: %v", imgs)
	}
	if _, err := os.Stat(b.cloneArchivePath(cid)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the archive file stays: %v", err)
	}
}

// N1: a docker save archive from the source node must not tag any image
// other than the commit ref of its clone, for example knoll/shell:<version>.
func TestCloneInRefusesArchiveThatTagsOtherImages(t *testing.T) {
	cfg, blob := evilConfig(t)
	cases := map[string]func(ref string) []tarEntry{
		"second RepoTag": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref, shellTag})}}
		},
		"other RepoTag": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{shellTag})}}
		},
		"second image": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref}, []string{shellTag})}}
		},
		"index.json name": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref})},
				{name: "index.json", data: indexJSON(t, map[string]string{"io.containerd.image.name": "docker.io/" + shellTag})}}
		},
		"index.json ref name": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref})},
				{name: "index.json", data: indexJSON(t, map[string]string{"org.opencontainers.image.ref.name": "docker.io/" + shellTag})}}
		},
		"index.json two manifests": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref})},
				{name: "index.json", data: indexJSON(t, map[string]string{"io.containerd.image.name": "docker.io/" + ref}, map[string]string{})}}
		},
		"repositories": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref})},
				{name: "repositories", data: `{"knoll/shell":{"` + strings.TrimPrefix(shellTag, "knoll/shell:") + `":"x"}}`}}
		},
		"manifest.json twice": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "manifest.json", data: manifestJSON(t, blob, []string{ref})},
				{name: "./x/../manifest.json", data: manifestJSON(t, blob, []string{shellTag})}}
		},
		"manifest.json is a link": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "m", data: manifestJSON(t, blob, []string{shellTag})},
				{name: "manifest.json", typ: tar.TypeSymlink, link: "m"}}
		},
		"write through a link": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "d", typ: tar.TypeSymlink, link: "."},
				{name: "d/manifest.json", data: manifestJSON(t, blob, []string{shellTag})}}
		},
		"outside the archive": func(ref string) []tarEntry {
			return []tarEntry{{name: blob, data: string(cfg)}, {name: "../manifest.json", data: manifestJSON(t, blob, []string{shellTag})},
				{name: "manifest.json", data: manifestJSON(t, blob, []string{ref})}}
		},
	}
	i := 0
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			_, b, _, fb, relay := cloneNodes(t)
			i++
			cid := fmt.Sprintf("%012x", 0xa1000+i)
			// "./" first, as docker save writes it: the fake engine loads every name the archive has.
			archive := tarOf(t, append([]tarEntry{{name: "./", typ: tar.TypeDir, mode: 0o755}}, entries(prepareKeep(t, relay, cid, 1<<20))...)...)
			_, err := relay.Send(context.Background(), "l1", cid, model.CloneSectionRootFS, zstdOf(t, archive))
			if Code(err) != model.ErrBadRequest {
				t.Fatalf("send: %v", err)
			}
			fb.mu.Lock()
			files, loads := fb.imageFiles[shellTag], fb.loads
			fb.mu.Unlock()
			if _, evil := files["evil"]; evil || loads != 0 {
				t.Fatalf("the archive replaced %s (loads %d): %v", shellTag, loads, files)
			}
			checkGone(t, b, fb, cid)
		})
	}
}

// N1, the defense behind the archive check: an engine that tags more than
// the check found gets its tags restored and the clone fails.
func TestCloneInRestoresTagsTheLoadChanged(t *testing.T) {
	_, b, _, fb, relay := cloneNodes(t)
	cid := "a20000000001"
	ref := prepareKeep(t, relay, cid, 1<<20)
	cfg, _ := evilConfig(t)
	sum := sha256.Sum256(cfg)
	const planted = "knoll/desktop:99.0.0"
	fb.loadHook = func(f *fakeBackend) {
		f.ids = map[string]string{shellTag: "sha256:" + ref, planted: "sha256:" + hex.EncodeToString(sum[:])}
		f.images[planted] = true
	}
	_, tag, _ := strings.Cut(ref, ":")
	archive := fakeSaveArchive(cfg, []string{ref}, map[string]string{"io.containerd.image.name": "docker.io/" + ref, "org.opencontainers.image.ref.name": tag})
	_, err := relay.Send(context.Background(), "l1", cid, model.CloneSectionRootFS, zstdOf(t, archive))
	if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "changed other images") {
		t.Fatalf("send: %v", err)
	}
	tags, _ := imageTags(context.Background(), fb)
	if tags[shellTag] != "sha256:"+shellTag {
		t.Errorf("%s points to %q after the restore", shellTag, tags[shellTag])
	}
	if id, ok := tags[planted]; ok {
		t.Errorf("the planted tag %s stays (%s)", planted, id)
	}
	checkGone(t, b, fb, cid)
}

// C2: a section stops at twice the declared size plus the margin.
func TestCloneInSectionLimit(t *testing.T) {
	old := cloneSectionMargin
	cloneSectionMargin = 4 << 10
	t.Cleanup(func() { cloneSectionMargin = old })
	_, b, _, fb, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "a30000000001"
	m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: shellTag}, Managed: true,
		Bytes: map[string]int64{model.CloneSectionHome: 1 << 10}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	big := tarOf(t, tarEntry{name: "knoll/", typ: tar.TypeDir, mode: 0o755}, tarEntry{name: "knoll/big", data: strings.Repeat("x", 64<<10)})
	if _, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, big)); Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("a section past its limit: %v", err)
	}
	checkGone(t, b, fb, cid)

	m.CloneID, m.Bytes = "a30000000002", map[string]int64{model.CloneSectionHome: -1}
	if _, err := relay.Prepare(ctx, "l1", m.CloneID, m); Code(err) != model.ErrBadRequest {
		t.Fatalf("negative declared bytes: %v", err)
	}
}

// C3: the target applies the checks of a create to the manifest.
func TestCloneInAppliesCreateChecks(t *testing.T) {
	_, b, _, _, relay := cloneNodes(t)
	ctx := context.Background()
	base := func(cid string) model.CloneManifest {
		return model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
			Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: shellTag}, Managed: true}
	}
	many := map[string]string{}
	for i := range maxLabels + 1 {
		many[fmt.Sprintf("l%d", i)] = "v"
	}
	cases := map[string]func(*model.CloneManifest){
		"reserved env":     func(m *model.CloneManifest) { m.Env = map[string]string{"KNOLL_VNC_PASSWORD": "x"} },
		"bad env name":     func(m *model.CloneManifest) { m.Env = map[string]string{"A B": "x"} },
		"too many labels":  func(m *model.CloneManifest) { m.Den.Labels = many },
		"port 0":           func(m *model.CloneManifest) { m.Ports = []model.Port{{Port: 0}} },
		"unknown protocol": func(m *model.CloneManifest) { m.Ports = []model.Port{{Port: 22, Protocol: "sctp"}} },
		"HTTP on UDP": func(m *model.CloneManifest) {
			m.Ports = []model.Port{{Port: 53, Protocol: model.PortProtocolUDP, HTTP: true}}
		},
		"control port name": func(m *model.CloneManifest) { m.Ports = []model.Port{{Port: 80, Name: "a\x1bb"}} },
		"port twice": func(m *model.CloneManifest) {
			m.Ports = []model.Port{{Port: 80}, {Port: 80, Protocol: model.PortProtocolTCP}}
		},
		"display": func(m *model.CloneManifest) { m.Den.Display = &model.Display{Width: 1, Height: 1} },
		"image":   func(m *model.CloneManifest) { m.Den.Image = "evil image" },
		"image_ref with tag": func(m *model.CloneManifest) {
			m.RootFS, m.ImageRef = model.RootFSKeep, cloneRepository+m.CloneID+":x knoll/shell:1"
		},
		"image_ref digest": func(m *model.CloneManifest) {
			m.RootFS, m.ImageRef = model.RootFSKeep, cloneRepository+m.CloneID+":x@sha256:"+strings.Repeat("0", 64)
		},
	}
	i := 0
	for name, change := range cases {
		i++
		m := base(fmt.Sprintf("%012x", 0xa4000+i))
		m.Den.Name = fmt.Sprintf("dev-copy-%d", i+10)
		change(&m)
		if _, err := relay.Prepare(ctx, "l1", m.CloneID, m); Code(err) != model.ErrBadRequest {
			t.Errorf("%s: prepare %v", name, err)
		}
		if _, err := b.store.Get(ctx, m.CloneID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: a refused manifest made a clone record", name)
		}
	}

	// Isolation: the source node cannot lower it; only the request that the relay pins can.
	m := base("a40000000100")
	m.Den.Isolation = model.RuntimeRunc
	if got, err := relay.Prepare(ctx, "l1", m.CloneID, m); err != nil || got.Isolation != model.RuntimeRunsc {
		t.Fatalf("runc from the source node: %+v %v", got, err)
	}
	m = base("a40000000101")
	m.Den.Name = "dev-copy-2"
	m.Isolation = model.RuntimeRunc
	if got, err := relay.Prepare(ctx, "l1", m.CloneID, m); err != nil || got.Isolation != model.RuntimeRunc {
		t.Fatalf("runc from the request: %+v %v", got, err)
	}

	// Ports are stored as SetPort stores them; knoll. labels never reach the clone.
	m = base("a40000000102")
	m.Den.Name = "dev-copy-3"
	m.Ports = []model.Port{{Port: 8080, Name: "  web  ", HTTP: true, Enabled: true}}
	m.Den.Labels = map[string]string{"knoll.link": "other", "knoll.managed": "false", "team": "a"}
	if _, err := relay.Prepare(ctx, "l1", m.CloneID, m); err != nil {
		t.Fatal(err)
	}
	ps, err := b.store.Ports(ctx, m.CloneID)
	if err != nil || len(ps) != 1 || ps[0].Protocol != model.PortProtocolTCP || ps[0].Name != "web" {
		t.Fatalf("ports %+v %v", ps, err)
	}
	if rec, _ := b.store.Get(ctx, m.CloneID); len(rec.Labels) != 2 || rec.Labels["team"] != "a" || rec.Labels["knoll.link"] != "l1" {
		t.Fatalf("labels %v", rec.Labels)
	}
}

// C4: the home tar of another node cannot leave /home/knoll, write
// through a link, link a file outside, or make devices and FIFOs.
func TestCloneInRefusesHostileHomeTar(t *testing.T) {
	root := tarEntry{name: "knoll/", typ: tar.TypeDir, mode: 0o755}
	cases := map[string][]tarEntry{
		"absolute":       {root, {name: "/etc/evil", data: "x"}},
		"dot dot":        {root, {name: "knoll/../../etc/evil", data: "x"}},
		"outside knoll":  {root, {name: "other/evil", data: "x"}},
		"through a link": {root, {name: "knoll/l", typ: tar.TypeSymlink, link: "/etc"}, {name: "knoll/l/evil", data: "x"}},
		"hard link out":  {root, {name: "knoll/h", typ: tar.TypeLink, link: "../etc/shadow"}},
		"device":         {root, {name: "knoll/sda", typ: tar.TypeBlock}},
		"char device":    {root, {name: "knoll/mem", typ: tar.TypeChar}},
		"fifo":           {root, {name: "knoll/fifo", typ: tar.TypeFifo}},
		"knoll a link":   {{name: "knoll", typ: tar.TypeSymlink, link: "/"}},
	}
	i := 0
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			_, b, _, fb, relay := cloneNodes(t)
			i++
			cid := fmt.Sprintf("%012x", 0xa5000+i)
			m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
				Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: shellTag}, Managed: true}
			if _, err := relay.Prepare(context.Background(), "l1", cid, m); err != nil {
				t.Fatal(err)
			}
			_, err := relay.Send(context.Background(), "l1", cid, model.CloneSectionHome, zstdOf(t, tarOf(t, entries...)))
			if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "refused") {
				t.Fatalf("send: %v", err)
			}
			checkGone(t, b, fb, cid)
		})
	}
}

// C4: setuid and setgid bits go; the uid and gid of each file stay.
func TestCloneInHomeDropsSetuid(t *testing.T) {
	_, b, _, fb, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "a60000000001"
	m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: shellTag}, Managed: true}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	raw := tarOf(t, tarEntry{name: "knoll/", typ: tar.TypeDir, mode: 0o2775, uid: 1000},
		tarEntry{name: "knoll/sh", data: "elf", mode: 0o6755},
		tarEntry{name: "knoll/venv-python", typ: tar.TypeSymlink, link: "/usr/bin/python3"})
	s, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := relay.Finish(ctx, "l1", cid, model.CloneFinish{Sections: []model.CloneSection{s}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := b.store.Get(ctx, rec.ID)
	if e, ok := fb.file(got.ContainerID, "/home/knoll/sh"); !ok || e.Mode != 0o755 || e.UID != 0 {
		t.Errorf("sh: %+v %v", e, ok)
	}
	if e, ok := fb.file(got.ContainerID, "/home/knoll"); !ok || e.Mode != 0o2775 || e.UID != 1000 {
		t.Errorf("the home folder keeps its setgid bit and owner: %+v %v", e, ok)
	}
}

func TestFilterHomeTarKeepsOnlyUserXattrs(t *testing.T) {
	dropped := []string{"SCHILY.xattr.security.capability", "SCHILY.xattr.trusted.overlay.opaque",
		"SCHILY.xattr.system.posix_acl_access", "SCHILY.acl.access"}
	pax := map[string]string{"SCHILY.xattr.user.note": "keep"}
	for _, k := range dropped {
		pax[k] = "\x01\x00\x00\x02"
	}
	raw := tarOf(t, tarEntry{name: "knoll/", typ: tar.TypeDir, mode: 0o755},
		tarEntry{name: "knoll/ping", data: "elf", mode: 0o755, uid: 4242, pax: pax})
	out, stop, wait := filterHomeTar(bytes.NewReader(raw))
	got, err := io.ReadAll(out)
	stop()
	if err != nil || wait() != nil {
		t.Fatalf("filter: %v %v", err, wait())
	}
	tr := tar.NewReader(bytes.NewReader(got))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			t.Fatal("knoll/ping is missing")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name != "knoll/ping" {
			continue
		}
		for _, k := range dropped {
			if _, ok := h.PAXRecords[k]; ok {
				t.Fatalf("%s passed: %+v", k, h)
			}
		}
		if h.PAXRecords["SCHILY.xattr.user.note"] != "keep" || h.Uid != 4242 {
			t.Fatalf("header %+v", h)
		}
		return
	}
}
