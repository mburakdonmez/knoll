package runner

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/klauspost/compress/zstd"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/engine"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Limits of a den archive. Tests shorten nothing here.
const (
	archiveManifestMax = 1 << 20 // manifest.json
	archiveTrailMax    = 1 << 20 // zero blocks after the end of the tar
)

// exportsDir holds the parts of the exports of this process until they are sent.
func (r *Runner) exportsDir() string { return filepath.Join(r.cfg.Home, "exports") }

// removeStaleExports removes the parts of exports that a stop of Knoll interrupted.
func (r *Runner) removeStaleExports() {
	if err := os.RemoveAll(r.exportsDir()); err != nil {
		r.log.Warn("remove the files of interrupted exports", "dir", r.exportsDir(), "err", err)
	}
}

// DenExport is a den archive that is ready to send: its parts wait in files on the node.
type DenExport struct {
	// FileName is the suggested file name of the archive: <den name>.den.tar.zst.
	FileName string
	m        model.DenArchiveManifest
	dir      string
	r        *Runner
}

// ExportDen is GET /api/v1/dens/{id}/export: it copies den id as clone does (a running den
// stops for the copy and starts again, unless live) and stores the parts of its archive.
// The caller sends the archive with WriteTo and then calls Close.
func (r *Runner) ExportDen(ctx context.Context, id string, live bool) (*DenExport, error) {
	if err := r.notSnapshotting(id, true); err != nil {
		return nil, err
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return nil, err
	}
	be, err := r.denBackend(ctx, rec)
	if err != nil {
		return nil, err
	}
	src, err := r.cloneSource(ctx, rec, be)
	if err != nil {
		return nil, err
	}
	if rec.ContainerID == "" {
		return nil, conflict("den %s has no container", rec.Name)
	}
	p, err := sourcePlan(src, model.CloneRequest{Live: live})
	if err != nil {
		return nil, err
	}
	if len(p.plan.Blockers) > 0 {
		return nil, problemError(p.plan.Blockers[0])
	}
	need := src.ImageBytes + src.RootFSBytes + max(src.HomeBytes, 0)
	if free := hostinfo.DiskFree(r.cfg.Home); free > 0 && uint64(need) > free {
		return nil, &Error{Code: model.ErrConflict, Detail: model.CloneProblemDisk, Message: fmt.Sprintf(
			"The export of %s needs about %d MB in the Knoll folder of this node; %d MB are free.", rec.Name, need>>20, free>>20)}
	}
	exportID := newID()
	home, err := r.identityInUse(ctx, rec.Engine)
	if err != nil {
		return nil, err
	}
	d := cloneData{Name: rec.Name, SourceEngine: rec.Engine, TargetEngine: rec.Engine, LinkID: rec.LinkID,
		Mode: "stop", RootFS: model.RootFSKeep, HomeVolume: src.HomeVolume, HomesKnown: true, SourceHome: home, TargetHome: home}
	if live || rec.DeleteOnStop {
		d.Mode = "live"
	}
	var steps []engine.Step
	if p.stopCopy {
		steps = append(steps, engine.Step{ID: "stop", Label: "Stop the den", Secs: 10})
	}
	steps = append(steps, engine.Step{ID: "commit", Label: "Copy the files outside /home/knoll", Secs: 10})
	if src.HomeVolume {
		steps = append(steps, engine.Step{ID: "home", Label: "Copy /home/knoll", Bytes: max(src.HomeBytes, 0)})
	}
	if p.stopCopy {
		steps = append(steps, engine.Step{ID: "start-source", Label: "Start the den", Secs: 20})
	}
	steps = append(steps, engine.Step{ID: "save", Label: "Write the parts of the archive", Bytes: need})
	run := &cloneRun{id: exportID, source: rec.ID, export: true, tracker: engine.NewTracker(steps)}
	// Owned before the row exists: a recovery pass ends the rows that no one owns.
	r.mu.Lock()
	r.cloneRuns[exportID] = run
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.cloneRuns, exportID)
		r.mu.Unlock()
	}()
	if err := r.putPhase(ctx, exportID, rec.ID, store.CloneLocal, phaseStarted, &d); err != nil {
		return nil, err
	}
	start := time.Now()
	e, err := r.exportParts(ctx, rec, src, run, &d)
	// The journal row removes what the copy left: the staging container and volume, and the commit image.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), cleanupTimeout)
	defer cancel()
	if rerr := r.recoverCloneID(cctx, exportID); rerr != nil {
		r.log.Warn("clean up after an export", "den", rec.ID, "err", rerr)
	}
	ev := activity.CallerFrom(ctx).Event(rec.ID, model.ActivityGroupLifecycle, "den.export")
	ev.Text = "Exported the den to an archive"
	ev.Details = map[string]any{"mode": d.Mode, "took": time.Since(start).Round(time.Second).String()}
	if err != nil {
		ev.Text = "Export failed"
		if errors.Is(err, context.Canceled) {
			err = errors.New("the export was canceled")
		}
		r.LogEvent(ev, err)
		return nil, err
	}
	var bytes int64
	for _, p := range e.m.Parts {
		bytes += p.Bytes
	}
	ev.Details["bytes"] = bytes
	r.LogEvent(ev, nil)
	r.log.Info("den exported", "den", rec.ID, "name", rec.Name, "mode", d.Mode, "bytes", bytes, "took", time.Since(start).Round(time.Millisecond))
	return e, nil
}

// exportParts snapshots the den and writes the parts of its archive into files.
func (r *Runner) exportParts(ctx context.Context, rec store.Record, src model.CloneSource, run *cloneRun, d *cloneData) (*DenExport, error) {
	steps := &cloneSteps{t: run.tracker}
	snap, err := r.snapshotSource(ctx, store.Record{Den: model.Den{ID: run.id}}, run, d, steps, func(snap *snapshot) error {
		return r.stageHome(ctx, snap, run.id, d, store.CloneLocal, steps)
	})
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(r.exportsDir(), run.id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	e := &DenExport{FileName: rec.Name + model.DenArchiveExt, dir: dir, r: r}
	ok := false
	defer func() {
		if !ok {
			e.Close()
		}
	}()
	save := func(name string, open func() (io.ReadCloser, error)) error {
		rc, err := open()
		if err != nil {
			return err
		}
		defer rc.Close()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		hc := newHashCounter()
		_, err = io.Copy(io.MultiWriter(f, hc), &countingReader{ctx: ctx, r: rc, moved: func(n int64) { run.tracker.Received("save", n) }})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		s := hc.section(name)
		e.m.Parts = append(e.m.Parts, model.DenArchivePart{Name: name, Bytes: s.Bytes, SHA256: s.SHA256})
		return nil
	}
	if err := steps.run("save", func() error {
		if err := save(model.ArchivePartRootFS, func() (io.ReadCloser, error) { return snap.srcBE.SaveImage(ctx, d.CommitRef) }); err != nil {
			return err
		}
		if !d.HomeVolume {
			return nil
		}
		return save(model.ArchivePartHome, func() (io.ReadCloser, error) {
			return snap.srcBE.CopyFrom(ctx, d.StageID, cloneStageDir+"/knoll")
		})
	}); err != nil {
		return nil, err
	}
	ports := make([]model.ArchivePort, 0, len(src.Ports))
	for _, p := range src.Ports {
		ports = append(ports, model.ArchivePort{Port: p.Port, Protocol: p.Protocol, Name: p.Name, HTTP: p.HTTP, Enabled: p.Enabled})
	}
	e.m.Format, e.m.Version = model.DenArchiveFormat, model.DenArchiveVersion
	e.m.ExportedAt = time.Now().UTC().Truncate(time.Second)
	e.m.ExportedBy = "Knoll " + r.version()
	e.m.ImageRef = d.CommitRef
	e.m.Den = model.DenArchiveDen{
		Name: rec.Name, Kind: rec.Kind, Image: rec.Image, Engine: rec.Engine, Isolation: rec.Isolation, Arch: src.Arch,
		Resources: rec.Resources, Display: rec.Display, Env: maps.Clone(rec.Env), Labels: userLabels(rec.Labels),
		Managed: rec.Managed, CreatedAt: rec.CreatedAt.UTC(), Ports: ports,
	}
	ok = true
	return e, nil
}

// version is the Knoll version of this node.
func (r *Runner) version() string {
	return cmp.Or(r.cfg.Version, "dev")
}

// Manifest is the manifest of the archive.
func (e *DenExport) Manifest() model.DenArchiveManifest { return e.m }

// WriteTo writes the archive: zstd of a tar with the manifest and the parts.
func (e *DenExport) WriteTo(w io.Writer) (int64, error) {
	bc := &byteCounter{w: w}
	zw, err := cloneEncoder(bc, zstd.SpeedDefault)
	if err != nil {
		return 0, err
	}
	err = e.writeTar(zw)
	if cerr := zw.Close(); err == nil {
		err = cerr
	}
	return bc.n, err
}

func (e *DenExport) writeTar(w io.Writer) error {
	raw, err := json.MarshalIndent(e.m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tw := tar.NewWriter(w)
	hdr := func(name string, size int64) *tar.Header {
		return &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: 0o644, ModTime: e.m.ExportedAt, Format: tar.FormatPAX}
	}
	if err := tw.WriteHeader(hdr(model.ArchiveManifestName, int64(len(raw)))); err != nil {
		return err
	}
	if _, err := tw.Write(raw); err != nil {
		return err
	}
	for _, p := range e.m.Parts {
		f, err := os.Open(filepath.Join(e.dir, p.Name))
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(hdr(p.Name, p.Bytes)); err != nil {
			f.Close()
			return err
		}
		_, err = io.Copy(tw, f)
		f.Close()
		if err != nil {
			return fmt.Errorf("send %s: %w", p.Name, err)
		}
	}
	return tw.Close()
}

// Close removes the parts.
func (e *DenExport) Close() error {
	if err := os.RemoveAll(e.dir); err != nil {
		e.r.log.Warn("remove the files of an export", "dir", e.dir, "err", err)
		return err
	}
	return nil
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// readArchiveManifest reads and checks the first entry of a den archive.
func readArchiveManifest(tr *tar.Reader) (model.DenArchiveManifest, error) {
	var m model.DenArchiveManifest
	h, err := tr.Next()
	if err != nil {
		return m, badRequest("the file is not a den archive: %v", err)
	}
	if h.Name != model.ArchiveManifestName || h.Typeflag != tar.TypeReg {
		return m, badRequest("the file is not a den archive: its first entry is %q, not %s", h.Name, model.ArchiveManifestName)
	}
	if h.Size > archiveManifestMax {
		return m, badRequest("%s of the archive is larger than %d bytes", model.ArchiveManifestName, archiveManifestMax)
	}
	raw, err := io.ReadAll(io.LimitReader(tr, archiveManifestMax))
	if err != nil {
		return m, badRequest("read %s of the archive: %v", model.ArchiveManifestName, err)
	}
	// The version first: a newer format can have other fields.
	var head struct {
		Format  string `json:"format"`
		Version int    `json:"version"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return m, badRequest("%s of the archive: %v", model.ArchiveManifestName, err)
	}
	if head.Format != model.DenArchiveFormat {
		return m, badRequest("the file is not a den archive: format %q", head.Format)
	}
	if head.Version != model.DenArchiveVersion {
		return m, badRequest("the archive has format version %d; this Knoll reads version %d. Use the Knoll version that wrote it, or a newer one",
			head.Version, model.DenArchiveVersion)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, badRequest("%s of the archive: %v", model.ArchiveManifestName, err)
	}
	return m, nil
}

// archiveSections maps the parts of an archive to clone sections and checks their order.
func archiveSections(m model.DenArchiveManifest) (keep, home bool, err error) {
	want := []string{}
	for i, p := range m.Parts {
		if !sha256Hex.MatchString(p.SHA256) || p.Bytes < 0 {
			return false, false, badRequest("part %d of the archive has no valid size and SHA-256", i+1)
		}
		want = append(want, p.Name)
	}
	switch strings.Join(want, ",") {
	case model.ArchivePartRootFS:
		keep = true
	case model.ArchivePartRootFS + "," + model.ArchivePartHome:
		keep, home = true, true
	case model.ArchivePartHome:
		home = true
	default:
		return false, false, badRequest("the archive lists the parts %q; want %s, then %s, or one of them",
			want, model.ArchivePartRootFS, model.ArchivePartHome)
	}
	if keep != (m.ImageRef != "") {
		return false, false, badRequest("image_ref of the archive must be set exactly when it has %s", model.ArchivePartRootFS)
	}
	return keep, home, nil
}

// archiveImageID is the den id in the image ref of an archive: knoll-clone/<id>:<tag>.
func archiveImageID(ref string) (string, error) {
	n, err := reference.ParseNormalizedNamed(ref)
	if err == nil {
		if id, ok := strings.CutPrefix(reference.FamiliarName(n), cloneRepository); ok && model.ValidDenID(id) {
			if err := cloneImageRef(ref, id); err == nil {
				return id, nil
			}
		}
	}
	return "", badRequest("image_ref of the archive must be a %s<id>:<tag> reference (got %q)", cloneRepository, ref)
}

// ImportDen is POST /api/v1/imports: body is a den archive. It checks the archive, creates the
// den, loads its parts and starts it. A failure, a part that differs from its SHA-256 or an
// archive of another format version leaves nothing.
func (r *Runner) ImportDen(ctx context.Context, body io.Reader, req model.ImportDenRequest) (model.Den, error) {
	if req.Name != "" && !model.ValidDenName(req.Name) {
		return model.Den{}, badRequest("name must match [a-z0-9-]{1,40} (got %q)", req.Name)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	dec, err := cloneDecoder(cancelableReader(ctx, body))
	if err != nil {
		return model.Den{}, err
	}
	defer dec.Close()
	tr := tar.NewReader(dec)
	m, err := readArchiveManifest(tr)
	if err != nil {
		return model.Den{}, err
	}
	keep, home, err := archiveSections(m)
	if err != nil {
		return model.Den{}, err
	}
	id := newID()
	cm := model.CloneManifest{
		CloneID: id, Source: "import", SourceNode: "", Managed: m.Den.Managed, Env: m.Den.Env, HomeVolume: home,
		RootFS: model.RootFSDrop, Arch: m.Den.Arch, Bytes: map[string]int64{},
		// The isolation of the archive only raises the target default to runsc (prepareIn); runc never comes from it.
		Den: model.Den{Name: cmp.Or(req.Name, m.Den.Name), Kind: m.Den.Kind, Image: m.Den.Image, Engine: req.Engine,
			Isolation: m.Den.Isolation, Resources: m.Den.Resources, Display: m.Den.Display, Labels: maps.Clone(m.Den.Labels)},
	}
	if cm.Den.Labels == nil {
		cm.Den.Labels = map[string]string{}
	}
	for k := range cm.Den.Labels {
		if strings.HasPrefix(k, "knoll.") {
			delete(cm.Den.Labels, k)
		}
	}
	if req.Name == "" {
		cm.Den.Labels[labelCloneAutoName] = "1"
	}
	// The ports arrive disabled: a user with create but no forward must not enable a port through an archive.
	for _, p := range m.Den.Ports {
		cm.Ports = append(cm.Ports, model.Port{Port: p.Port, Protocol: p.Protocol, Name: p.Name, HTTP: p.HTTP})
	}
	retag := ""
	if keep {
		cm.RootFS = model.RootFSKeep
		if _, err := archiveImageID(m.ImageRef); err != nil {
			return model.Den{}, err
		}
		_, tag, _ := strings.Cut(m.ImageRef, ":")
		cm.ImageRef, retag = m.ImageRef, cloneRepository+id+":"+tag
	}
	for _, p := range m.Parts {
		cm.Bytes[archiveSection(p.Name)] = p.Bytes
	}
	if keep {
		// A tag of the archive that exists already would move from its image to the import.
		_, be, _, err := r.engineBackend(ctx, req.Engine)
		if err == nil {
			if ok, ierr := ask(ctx, readLimit, func(ctx context.Context) (bool, error) { return be.ImageExists(ctx, m.ImageRef) }); ierr != nil {
				return model.Den{}, ierr
			} else if ok {
				return model.Den{}, conflict("the image %s of the archive exists on this runtime: an import of this archive runs, or a den uses it", m.ImageRef)
			}
		}
	}
	link, _ := LinkFromContext(ctx)
	b, in, err := r.prepareIn(ctx, link, cm, retag, false)
	if err != nil {
		return model.Den{}, err
	}
	defer r.cloneInWorks(in)() // the request is the only caller: its end ends the import
	stop := context.AfterFunc(in.ctx, cancel)
	defer stop()
	fail := func(err error) (model.Den, error) {
		r.log.Warn("import a den", "den", b.ID, "name", b.Name, "err", err)
		r.stopCloneIn(in, err)
		<-in.op.done // nothing of the import stays after its answer
		if errors.Is(err, context.Canceled) {
			err = errors.New("the import was canceled")
		}
		return model.Den{}, err
	}
	for _, p := range m.Parts {
		h, err := tr.Next()
		if err != nil {
			return fail(badRequest("the archive ends before %s: %v", p.Name, err))
		}
		if h.Name != p.Name || h.Typeflag != tar.TypeReg || h.Size != p.Bytes {
			return fail(badRequest("the archive has the entry %q (%d bytes) where its manifest lists %s (%d bytes)", h.Name, h.Size, p.Name, p.Bytes))
		}
		want := model.CloneSection{Name: p.Name, Bytes: p.Bytes, SHA256: p.SHA256}
		if _, err := r.receiveRaw(ctx, in, b.ID, archiveSection(p.Name), tr, &want); err != nil {
			return fail(err)
		}
	}
	if h, err := tr.Next(); err == nil {
		return fail(badRequest("the archive has the entry %q after its parts", h.Name))
	} else if !errors.Is(err, io.EOF) {
		return fail(badRequest("read the end of the archive: %v", err))
	}
	// The end of the zstd stream carries its checksum.
	if n, err := io.CopyN(io.Discard, dec, archiveTrailMax+1); err != nil && !errors.Is(err, io.EOF) {
		return fail(badRequest("read the end of the archive: %v", err))
	} else if n > archiveTrailMax {
		return fail(badRequest("the archive has more than %d bytes after its tar", archiveTrailMax))
	}
	rec, err := r.finishIn(ctx, in, b.ID)
	if err != nil {
		return fail(err)
	}
	e := in.caller.Event(b.ID, model.ActivityGroupLifecycle, "den.import")
	e.Target = m.Den.Name
	e.Text = "Created from an archive of " + m.Den.Name
	e.Details = map[string]any{"from_name": m.Den.Name, "exported_at": m.ExportedAt.Format(time.RFC3339), "exported_by": m.ExportedBy,
		"root_fs": cm.RootFS}
	r.LogEvent(e, nil)
	r.log.Info("den imported", "den", b.ID, "name", rec.Name, "from_name", m.Den.Name, "root_fs", cm.RootFS)
	return rec.Den, nil
}

// archiveSection is the clone section of an archive part.
func archiveSection(part string) string {
	if part == model.ArchivePartRootFS {
		return model.CloneSectionRootFS
	}
	return model.CloneSectionHome
}
