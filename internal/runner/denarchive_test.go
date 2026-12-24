package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/model"
)

// exportArchive exports den id into memory.
func exportArchive(t *testing.T, r *Runner, id string, live bool) []byte {
	t.Helper()
	e, err := r.ExportDen(context.Background(), id, live)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var buf bytes.Buffer
	if _, err := e.WriteTo(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// repack rewrites each entry of a den archive with edit.
func repack(t *testing.T, archive []byte, edit func(name string, data []byte) []byte) []byte {
	t.Helper()
	zr, err := zstd.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var out bytes.Buffer
	zw, _ := zstd.NewWriter(&out)
	tw := tar.NewWriter(zw)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		data = edit(h.Name, data)
		h.Size = int64(len(data))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = zw.Close()
	return out.Bytes()
}

// editManifest changes manifest.json of an archive.
func editManifest(t *testing.T, archive []byte, edit func(m map[string]any)) []byte {
	return repack(t, archive, func(name string, data []byte) []byte {
		if name != model.ArchiveManifestName {
			return data
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		edit(m)
		return mustJSON(t, m)
	})
}

// archiveLeftNothing checks that a failed import left no den, no image, no journal row and no file.
func archiveLeftNothing(t *testing.T, r *Runner, f *fakeBackend, dens int, imgs []string) {
	t.Helper()
	recs, err := r.store.List(context.Background())
	if err != nil || len(recs) != dens {
		t.Fatalf("dens after a failed import: %d (want %d) %v", len(recs), dens, err)
	}
	if got := cloneImages(f); strings.Join(got, ",") != strings.Join(imgs, ",") {
		t.Fatalf("images after a failed import: %v (want %v)", got, imgs)
	}
	journalEmpty(t, r)
	if ents, _ := os.ReadDir(filepath.Dir(r.cloneArchivePath("x"))); len(ents) != 0 {
		t.Fatalf("files of incoming images left: %v", ents)
	}
}

// An export and an import on the same node keep the files inside and outside /home/knoll,
// their owners and links, and the port settings. runc never comes from the archive.
func TestDenArchiveRoundTrip(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev", Isolation: model.RuntimeRunc,
		Env: map[string]string{"EDITOR": "nano"}, Labels: map[string]string{"team": "a"}})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	src, _ := r.store.Get(ctx, b.ID)
	f.putFile(src.ContainerID, "/home/knoll/m-home", fakeEntry{Data: "h", Mode: 0o644, UID: 4242, GID: 4242})
	f.putFile(src.ContainerID, "/home/knoll/m-link", fakeEntry{Data: "h", Mode: 0o644, UID: 4242, GID: 4242, Link: "m-home"})
	f.removeFile(src.ContainerID, "/home/knoll/.bashrc")
	f.putFile(src.ContainerID, "/opt/m/m-root", fakeEntry{Data: "r", Mode: 0o644})
	f.removeFile(src.ContainerID, "/etc/legal")
	on, off, name := true, false, "web"
	if _, err := r.SetPort(ctx, b.ID, 8080, model.PortProtocolTCP, model.PortRequest{Name: &name, HTTP: &on}, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetPort(ctx, b.ID, 53, model.PortProtocolUDP, model.PortRequest{Enabled: &off}, "u1"); err != nil {
		t.Fatal(err)
	}
	before := startedAt(f, src.ContainerID)

	archive := exportArchive(t, r, b.ID, false)
	after, _ := r.store.Get(ctx, b.ID)
	if after.State != model.StateRunning || !startedAt(f, src.ContainerID).After(before) {
		t.Fatalf("the den stops for the export and runs again: %s", after.State)
	}
	if imgs := cloneImages(f); len(imgs) != 0 {
		t.Fatalf("the export left images: %v", imgs)
	}
	journalEmpty(t, r)
	if ents, _ := os.ReadDir(r.exportsDir()); len(ents) != 0 {
		t.Fatalf("the export left files: %v", ents)
	}

	got, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "dev-copy" || got.State != model.StateRunning || got.ID == b.ID {
		t.Fatalf("imported den %+v", got)
	}
	rec, _ := r.store.Get(ctx, got.ID)
	if !strings.HasPrefix(rec.ContainerImage, cloneRepository+rec.ID+":") || rec.Isolation != model.RuntimeRunsc ||
		rec.Env["EDITOR"] != "nano" || rec.Labels["team"] != "a" {
		t.Fatalf("imported record: image %q isolation %s env %v labels %v", rec.ContainerImage, rec.Isolation, rec.Env, rec.Labels)
	}
	checkKeepMarkers(t, f, rec.ContainerID)
	ps, err := r.Ports(ctx, got.ID)
	if err != nil || len(ps) != 2 || ps[0].Port != 8080 || !ps[0].HTTP || ps[0].Name != "web" || ps[0].Enabled ||
		ps[1].Port != 53 || ps[1].Protocol != model.PortProtocolUDP || ps[1].Enabled {
		t.Fatalf("imported ports %+v %v", ps, err)
	}
	if imgs := cloneImages(f); len(imgs) != 1 || imgs[0] != rec.ContainerImage {
		t.Fatalf("images after the import: %v", imgs)
	}
	journalEmpty(t, r)

	// The same archive again, with a name of the caller.
	again, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{Name: "dev-2"})
	if err != nil || again.Name != "dev-2" {
		t.Fatalf("second import: %+v %v", again, err)
	}
}

// A part that differs from its SHA-256, and an archive of another version, leave nothing.
func TestDenArchiveRefused(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	f.putFile(src.ContainerID, "/home/knoll/notes", fakeEntry{Data: "home-content", Mode: 0o644, UID: 1000, GID: 1000})
	archive := exportArchive(t, r, src.ID, true)
	loads := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.loads
	}
	loaded := loads()

	flip := func(part string) []byte {
		return repack(t, archive, func(name string, data []byte) []byte {
			if name == part {
				data = bytes.Clone(data)
				i := bytes.Index(data, []byte("m-root"))
				if part == model.ArchivePartHome {
					i = bytes.Index(data, []byte("home-content"))
				}
				data[i] ^= 0x20
			}
			return data
		})
	}
	for _, part := range []string{model.ArchivePartRootFS, model.ArchivePartHome} {
		_, err := r.ImportDen(ctx, bytes.NewReader(flip(part)), model.ImportDenRequest{})
		if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("tampered %s: %v", part, err)
		}
		archiveLeftNothing(t, r, f, 1, nil)
		if part == model.ArchivePartRootFS && loads() != loaded {
			t.Fatal("an image with a wrong SHA-256 was loaded")
		}
	}

	for _, v := range []any{2, 0} {
		_, err := r.ImportDen(ctx, bytes.NewReader(editManifest(t, archive, func(m map[string]any) { m["version"] = v })), model.ImportDenRequest{})
		if Code(err) != model.ErrBadRequest || !strings.Contains(err.Error(), "format version") {
			t.Fatalf("version %v: %v", v, err)
		}
	}
	// A tag of the archive that exists on the node never moves to the import.
	zr, _ := zstd.NewReader(bytes.NewReader(archive))
	m, err := readArchiveManifest(tar.NewReader(zr))
	zr.Close()
	if err != nil || m.ImageRef == "" {
		t.Fatalf("manifest %+v %v", m, err)
	}
	base := images.Tag(string(model.KindShell))
	if err := f.TagImage(ctx, base, m.ImageRef); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{}); Code(err) != model.ErrConflict {
		t.Fatalf("an existing image_ref: %v", err)
	}
	f.mu.Lock()
	kept := f.idLocked(m.ImageRef) == f.idLocked(base)
	f.mu.Unlock()
	if !kept {
		t.Fatal("the import moved an existing tag")
	}
	_ = f.RemoveImage(ctx, m.ImageRef)
	archiveLeftNothing(t, r, f, 1, nil)
}

// Two imports of archives with the same image_ref never load at the same time. Else one loads over
// the tag of the other between its load and its retag, and that den runs the other root file system,
// or the undo of a failed load removes the image of the other import.
func TestDenArchiveImportsLoadOneAtATime(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	archive := exportArchive(t, r, src.ID, true)

	var mu sync.Mutex
	active, most := 0, 0
	first := make(chan struct{})
	var once sync.Once
	f.mu.Lock()
	f.loadGate = func() func() {
		mu.Lock()
		active++
		most = max(most, active)
		mu.Unlock()
		once.Do(func() {
			close(first)
			time.Sleep(500 * time.Millisecond) // the second import comes now
		})
		return func() {
			mu.Lock()
			active--
			mu.Unlock()
		}
	}
	f.mu.Unlock()

	errs := make(chan error, 2)
	imp := func(name string) {
		_, err := r.ImportDen(ctx, bytes.NewReader(archive), model.ImportDenRequest{Name: name})
		errs <- err
	}
	go imp("a")
	<-first
	go imp("b")
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if most != 1 {
		t.Fatalf("%d image loads ran at the same time", most)
	}
	if imgs := cloneImages(f); len(imgs) != 2 || imgs[0] == imgs[1] {
		t.Fatalf("images after 2 imports: %v", imgs)
	}
}
