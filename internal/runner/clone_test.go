package runner

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// shellTree is the shell image of the clone tests: /etc/legal and a .bashrc in the home.
func shellTree() fakeTree {
	return fakeTree{
		"etc":                {Dir: true, Mode: 0o755},
		"etc/legal":          {Data: "legal", Mode: 0o644},
		"home/knoll":         {Dir: true, Mode: 0o755, UID: 1000, GID: 1000},
		"home/knoll/.bashrc": {Data: "rc", Mode: 0o644, UID: 1000, GID: 1000},
	}
}

func cloneFake() *fakeBackend {
	f := seedImages(newFake())
	f.setImage(images.Tag(string(model.KindShell)), shellTree())
	return f
}

// cloneSourceDen creates a running shell den with the markers of the
// real runs: a home file of uid 4242 with a hard link, no .bashrc, a root
// file system file, no /etc/legal.
func cloneSourceDen(t *testing.T, r *Runner, f *fakeBackend, name string) store.Record {
	t.Helper()
	ctx := context.Background()
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	rec, err := r.store.Get(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	cid := rec.ContainerID
	f.putFile(cid, "/home/knoll/m-home", fakeEntry{Data: "h", Mode: 0o644, UID: 4242, GID: 4242})
	f.putFile(cid, "/home/knoll/m-link", fakeEntry{Data: "h", Mode: 0o644, UID: 4242, GID: 4242, Link: "m-home"})
	f.removeFile(cid, "/home/knoll/.bashrc")
	f.putFile(cid, "/opt/m/m-root", fakeEntry{Data: "r", Mode: 0o644})
	f.removeFile(cid, "/etc/legal")
	return rec
}

// checkKeepMarkers checks the markers of a RootFSKeep copy in container cid.
func checkKeepMarkers(t *testing.T, f *fakeBackend, cid string) {
	t.Helper()
	if e, ok := f.file(cid, "/home/knoll/m-home"); !ok || e.Data != "h" || e.UID != 4242 || e.GID != 4242 {
		t.Errorf("m-home: %+v %v", e, ok)
	}
	if e, ok := f.file(cid, "/home/knoll/m-link"); !ok || e.Link != "m-home" {
		t.Errorf("m-link is not a hard link of m-home: %+v %v", e, ok)
	}
	if _, ok := f.file(cid, "/home/knoll/.bashrc"); ok {
		t.Error("the deleted .bashrc came back")
	}
	if e, ok := f.file(cid, "/opt/m/m-root"); !ok || e.Data != "r" {
		t.Errorf("/opt/m/m-root: %+v %v", e, ok)
	}
	if _, ok := f.file(cid, "/etc/legal"); ok {
		t.Error("the deleted /etc/legal came back")
	}
}

func cloneImages(f *fakeBackend) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for ref, ok := range f.images {
		if ok && strings.HasPrefix(ref, cloneRepository) {
			out = append(out, ref)
		}
	}
	return out
}

func startedAt(f *fakeBackend, cid string) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conts[cid].StartedAt
}

func journalEmpty(t *testing.T, r *Runner) {
	t.Helper()
	rows, err := r.store.Clones(context.Background())
	if err != nil || len(rows) != 0 {
		t.Fatalf("clone journal: %+v %v", rows, err)
	}
}

func runClone(t *testing.T, r *Runner, id string, req model.CloneRequest) (model.CloneResponse, model.Job) {
	t.Helper()
	res, err := r.Clone(context.Background(), id, req)
	if err != nil {
		t.Fatal(err)
	}
	return res, waitJob(t, r, res.Job.ID)
}

func TestCloneSameEngineKeepsRootFS(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	if _, err := r.SetPort(ctx, src.ID, 8080, model.PortProtocolTCP, model.PortRequest{}, "u1"); err != nil {
		t.Fatal(err)
	}
	before := startedAt(f, src.ContainerID)

	res, j := runClone(t, r, src.ID, model.CloneRequest{})
	if j.State != model.JobDone || j.Kind != model.JobDenClone || j.DenID != src.ID || j.Target != res.Clone.ID {
		t.Fatalf("job %+v", j)
	}
	if res.Clone.ID == src.ID || res.Clone.Name != "dev-copy" || res.Clone.Clone == nil || res.Clone.Clone.Role != model.CloneRoleTarget {
		t.Fatalf("clone %+v", res.Clone)
	}
	clone, err := r.store.Get(ctx, res.Clone.ID)
	if err != nil {
		t.Fatal(err)
	}
	if clone.State != model.StateRunning || clone.Engine != src.Engine || !strings.HasPrefix(clone.ContainerImage, cloneRepository+clone.ID+":") ||
		clone.Image != src.Image || clone.VNCPassword != src.VNCPassword && clone.Kind == model.KindDesktop {
		t.Fatalf("clone record %+v", clone)
	}
	if clone.ContainerID == src.ContainerID {
		t.Fatal("the clone shares the source container")
	}
	checkKeepMarkers(t, f, clone.ContainerID)
	f.mu.Lock()
	spec := f.conts[clone.ContainerID].spec
	commits := append([]fakeCommit(nil), f.commits...)
	f.mu.Unlock()
	if spec.Image != clone.ContainerImage || len(spec.Volumes) != 1 || spec.Volumes[0].Name != homeVolume(clone.ID) || !spec.Volumes[0].NoCopy {
		t.Fatalf("clone container spec: image %s volumes %+v", spec.Image, spec.Volumes)
	}
	if len(commits) != 1 || commits[0].Pause || commits[0].Running {
		t.Fatalf("a stop copy commits the stopped source without a pause: %+v", commits)
	}

	// The source: same id, name, files, ports; it ran again after the stop.
	after, _ := r.store.Get(ctx, src.ID)
	if after.Name != "dev" || after.ContainerID != src.ContainerID || after.State != model.StateRunning {
		t.Fatalf("source %+v", after)
	}
	if !startedAt(f, src.ContainerID).After(before) {
		t.Fatal("a stop copy of a running source starts it again")
	}
	checkKeepMarkers(t, f, src.ContainerID)
	if ps, _ := r.Ports(ctx, clone.ID); len(ps) != 1 || ps[0].Port != 8080 || ps[0].CreatedBy != "local" {
		t.Fatalf("clone ports %+v", ps)
	}
	if ps, _ := r.Ports(ctx, src.ID); len(ps) != 1 || ps[0].CreatedBy != "u1" {
		t.Fatalf("source ports %+v", ps)
	}
	if b, _ := r.Get(ctx, clone.ID); b.Clone != nil {
		t.Fatalf("a finished clone has no clone role: %+v", b.Clone)
	}
	journalEmpty(t, r)
	r.act.Flush()

	// A second clone takes the next name; the first commit stays with its clone.
	res2, j2 := runClone(t, r, src.ID, model.CloneRequest{RootFS: model.RootFSDrop})
	if j2.State != model.JobDone || res2.Clone.Name != "dev-copy-2" {
		t.Fatalf("second clone %+v %+v", res2.Clone, j2)
	}
	drop, _ := r.store.Get(ctx, res2.Clone.ID)
	if drop.ContainerImage != "" {
		t.Fatalf("a drop clone runs the base image: %q", drop.ContainerImage)
	}
	if _, ok := f.file(drop.ContainerID, "/etc/legal"); !ok {
		t.Error("a drop clone has the files of the image")
	}
	if _, ok := f.file(drop.ContainerID, "/opt/m/m-root"); ok {
		t.Error("a drop clone has no files of the source root file system")
	}
	if e, ok := f.file(drop.ContainerID, "/home/knoll/m-home"); !ok || e.UID != 4242 {
		t.Errorf("drop clone home: %+v %v", e, ok)
	}
	if imgs := cloneImages(f); len(imgs) != 1 || imgs[0] != clone.ContainerImage {
		t.Fatalf("clone images %v", imgs)
	}
}

func TestCloneOtherEngine(t *testing.T) {
	dockerBE, builtinBE := cloneFake(), cloneFake()
	r := newEngineTestRunner(t, tempHome(t), fakeDeps(dockerBE, builtinBE, &fakeEngine{status: model.EngineRunning}), Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, dockerBE, "dev")
	if src.Engine != model.EngineDocker {
		t.Fatalf("source engine %s", src.Engine)
	}
	res, j := runClone(t, r, src.ID, model.CloneRequest{Engine: model.EngineBuiltin, Isolation: model.RuntimeRunc})
	if j.State != model.JobDone || j.Engine != model.EngineBuiltin || !strings.HasSuffix(j.Title, "on "+engineName(model.EngineBuiltin)) {
		t.Fatalf("job %+v", j)
	}
	clone, _ := r.store.Get(ctx, res.Clone.ID)
	if clone.Engine != model.EngineBuiltin || clone.Isolation != model.RuntimeRunc || clone.State != model.StateRunning {
		t.Fatalf("clone %+v", clone)
	}
	builtinBE.mu.Lock()
	_, onB := builtinBE.conts[clone.ContainerID]
	loads := builtinBE.loads
	builtinBE.mu.Unlock()
	if !onB || loads != 1 {
		t.Fatalf("the clone runs on the builtin engine from a loaded image: container %v loads %d", onB, loads)
	}
	checkKeepMarkers(t, builtinBE, clone.ContainerID)
	if imgs := cloneImages(dockerBE); len(imgs) != 0 {
		t.Fatalf("commit images left on the source engine: %v", imgs)
	}
	if imgs := cloneImages(builtinBE); len(imgs) != 1 || imgs[0] != clone.ContainerImage {
		t.Fatalf("clone images on the target engine: %v", imgs)
	}
	dockerBE.mu.Lock()
	var left []string
	for id, c := range dockerBE.conts {
		if id != src.ContainerID {
			left = append(left, c.Name)
		}
	}
	for v := range dockerBE.volumes {
		if v != homeVolume(src.ID) {
			left = append(left, v)
		}
	}
	dockerBE.mu.Unlock()
	if len(left) != 0 {
		t.Fatalf("leftovers on the source engine: %v", left)
	}
	checkKeepMarkers(t, dockerBE, src.ContainerID)
	journalEmpty(t, r)
}

func TestCloneLiveDoesNotStop(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	src := cloneSourceDen(t, r, f, "dev")
	before := startedAt(f, src.ContainerID)
	res, j := runClone(t, r, src.ID, model.CloneRequest{Live: true})
	if j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	if !startedAt(f, src.ContainerID).Equal(before) {
		t.Fatal("a live copy stopped the source")
	}
	f.mu.Lock()
	commits := append([]fakeCommit(nil), f.commits...)
	f.mu.Unlock()
	if len(commits) != 1 || !commits[0].Pause || !commits[0].Running {
		t.Fatalf("a live copy commits the running source with a pause: %+v", commits)
	}
	clone, _ := r.store.Get(context.Background(), res.Clone.ID)
	checkKeepMarkers(t, f, clone.ContainerID)
}

func TestCloneStopCopyRestartsSource(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	f.mu.Lock()
	f.cloneErr = map[string]error{"copy-to": errors.New("disk full")}
	f.mu.Unlock()
	before := startedAt(f, src.ContainerID)
	res, j := runClone(t, r, src.ID, model.CloneRequest{})
	if j.State != model.JobFailed || !strings.Contains(j.Error, "disk full") {
		t.Fatalf("job %+v", j)
	}
	after, _ := r.store.Get(ctx, src.ID)
	if after.State != model.StateRunning || !startedAt(f, src.ContainerID).After(before) {
		t.Fatalf("the source runs again after a failed stop copy: %+v", after)
	}
	if _, err := r.store.Get(ctx, res.Clone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a failed clone is removed: %v", err)
	}
	f.mu.Lock()
	nConts, nVols := len(f.conts), len(f.volumes)
	f.mu.Unlock()
	if nConts != 1 || nVols != 1 || len(cloneImages(f)) != 0 {
		t.Fatalf("leftovers: %d containers, %d volumes, images %v", nConts, nVols, cloneImages(f))
	}
	journalEmpty(t, r)
}

func TestCloneName(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	long := strings.Repeat("a", 38) + "-b"
	for _, tc := range []struct{ base, want string }{
		{"dev", "dev-copy"},
		{long, strings.Repeat("a", 35)},
	} {
		got, err := r.cloneName(ctx, tc.base)
		if err != nil || !strings.HasPrefix(got, tc.want) || len(got) > cloneNameMax || !model.ValidDenName(got) {
			t.Errorf("cloneName(%q) = %q %v", tc.base, got, err)
		}
	}
	if got, _ := r.cloneName(ctx, strings.Repeat("x", 35)+"-y"); got != strings.Repeat("x", 35)+"-copy" {
		t.Errorf("the cut drops a trailing hyphen: %q", got)
	}
	src := cloneSourceDen(t, r, f, "dev")
	if _, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev-copy"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.cloneName(ctx, "dev"); got != "dev-copy-2" {
		t.Errorf("next free name: %q", got)
	}
	if _, err := r.Clone(ctx, src.ID, model.CloneRequest{Name: "dev-copy"}); ErrorDetail(err).Detail != model.CloneProblemNameTaken {
		t.Fatalf("explicit name taken: %v", err)
	}
	if _, err := r.Clone(ctx, src.ID, model.CloneRequest{Name: "Bad Name"}); Code(err) != model.ErrBadRequest {
		t.Fatalf("invalid name: %v", err)
	}
}

func TestCloneHasNoSecrets(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	if _, err := r.Stop(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	rec, _ := r.store.Get(ctx, src.ID)
	rec.Secrets = []model.SecretRef{{Secret: "api", Env: "API"}}
	rec.SecretsGrant, rec.SecretsBy = "g1", "u1"
	if err := r.store.Update(ctx, rec); err != nil {
		t.Fatal(err)
	}
	res, j := runClone(t, r, src.ID, model.CloneRequest{})
	if j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	clone, _ := r.store.Get(ctx, res.Clone.ID)
	if len(clone.Secrets) != 0 || clone.SecretsGrant != "" || clone.SecretsBy != "" {
		t.Fatalf("the clone got secrets: %+v %q %q", clone.Secrets, clone.SecretsGrant, clone.SecretsBy)
	}
	if after, _ := r.store.Get(ctx, src.ID); len(after.Secrets) != 1 || after.State != model.StateStopped {
		t.Fatalf("a stopped source stays stopped with its secrets: %+v", after)
	}
}

func TestCloneCopiesPorts(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := WithLink(context.Background(), "l1")
	b, err := r.Create(ctx, model.CreateDenRequest{Kind: model.KindShell, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, r, b.ID, model.StateRunning)
	on, off, name := true, false, "web"
	if _, err := r.SetPort(ctx, b.ID, 8080, model.PortProtocolTCP, model.PortRequest{Name: &name, HTTP: &on}, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetPort(ctx, b.ID, 53, model.PortProtocolUDP, model.PortRequest{Enabled: &off}, "u1"); err != nil {
		t.Fatal(err)
	}
	res, j := runClone(t, r, b.ID, model.CloneRequest{})
	if j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	ps, err := r.Ports(ctx, res.Clone.ID)
	if err != nil || len(ps) != 2 || ps[0].Port != 8080 || !ps[0].HTTP || ps[0].Name != "web" || !ps[0].Enabled ||
		ps[1].Port != 53 || ps[1].Protocol != model.PortProtocolUDP || ps[1].Enabled {
		t.Fatalf("clone ports %+v %v", ps, err)
	}
	clone, _ := r.store.Get(ctx, res.Clone.ID)
	if clone.LinkID != "l1" || clone.Labels[backend.LabelLink] != "l1" {
		t.Fatalf("a clone of a linked den is on the same link: %q %v", clone.LinkID, clone.Labels)
	}
}

func TestCloneDropNeedsImage(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	f.mu.Lock()
	delete(f.images, images.Tag(string(model.KindShell)))
	f.mu.Unlock()
	_, err := r.Clone(ctx, src.ID, model.CloneRequest{RootFS: model.RootFSDrop})
	if d := ErrorDetail(err); d.Detail != model.CloneProblemImageMissing || d.Kind != model.KindShell || d.Engine != model.EngineDocker {
		t.Fatalf("drop without the image: %+v", d)
	}
	plan, err := r.CheckClone(ctx, model.CloneCheckRequest{Source: mustCloneSource(t, r, src.ID), Request: model.CloneRequest{RootFS: model.RootFSDrop}})
	if err != nil || len(plan.Blockers) != 1 || plan.Blockers[0].Code != model.CloneProblemImageMissing {
		t.Fatalf("plan %+v %v", plan, err)
	}
	// keep needs no base image: the commit carries it.
	if _, j := runClone(t, r, src.ID, model.CloneRequest{}); j.State != model.JobDone {
		t.Fatalf("keep clone %+v", j)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustCloneSource(t *testing.T, r *Runner, id string) model.CloneSource {
	t.Helper()
	s, err := r.CloneSource(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestClonePlan(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	f.mu.Lock()
	f.disk = backend.DiskUsage{ContainerRW: map[string]int64{src.ContainerID: 300 << 20}, VolumeSize: map[string]int64{homeVolume(src.ID): 200 << 20}}
	f.imageArch[images.Tag(string(model.KindShell))] = "arm64"
	f.mu.Unlock()
	s := mustCloneSource(t, r, src.ID)
	if !s.HomeVolume || s.RootFSBytes != 300<<20 || s.HomeBytes != 200<<20 || s.Arch != "arm64" || s.ImageBytes != fakeImageSize {
		t.Fatalf("source %+v", s)
	}
	p, err := r.CheckClone(ctx, model.CloneCheckRequest{Source: s, Request: model.CloneRequest{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blockers) != 1 || p.Blockers[0].Code != model.CloneProblemArchMismatch {
		t.Fatalf("the engine runs amd64, the image is arm64: %+v", p.Blockers)
	}
	p, _ = r.CheckClone(ctx, model.CloneCheckRequest{Source: s, Request: model.CloneRequest{RootFS: model.RootFSDrop}})
	if len(p.Blockers) != 0 || p.Name != "dev-copy" || p.Engine != model.EngineDocker || p.TransferBytes != 200<<20 {
		t.Fatalf("drop plan %+v", p)
	}
	// Stop copy: 10 s + home / 150 MB/s + 10 s boot of a shell.
	p, _ = r.CheckClone(ctx, model.CloneCheckRequest{Source: s, Request: model.CloneRequest{RootFS: model.RootFSDrop}})
	if p.DowntimeSec != 10+1+10 || !strings.Contains(strings.Join(p.Steps, ","), "stop,home,start-source,create,cleanup") {
		t.Fatalf("downtime %d steps %v", p.DowntimeSec, p.Steps)
	}
	p, _ = r.CheckClone(ctx, model.CloneCheckRequest{Source: s, Request: model.CloneRequest{RootFS: model.RootFSDrop, Live: true}})
	if p.DowntimeSec != 0 || p.Warnings[0].Code != model.CloneWarnLive {
		t.Fatalf("live plan %+v", p)
	}
	other := s
	other.Den.ID = "0123456789ab"
	// Another node: the target creates and starts the clone inside finish, so the plan has no create step.
	p, _ = r.CheckClone(ctx, model.CloneCheckRequest{Source: other, Request: model.CloneRequest{RootFS: model.RootFSDrop}})
	if got := strings.Join(p.Steps, ","); got != "stop,home,start-source,prepare,send-home,finish,cleanup" {
		t.Fatalf("steps of a clone from another node: %s", got)
	}
	other.LinkScoped = false
	p, _ = r.CheckClone(ctx, model.CloneCheckRequest{Source: other, Request: model.CloneRequest{RootFS: model.RootFSDrop}})
	if len(p.Blockers) != 1 || p.Blockers[0].Code != model.CloneProblemNeedsRelay {
		t.Fatalf("a local den of another node: %+v", p.Blockers)
	}
}

func TestCloneRecoveryStartsSource(t *testing.T) {
	f := cloneFake()
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	before := startedAt(f, src.ContainerID)
	// A clone stopped the source, committed it and made a partial clone; then Knoll died.
	if _, err := r.Stop(ctx, src.ID); err != nil {
		t.Fatal(err)
	}
	ref := cloneRepository + "aaaaaaaaaaaa:000000000000"
	if _, err := f.Commit(ctx, src.ContainerID, ref, nil, false); err != nil {
		t.Fatal(err)
	}
	partial := store.Record{Den: model.Den{ID: "aaaaaaaaaaaa", Name: "dev-copy", Kind: model.KindShell, Engine: model.EngineDocker,
		Isolation: model.RuntimeRunc, Image: src.Image, State: model.StateCreating, CreatedAt: time.Now()}, Managed: true, ContainerImage: ref}
	d := cloneData{Name: "dev-copy", SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, Mode: "stop", RootFS: model.RootFSKeep,
		HomeVolume: true, SourceRunning: true, SourceStopped: true, CommitRef: ref}
	d.phase = phaseSnapshotted
	raw := mustJSON(t, d)
	if err := r.store.InsertClone(ctx, partial, nil, store.Clone{ID: partial.ID, SourceID: src.ID, Direction: store.CloneLocal, Phase: phaseSnapshotted, Data: raw}); err != nil {
		t.Fatal(err)
	}
	if err := r.createCloneContainer(ctx, f, &partial, true); err != nil {
		t.Fatal(err)
	}
	r.Close()

	r2 := newTestRunner(t, home, f, Config{})
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, _ := r2.store.Clones(ctx)
		if len(rows) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the journal row stays: %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if b := waitState(t, r2, src.ID, model.StateRunning); !startedAt(f, src.ContainerID).After(before) {
		t.Fatalf("the recovery starts the source that the clone stopped: %+v", b)
	}
	if _, err := r2.store.Get(ctx, partial.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the partial clone stays: %v", err)
	}
	f.mu.Lock()
	nConts := len(f.conts)
	_, vol := f.volumes[homeVolume(partial.ID)]
	f.mu.Unlock()
	if nConts != 1 || vol || len(cloneImages(f)) != 0 {
		t.Fatalf("leftovers: %d containers, volume %v, images %v", nConts, vol, cloneImages(f))
	}
}

func TestCloneRecoveryRemovesPartial(t *testing.T) {
	f := cloneFake()
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	before := startedAt(f, src.ContainerID)
	// The source already runs again (phase copied); a stopped source must not be started.
	partial := store.Record{Den: model.Den{ID: "bbbbbbbbbbbb", Name: "dev-copy", Kind: model.KindShell, Engine: model.EngineDocker,
		Isolation: model.RuntimeRunc, Image: src.Image, State: model.StateCreating, CreatedAt: time.Now()}, Managed: true}
	d := cloneData{SourceEngine: model.EngineDocker, TargetEngine: model.EngineDocker, Mode: "stop", RootFS: model.RootFSDrop, HomeVolume: true}
	if err := r.store.InsertClone(ctx, partial, nil, store.Clone{ID: partial.ID, SourceID: src.ID, Direction: store.CloneLocal, Phase: phaseCopied, Data: mustJSON(t, d)}); err != nil {
		t.Fatal(err)
	}
	if err := r.createCloneContainer(ctx, f, &partial, true); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r2 := newTestRunner(t, home, f, Config{})
	// The journal row goes last in recoverClone: wait for it, not for the record.
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, _ := r2.store.Clones(ctx)
		if len(rows) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the journal row stays: %+v", rows)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := r2.store.Get(ctx, partial.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the partial clone stays: %v", err)
	}
	if !startedAt(f, src.ContainerID).Equal(before) {
		t.Fatal("the recovery restarted a source it did not stop")
	}
}

func TestCloneSnapshotBlocksLifecycle(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	block := make(chan struct{})
	f.mu.Lock()
	f.startBlock = block // the source waits at its start again, inside the snapshot
	f.mu.Unlock()
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := r.Get(ctx, src.ID)
		if b.Clone != nil && b.Clone.Role == model.CloneRoleSource {
			if b.Clone.JobID != res.Job.ID || b.Clone.Peer != res.Clone.ID {
				t.Fatalf("source clone role %+v", b.Clone)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the source never shows as being copied")
		}
		time.Sleep(5 * time.Millisecond)
	}
	busy := func(name string, err error) {
		t.Helper()
		if Code(err) != model.ErrConflict || !strings.Contains(err.Error(), "being copied for a clone (job "+res.Job.ID+")") {
			t.Errorf("%s during the snapshot: %v", name, err)
		}
	}
	_, err = r.Start(ctx, src.ID)
	busy("start", err)
	_, err = r.Stop(ctx, src.ID)
	busy("stop", err)
	busy("delete", r.Delete(ctx, src.ID))
	_, err = r.SetPort(ctx, src.ID, 9000, model.PortProtocolTCP, model.PortRequest{}, "u")
	busy("set port", err)
	_, err = r.Clone(ctx, src.ID, model.CloneRequest{})
	busy("second clone", err)
	_, err = r.Exec(ctx, src.ID, model.ExecRequest{Cmd: []string{"true"}})
	busy("exec in a stop copy", err)
	if _, err := r.Ports(ctx, src.ID); err != nil {
		t.Errorf("reads work during the snapshot: %v", err)
	}
	close(block)
	if j := waitJob(t, r, res.Job.ID); j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	if _, err := r.Stop(ctx, src.ID); err != nil {
		t.Fatalf("stop after the snapshot: %v", err)
	}
}

func TestCloneDeleteCancelsJob(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	before := startedAt(f, src.ContainerID)
	f.mu.Lock()
	f.startBlock = make(chan struct{}) // the clone waits at its start
	f.mu.Unlock()
	res, err := r.Clone(ctx, src.ID, model.CloneRequest{Live: true})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.mu.Lock()
		n := len(f.conts)
		f.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the clone container is never created")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := r.Delete(ctx, res.Clone.ID); err != nil {
		t.Fatal(err)
	}
	if j := waitJob(t, r, res.Job.ID); j.State != model.JobCanceled {
		t.Fatalf("job after the delete of the clone: %+v", j)
	}
	if _, err := r.store.Get(ctx, res.Clone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("clone after delete: %v", err)
	}
	journalEmpty(t, r)
	f.mu.Lock()
	nConts := len(f.conts)
	f.mu.Unlock()
	if nConts != 1 || len(cloneImages(f)) != 0 || !startedAt(f, src.ContainerID).Equal(before) {
		t.Fatalf("leftovers: %d containers, images %v", nConts, cloneImages(f))
	}
}

func TestDeleteRemovesContainerImage(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	src := cloneSourceDen(t, r, f, "dev")
	res, _ := runClone(t, r, src.ID, model.CloneRequest{})
	if len(cloneImages(f)) != 1 {
		t.Fatalf("images %v", cloneImages(f))
	}
	if err := r.Delete(context.Background(), res.Clone.ID); err != nil {
		t.Fatal(err)
	}
	if imgs := cloneImages(f); len(imgs) != 0 {
		t.Fatalf("the delete of a clone leaves its commit image: %v", imgs)
	}
}

func TestAdoptClonedIsManaged(t *testing.T) {
	f := cloneFake()
	ref := cloneRepository + "cccccccccccc:000000000000"
	f.setImage(ref, shellTree())
	home := tempHome(t)
	r := newTestRunner(t, home, f, Config{})
	f.mu.Lock()
	f.conts["c-adopt"] = &fakeContainer{Container: backend.Container{ID: "c-adopt", Image: ref, Running: true, Status: "running", CreatedAt: time.Now(),
		Labels: map[string]string{backend.LabelManaged: "true", backend.LabelNode: r.NodeID(), backend.LabelDen: "cccccccccccc",
			backend.LabelKind: string(model.KindShell), backend.LabelName: "adopted", labelImage: string(model.KindShell)}}}
	f.mu.Unlock()
	r.Close()
	r2 := newTestRunner(t, home, f, Config{})
	if _, err := r2.Info(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec, err := r2.store.Get(context.Background(), "cccccccccccc")
	if err != nil || !rec.Managed {
		t.Fatalf("an adopted clone of a knoll image is managed: %+v %v", rec, err)
	}
}

// relayStub carries a clone from runner a to runner b as the relay does.
type relayStub struct {
	b    *Runner
	link string
	// tamper changes the decoded bytes of a section on the way.
	tamper func(section string, raw []byte) []byte
	sent   map[string]int64 // wire bytes per section
}

func (s *relayStub) ctx(ctx context.Context, id string) context.Context {
	return WithCloneGrant(WithLink(ctx, s.link), id)
}

func (s *relayStub) Prepare(ctx context.Context, _, id string, m model.CloneManifest) (model.Den, error) {
	m.Source, m.SourceNode = cmp.Or(m.Source, "0123456789ab"), cmp.Or(m.SourceNode, "node-a") // the relay sets them
	return s.b.PrepareCloneIn(s.ctx(ctx, id), m)
}

func (s *relayStub) Send(ctx context.Context, _, id, section string, body io.Reader) (model.CloneSection, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return model.CloneSection{}, err
	}
	s.sent[section] = int64(len(raw))
	if s.tamper != nil {
		dec, _ := cloneDecoder(bytes.NewReader(raw))
		plain, _ := io.ReadAll(dec)
		dec.Close()
		var buf bytes.Buffer
		enc, _ := cloneEncoder(&buf, zstd.SpeedBetterCompression)
		enc.Write(s.tamper(section, plain))
		enc.Close()
		raw = buf.Bytes()
	}
	return s.b.ReceiveCloneSection(s.ctx(ctx, id), id, section, bytes.NewReader(raw))
}

func (s *relayStub) Finish(ctx context.Context, _, id string, f model.CloneFinish) (model.Den, error) {
	return s.b.FinishCloneIn(s.ctx(ctx, id), id, f)
}

func (s *relayStub) State(ctx context.Context, _, id string) (model.CloneState, error) {
	return s.b.CloneStateIn(s.ctx(ctx, id), id)
}

func (s *relayStub) Abort(ctx context.Context, _, id string) error {
	return s.b.AbortCloneIn(s.ctx(ctx, id), id)
}

// cloneNodes is a source node a and a target node b, both linked as "l1".
func cloneNodes(t *testing.T) (a, b *Runner, fa, fb *fakeBackend, relay *relayStub) {
	fa, fb = cloneFake(), cloneFake()
	b = newTestRunner(t, tempHome(t), fb, Config{})
	relay = &relayStub{b: b, link: "l1", sent: map[string]int64{}}
	a = newTestRunner(t, tempHome(t), fa, Config{Clones: relay})
	return a, b, fa, fb, relay
}

func TestCloneBetweenNodes(t *testing.T) {
	a, b, fa, fb, relay := cloneNodes(t)
	ctx := WithLink(context.Background(), "l1")
	src := cloneSourceDen(t, a, fa, "dev")
	srcRec, _ := a.store.Get(ctx, src.ID)
	srcRec.LinkID = "l1"
	_ = a.store.Update(ctx, srcRec)
	before := startedAt(fa, src.ContainerID)

	if _, err := a.Clone(ctx, src.ID, model.CloneRequest{Node: "node-b"}); Code(err) != model.ErrForbidden {
		t.Fatalf("another node without a relay grant: %v", err)
	}
	if _, err := a.Clone(context.Background(), src.ID, model.CloneRequest{Node: "node-b"}); ErrorDetail(err).Detail != model.DetailNeedsRelay {
		t.Fatalf("another node without a link: %v", err)
	}
	cid := "dddddddddddd"
	res, err := a.Clone(WithCloneGrant(ctx, cid), src.ID, model.CloneRequest{Node: "node-b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Clone.ID != cid || res.Clone.Name != "dev-copy" {
		t.Fatalf("clone %+v", res.Clone)
	}
	if j := waitJob(t, a, res.Job.ID); j.State != model.JobDone {
		t.Fatalf("job %+v", j)
	}
	clone, err := b.store.Get(ctx, cid)
	if err != nil || clone.State != model.StateRunning || clone.LinkID != "l1" || clone.Name != "dev-copy" ||
		clone.ContainerImage == "" || clone.Image != src.Image {
		t.Fatalf("clone on node b: %+v %v", clone, err)
	}
	if clone.Labels[labelCloneFromName] != "" || clone.Labels[labelCloneAutoName] != "" {
		t.Fatalf("manifest labels stay on the clone: %v", clone.Labels)
	}
	checkKeepMarkers(t, fb, clone.ContainerID)
	if relay.sent[model.CloneSectionRootFS] == 0 || relay.sent[model.CloneSectionHome] == 0 {
		t.Fatalf("sections sent: %v", relay.sent)
	}
	// Node a: the source ran again; no commit image, staging container or volume is left.
	if after, _ := a.store.Get(ctx, src.ID); after.State != model.StateRunning || !startedAt(fa, src.ContainerID).After(before) {
		t.Fatalf("source %+v", after)
	}
	fa.mu.Lock()
	nConts, nVols := len(fa.conts), len(fa.volumes)
	fa.mu.Unlock()
	if nConts != 1 || nVols != 1 || len(cloneImages(fa)) != 0 {
		t.Fatalf("leftovers on node a: %d containers, %d volumes, images %v", nConts, nVols, cloneImages(fa))
	}
	if _, err := a.store.Get(ctx, cid); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("node a has no record of a clone on node b")
	}
	journalEmpty(t, a)
	journalEmpty(t, b)
	if st, err := b.CloneStateIn(relay.ctx(ctx, cid), cid); err != nil || st.State != model.CloneStateFinished {
		t.Fatalf("state after finish: %+v %v", st, err)
	}
}

func TestCloneInChecksumMismatch(t *testing.T) {
	a, b, fa, fb, relay := cloneNodes(t)
	ctx := WithLink(context.Background(), "l1")
	src := cloneSourceDen(t, a, fa, "dev")
	srcRec, _ := a.store.Get(ctx, src.ID)
	srcRec.LinkID = "l1"
	_ = a.store.Update(ctx, srcRec)
	relay.tamper = func(section string, raw []byte) []byte {
		if section != model.CloneSectionHome {
			return raw
		}
		return rewriteTar(t, raw, "knoll/m-home", "x") // one byte of a file changes on the way
	}
	cid := "eeeeeeeeeeee"
	res, err := a.Clone(WithCloneGrant(ctx, cid), src.ID, model.CloneRequest{Node: "node-b"})
	if err != nil {
		t.Fatal(err)
	}
	j := waitJob(t, a, res.Job.ID)
	if j.State != model.JobFailed || !strings.Contains(j.Error, "differs") {
		t.Fatalf("job %+v", j)
	}
	if _, err := b.store.Get(ctx, cid); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a clone with a damaged section is removed: %v", err)
	}
	fb.mu.Lock()
	nConts, nVols := len(fb.conts), len(fb.volumes)
	fb.mu.Unlock()
	if nConts != 0 || nVols != 0 || len(cloneImages(fb)) != 0 {
		t.Fatalf("leftovers on node b: %d containers, %d volumes, images %v", nConts, nVols, cloneImages(fb))
	}
	journalEmpty(t, a)
	journalEmpty(t, b)
	waitState(t, a, src.ID, model.StateRunning)
}

func TestCloneInFinishComparesSections(t *testing.T) {
	_, b, _, fb, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "ffffffffffff"
	m := model.CloneManifest{CloneID: cid, Source: "0123456789ab", SourceNode: "node-a", RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "dev-copy", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}, Managed: true}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	tarball := homeTar(t)
	got, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, tarball))
	if err != nil {
		t.Fatal(err)
	}
	want := newHashCounter()
	want.Write(tarball)
	if got != want.section(model.CloneSectionHome) {
		t.Fatalf("section answer %+v, want %+v", got, want.section(model.CloneSectionHome))
	}
	bad := got
	bad.SHA256 = strings.Repeat("0", 64)
	_, err = relay.Finish(ctx, "l1", cid, model.CloneFinish{Sections: []model.CloneSection{bad}})
	if Code(err) != model.ErrConflict || ErrorDetail(err).Detail != model.DetailChecksum {
		t.Fatalf("finish with another checksum: %v", err)
	}
	if _, err := b.store.Get(ctx, cid); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("a checksum mismatch leaves the clone")
	}
	fb.mu.Lock()
	n := len(fb.conts) + len(fb.volumes)
	fb.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d containers and volumes left", n)
	}
	if _, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, tarball)); Code(err) != model.ErrForbidden {
		t.Fatalf("a section after the end: %v", err)
	}
}

func TestCloneInNeedsGrant(t *testing.T) {
	_, b, _, _, relay := cloneNodes(t)
	cid := "aaaaaaaaaaab"
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	for name, ctx := range map[string]context.Context{
		"local":          context.Background(),
		"link, no grant": WithLink(context.Background(), "l1"),
		"other grant":    WithCloneGrant(WithLink(context.Background(), "l1"), "aaaaaaaaaaac"),
	} {
		if _, err := b.PrepareCloneIn(ctx, m); Code(err) != model.ErrForbidden {
			t.Errorf("%s: prepare %v", name, err)
		}
	}
	if _, err := relay.Prepare(context.Background(), "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReceiveCloneSection(WithLink(context.Background(), "l1"), cid, model.CloneSectionHome, strings.NewReader("")); Code(err) != model.ErrForbidden {
		t.Errorf("section without the grant: %v", err)
	}
	if _, err := b.FinishCloneIn(WithCloneGrant(WithLink(context.Background(), "l1"), "aaaaaaaaaaac"), cid, model.CloneFinish{}); Code(err) != model.ErrForbidden {
		t.Errorf("finish with another grant: %v", err)
	}
	if _, err := relay.Send(context.Background(), "l1", "aaaaaaaaaaac", model.CloneSectionHome, strings.NewReader("")); Code(err) != model.ErrForbidden {
		t.Errorf("section of an unknown clone: %v", err)
	}
	if _, err := relay.Send(context.Background(), "l1", cid, model.CloneSectionRootFS, strings.NewReader("")); Code(err) != model.ErrConflict {
		t.Errorf("a rootfs section of a drop clone: %v", err)
	}
}

// waitCloneGone waits until an end of incoming clone cid removed its record and then its journal row.
func waitCloneGone(t *testing.T, r *Runner, cid string) {
	t.Helper()
	ctx := context.Background()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		_, err := r.store.Get(ctx, cid)
		rows, jerr := r.store.Clones(ctx)
		if errors.Is(err, store.ErrNotFound) && jerr == nil && len(rows) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the reaper leaves the clone: record %v, clone journal %+v %v", err, rows, jerr)
		}
	}
}

func TestCloneInIdleReaper(t *testing.T) {
	old, oldEvery := cloneIdleTimeout, cloneReapEvery
	cloneIdleTimeout, cloneReapEvery = time.Minute, 10*time.Millisecond // no reap while the test sends, also under load
	t.Cleanup(func() { cloneIdleTimeout, cloneReapEvery = old, oldEvery })
	_, b, _, fb, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "aaaaaaaaaaad"
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	if bb, _ := b.Get(ctx, cid); bb.State != model.StateCreating || bb.Clone == nil || bb.Clone.Role != model.CloneRoleTarget {
		t.Fatalf("prepared clone %+v", bb)
	}
	if _, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t))); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	b.clonesIn[cid].last = time.Now().Add(-2 * cloneIdleTimeout) // the sender called last two timeouts ago
	b.mu.Unlock()
	waitCloneGone(t, b, cid)
	fb.mu.Lock()
	n := len(fb.conts) + len(fb.volumes)
	fb.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d containers and volumes left", n)
	}
	if _, err := relay.Finish(ctx, "l1", cid, model.CloneFinish{}); Code(err) != model.ErrForbidden {
		t.Fatalf("finish after the reaper: %v", err)
	}
}

// A sender that stops in the middle of a section (frozen process, lost
// network) keeps the PUT open: no byte comes, so the reaper removes the
// clone and ends the PUT.
func TestCloneInIdleReaperStalledSection(t *testing.T) {
	old, oldEvery := cloneIdleTimeout, cloneReapEvery
	cloneIdleTimeout, cloneReapEvery = 100*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { cloneIdleTimeout, cloneReapEvery = old, oldEvery })
	_, b, _, fb, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "aaaaaaaaaaae"
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, zstdOf(t, homeTar(t)))
	pr, pw := io.Pipe()
	defer pw.Close()
	go func() { _, _ = pw.Write(buf.Bytes()[:buf.Len()/2]) }() // then nothing: the sender is frozen
	sent := make(chan error, 1)
	go func() {
		_, err := b.ReceiveCloneSection(relay.ctx(ctx, cid), cid, model.CloneSectionHome, pr)
		sent <- err
	}()
	select {
	case err := <-sent:
		if err == nil {
			t.Fatal("a stalled section answered without an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stalled section keeps the incoming clone")
	}
	waitCloneGone(t, b, cid)
	fb.mu.Lock()
	n := len(fb.conts) + len(fb.volumes)
	fb.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d containers and volumes left", n)
	}
}

// The reaper can end the clone after the last section decoded and before its phase write: that write adds no journal row.
func TestCloneInPhaseAfterEnd(t *testing.T) {
	_, b, _, _, relay := cloneNodes(t)
	ctx := context.Background()
	cid := "aaaaaaaaaaaf"
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	in := b.clonesIn[cid]
	b.mu.Unlock()
	b.stopCloneIn(in, conflict("no call and no byte"))
	<-in.op.done
	if err := b.putPhaseIn(ctx, cid, in, phaseReceived); Code(err) != model.ErrConflict {
		t.Fatalf("phase write after the end: %v", err)
	}
	journalEmpty(t, b)
}

// A recovery pass (start, engine reconcile) that reads the journal just after the row of an incoming clone landed leaves that clone.
func TestCloneInRecoveryDuringPrepare(t *testing.T) {
	_, b, _, _, relay := cloneNodes(t)
	ctx := context.Background()
	t.Cleanup(func() { cloneRowStored = func(string) {} })
	cloneRowStored = func(string) { b.recoverClones(ctx) }
	cid := "aaaaaaaaaab0"
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	cloneRowStored = func(string) {}
	if rec, err := b.store.Get(ctx, cid); err != nil || rec.State != model.StateCreating {
		t.Fatalf("the recovery removed the prepared clone: %+v %v", rec, err)
	}
	if rows, err := b.store.Clones(ctx); err != nil || len(rows) != 1 {
		t.Fatalf("clone journal: %+v %v", rows, err)
	}
	if _, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t))); err != nil {
		t.Fatal(err)
	}
}

// A recovery pass that reads the journal just after a clone job stored its row leaves that job.
func TestCloneJobRecoveryAfterRow(t *testing.T) {
	f := cloneFake()
	r := newTestRunner(t, tempHome(t), f, Config{})
	ctx := context.Background()
	src := cloneSourceDen(t, r, f, "dev")
	t.Cleanup(func() { cloneRowStored = func(string) {} })
	cloneRowStored = func(string) { r.recoverClones(ctx) }
	res, j := runClone(t, r, src.ID, model.CloneRequest{})
	cloneRowStored = func(string) {}
	if j.State != model.JobDone {
		t.Fatalf("the recovery broke the clone job: %+v", j)
	}
	if rec, err := r.store.Get(ctx, res.Clone.ID); err != nil || rec.State != model.StateRunning {
		t.Fatalf("clone %+v %v", rec, err)
	}
	journalEmpty(t, r)
}

// A recovery pass that read the row of an incoming clone before the clone finished leaves the finished clone.
func TestCloneRecoveryAfterFinish(t *testing.T) {
	cid := "aaaaaaaaaab1"
	var (
		relay     *relayStub
		sections  []model.CloneSection
		armed     atomic.Bool
		once      sync.Once
		finishErr error
	)
	t.Cleanup(func() { cloneScanned = func(string) {} }) // after the runners close: they read it
	cloneScanned = func(id string) {
		if id == cid && armed.Load() {
			once.Do(func() {
				_, finishErr = relay.Finish(context.Background(), "l1", cid, model.CloneFinish{Sections: sections})
			})
		}
	}
	_, b, _, _, rl := cloneNodes(t)
	relay = rl
	ctx := context.Background()
	m := model.CloneManifest{CloneID: cid, RootFS: model.RootFSDrop, HomeVolume: true,
		Den: model.Den{Name: "x", Kind: model.KindShell, Image: images.Tag(string(model.KindShell))}}
	if _, err := relay.Prepare(ctx, "l1", cid, m); err != nil {
		t.Fatal(err)
	}
	s, err := relay.Send(ctx, "l1", cid, model.CloneSectionHome, zstdOf(t, homeTar(t)))
	if err != nil {
		t.Fatal(err)
	}
	sections = []model.CloneSection{s}
	armed.Store(true)
	b.recoverClones(ctx) // reads the row in phase received; the clone finishes before the pass decides
	if finishErr != nil {
		t.Fatal(finishErr)
	}
	if rec, err := b.store.Get(ctx, cid); err != nil || rec.State != model.StateRunning {
		t.Fatalf("the recovery removed the finished clone: %+v %v", rec, err)
	}
	journalEmpty(t, b)
}

// A section that is compressed already (gzip layers, random bytes) goes with
// the fastest level; text keeps the strong one.
func TestCloneLevel(t *testing.T) {
	random := make([]byte, cloneProbeBytes)
	_, _ = crand.Read(random)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(hex.EncodeToString(random))) // text that gzip halves, as a layer of an image
	_ = zw.Close()
	text := bytes.Repeat([]byte("export function cloneStepLabel(step: string): string { return step }\n"), 70_000)
	for name, c := range map[string]struct {
		data []byte
		want zstd.EncoderLevel
	}{
		"random": {random, zstd.SpeedFastest},
		"gzip":   {gz.Bytes(), zstd.SpeedFastest},
		"text":   {text[:cloneProbeBytes], zstd.SpeedBetterCompression},
		"empty":  {nil, zstd.SpeedBetterCompression},
	} {
		if got := cloneLevel(c.data); got != c.want {
			t.Errorf("%s: level %s, want %s", name, got, c.want)
		}
	}
}

// rewriteTar replaces the content of entry name in a tar.
func rewriteTar(t *testing.T, raw []byte, name, data string) []byte {
	t.Helper()
	var out bytes.Buffer
	tr, tw := tar.NewReader(bytes.NewReader(raw)), tar.NewWriter(&out)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		if h.Name == name {
			body = []byte(data)
			h.Size = int64(len(body))
		}
		_ = tw.WriteHeader(h)
		_, _ = tw.Write(body)
	}
	_ = tw.Close()
	return out.Bytes()
}

// homeTar is a tar of /home/knoll as CopyFrom makes it.
func homeTar(t *testing.T) []byte {
	t.Helper()
	f := cloneFake()
	id, err := f.Create(context.Background(), backend.Spec{Image: images.Tag(string(model.KindShell))})
	if err != nil {
		t.Fatal(err)
	}
	f.putFile(id, "/home/knoll/m-home", fakeEntry{Data: "h", Mode: 0o644, UID: 4242, GID: 4242})
	rc, err := f.CopyFrom(context.Background(), id, knollHome)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	return raw
}

func zstdOf(t *testing.T, raw []byte) io.Reader {
	t.Helper()
	var buf bytes.Buffer
	enc, err := cloneEncoder(&buf, zstd.SpeedBetterCompression)
	if err != nil {
		t.Fatal(err)
	}
	enc.Write(raw)
	enc.Close()
	return &buf
}
