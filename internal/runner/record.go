package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/jobs"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/recording"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	configRecordFolders = "record_folders"
	recordingsDir       = "recordings"
	labelRecorder       = "knoll.recorder" // node id, on encoder containers
	labelRecording      = "knoll.recording"
	encoderCPUs         = 2
	encoderMemory       = 1 << 30
	recordStopTimeout   = time.Minute
	resumeTimeout       = 2 * time.Minute
)

// liveRec is a node recording that runs in this process.
type liveRec struct {
	mu        sync.Mutex
	rec       model.Recording
	writer    *recording.Writer
	partStart time.Time
	stop      chan struct{}
	once      sync.Once
	reason    string // why it stops; "" when the process stops
	done      chan struct{}
}

func (l *liveRec) requestStop(reason string) {
	l.once.Do(func() {
		l.mu.Lock()
		l.reason = reason
		l.mu.Unlock()
		close(l.stop)
	})
}

// snapshot is the recording with the size and length so far.
func (l *liveRec) snapshot() model.Recording {
	l.mu.Lock()
	defer l.mu.Unlock()
	rc := l.rec
	rc.Parts = slices.Clone(l.rec.Parts)
	if n := len(rc.Parts); n > 0 && l.writer != nil && rc.Parts[n-1].EndedAt == nil {
		rc.Parts[n-1].Bytes = l.writer.Bytes()
		rc.Parts[n-1].DurationSec = time.Since(l.partStart).Seconds()
	}
	sumParts(&rc)
	return rc
}

func sumParts(rc *model.Recording) {
	rc.Bytes, rc.DurationSec = 0, 0
	for _, p := range rc.Parts {
		rc.Bytes += p.Bytes
		rc.DurationSec += p.DurationSec
	}
}

func newRecordingID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return model.RecordingIDPrefix + hex.EncodeToString(b[:])
}

// shuttingDown reports whether jobs end because the process or the runner stops.
func (r *Runner) shuttingDown() bool {
	return r.Closed() || r.jobs.Closed()
}

// recordRoot is the default folder of recordings: $KNOLL_HOME/recordings.
func (r *Runner) recordRoot() string { return filepath.Join(r.cfg.Home, recordingsDir) }

func (r *Runner) allowedFolders() []string {
	var allowed []string
	if _, err := configfile.Get(r.cfg.Home, configRecordFolders, &allowed); err != nil {
		r.log.Warn("read record_folders", "err", err)
	}
	return allowed
}

func (r *Runner) recordRoots() []string {
	return append([]string{r.recordRoot()}, r.allowedFolders()...)
}

// RecordFolders is GET /api/v1/record/folders.
func (r *Runner) RecordFolders() model.RecordFolders {
	allowed := r.allowedFolders()
	if allowed == nil {
		allowed = []string{}
	}
	return model.RecordFolders{Default: r.recordRoot(), Allowed: allowed}
}

// SetRecordFolders is PUT /api/v1/record/folders: each folder must exist on
// this host. It saves them cleaned, with symlinks resolved.
func (r *Runner) SetRecordFolders(f model.RecordFolders) (model.RecordFolders, error) {
	out := []string{}
	for _, p := range f.Allowed {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			return model.RecordFolders{}, badRequest("folder %q is not an absolute path", p)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Clean(p))
		if err != nil {
			return model.RecordFolders{}, badRequest("folder %s does not exist on this node", p)
		}
		if st, err := os.Stat(resolved); err != nil || !st.IsDir() {
			return model.RecordFolders{}, badRequest("%s is not a folder", p)
		}
		if resolved == string(filepath.Separator) {
			return model.RecordFolders{}, badRequest("the root folder cannot be a recording folder")
		}
		if !slices.Contains(out, resolved) {
			out = append(out, resolved)
		}
	}
	if err := configfile.Set(r.cfg.Home, configRecordFolders, out); err != nil {
		return model.RecordFolders{}, err
	}
	return r.RecordFolders(), nil
}

// checkFolder resolves dir and checks it is in the default or an allowed folder.
func (r *Runner) checkFolder(dir string) (string, error) {
	roots := r.recordRoots()
	d, err := recording.CheckDir(dir, roots)
	if errors.Is(err, recording.ErrOutside) {
		return "", errorf(model.ErrForbidden, "%s is not inside an allowed folder (%s). Owners and managers add folders on the node page, Settings",
			dir, strings.Join(roots, ", "))
	}
	if err != nil {
		return "", badRequest("%v", err)
	}
	return d, nil
}

// outputFolder is the folder of a new file of den rec: dir, or the
// den's default folder. It is created when missing.
func (r *Runner) outputFolder(rec store.Record, dir string) (string, error) {
	if dir == "" {
		dir = filepath.Join(r.recordRoot(), rec.Name)
	}
	d, err := r.checkFolder(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", errorf(model.ErrConflict, "create folder %s: %v", d, err)
	}
	return d, nil
}

// ListRecordFolders is GET /api/v1/dens/{id}/record/folders.
func (r *Runner) ListRecordFolders(ctx context.Context, id, path string) (model.FolderList, error) {
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.FolderList{}, err
	}
	roots := r.recordRoots()
	out := model.FolderList{Roots: roots, Default: filepath.Join(r.recordRoot(), rec.Name), Folders: []model.FolderEntry{}}
	if path == "" {
		for _, root := range roots {
			out.Folders = append(out.Folders, model.FolderEntry{Name: root, Path: root})
		}
		return out, nil
	}
	d, err := r.checkFolder(path)
	if err != nil {
		return model.FolderList{}, err
	}
	out.Path = d
	isRoot := false
	for _, root := range roots {
		if rr, err := recording.Resolve(root); err == nil && rr == d {
			isRoot = true
		}
	}
	if parent := filepath.Dir(d); !isRoot && parent != d {
		out.Parent = parent
	}
	folders, err := recording.ListFolders(d)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return model.FolderList{}, errorf(model.ErrForbidden, "%s: %v", d, err)
	default:
		out.Folders = folders
	}
	return out, nil
}

// MkdirRecordFolder is POST /api/v1/dens/{id}/record/folders.
func (r *Runner) MkdirRecordFolder(ctx context.Context, id, path string) (model.FolderEntry, error) {
	if _, err := r.get(ctx, id); err != nil {
		return model.FolderEntry{}, err
	}
	d, err := r.checkFolder(path)
	if err != nil {
		return model.FolderEntry{}, err
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return model.FolderEntry{}, errorf(model.ErrConflict, "create folder %s: %v", d, err)
	}
	return model.FolderEntry{Name: filepath.Base(d), Path: d}, nil
}

// SaveScreenshot is POST /api/v1/dens/{id}/screenshot: a PNG on this host.
func (r *Runner) SaveScreenshot(ctx context.Context, id string, req model.ScreenshotSaveRequest) (model.SavedFile, error) {
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.SavedFile{}, err
	}
	name, err := recording.FileName(req.Name, rec.Name, r.now())
	if err != nil {
		return model.SavedFile{}, badRequest("%v", err)
	}
	dir, err := r.outputFolder(rec, req.Dir)
	if err != nil {
		return model.SavedFile{}, err
	}
	png, err := r.Screenshot(ctx, id)
	if err != nil {
		return model.SavedFile{}, err
	}
	f, path, err := recording.CreateUnique(dir, name, "png")
	if err != nil {
		return model.SavedFile{}, errorf(model.ErrConflict, "%v", err)
	}
	if _, err := f.Write(png); err != nil {
		f.Close()
		os.Remove(path)
		return model.SavedFile{}, err
	}
	if err := f.Close(); err != nil {
		return model.SavedFile{}, err
	}
	return model.SavedFile{Path: path, Bytes: int64(len(png))}, nil
}

// encoderSession is the encoder container and the display grab of one recording.
type encoderSession struct {
	r    *Runner
	be   backend.Backend
	cid  string
	grab *recording.Grab
}

func (s *encoderSession) exec(ctx context.Context, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	res, err := s.be.Exec(ctx, s.cid, backend.ExecOptions{Cmd: cmd, Stdin: stdin, Stdout: stdout, Stderr: stderr})
	return res.ExitCode, err
}

func (s *encoderSession) close() {
	s.grab.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ctx, end := s.r.whileAnswers(ctx, s.be)
	defer end()
	if err := s.be.Remove(ctx, s.cid); err != nil && !errors.Is(err, backend.ErrNotFound) {
		s.r.log.Warn("remove encoder container", "container", s.cid, "err", err)
	}
}

// encoderImage is the newest knoll/desktop image of the engine.
func encoderImage(ctx context.Context, be backend.Backend) (string, error) {
	if ok, err := be.ImageExists(ctx, images.Tag(string(model.KindDesktop))); err == nil && ok {
		return images.Tag(string(model.KindDesktop)), nil
	}
	imgs, err := be.ListImages(ctx, images.Repository+string(model.KindDesktop))
	if err != nil {
		return "", err
	}
	var best backend.Image
	for _, img := range imgs {
		if len(img.Tags) > 0 && img.Created.After(best.Created) {
			best = img
		}
	}
	if len(best.Tags) == 0 {
		return "", conflict("recording needs the Desktop image on this runtime: prepare it on the node page")
	}
	return best.Tags[0], nil
}

// openEncoder connects to the den's VNC server and keeps frames at once,
// then starts the encoder container on the den's engine.
func (r *Runner) openEncoder(ctx context.Context, rec store.Record, be backend.Backend, recID string, fps int) (*encoderSession, error) {
	conn, err := be.Dial(ctx, rec.ContainerID, vncPort)
	if err != nil {
		return nil, errorf(model.ErrUnavailable, "VNC of den %s is not reachable: %v", rec.Name, err)
	}
	grab, err := recording.StartGrab(conn, rec.VNCPassword, fps)
	if err != nil {
		return nil, errorf(model.ErrUnavailable, "VNC of den %s: %v", rec.Name, err)
	}
	sctx, cancel := context.WithTimeout(ctx, r.encoderStartTimeout())
	defer cancel()
	cid, err := r.startEncoder(sctx, rec, be, recID)
	if err != nil {
		grab.Close()
		if sctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			return nil, errorf(model.ErrUnavailable, "the encoder container did not start in %s: try again", r.encoderStartTimeout())
		}
		return nil, err
	}
	return &encoderSession{r: r, be: be, cid: cid, grab: grab}, nil
}

// startEncoder creates and starts the encoder container and checks that it has ffmpeg.
func (r *Runner) startEncoder(ctx context.Context, rec store.Record, be backend.Backend, recID string) (string, error) {
	image, err := encoderImage(ctx, be)
	if err != nil {
		return "", err
	}
	cid, err := be.Create(ctx, backend.Spec{
		Name:       "knoll-rec-" + strings.TrimPrefix(recID, model.RecordingIDPrefix),
		Image:      image,
		Entrypoint: []string{"sleep", "infinity"},
		Init:       true,
		Labels:     helperLabels(map[string]string{labelRecorder: r.nodeID, labelRecording: recID, backend.LabelDen: rec.ID}),
		Runtime:    rec.Isolation,
		CPUs:       encoderCPUs, MemoryBytes: encoderMemory,
		Helper: true,
	})
	if err != nil {
		return "", fmt.Errorf("create encoder container: %w", err)
	}
	fail := func(err error) (string, error) {
		rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = be.Remove(rctx, cid)
		return "", err
	}
	if err := be.Start(ctx, cid); err != nil {
		return fail(fmt.Errorf("start encoder container: %w", err))
	}
	res, err := be.Exec(ctx, cid, backend.ExecOptions{Cmd: []string{"sh", "-c", "command -v ffmpeg"}, Timeout: 30 * time.Second})
	if err != nil {
		return fail(err)
	}
	if res.ExitCode != 0 {
		return fail(conflict("the Desktop image %s on this runtime has no video encoder: update the Desktop image on the node page (Knoll 0.2.4 or newer)", image))
	}
	return cid, nil
}

// encoderStartTimeout bounds the start of the encoder container, and so the frames kept meanwhile.
func (r *Runner) encoderStartTimeout() time.Duration {
	if r.encoderStart > 0 {
		return r.encoderStart
	}
	return 10 * time.Second
}

// StartRecording is POST /api/v1/dens/{id}/recordings.
func (r *Runner) StartRecording(ctx context.Context, id string, req model.RecordingRequest, user string) (model.Recording, error) {
	opts, err := recording.Normalize(req.RecordOptions)
	if err != nil {
		return model.Recording{}, badRequest("%v", err)
	}
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return model.Recording{}, err
	}
	now := r.now()
	name, err := recording.FileName(req.Name, rec.Name, now)
	if err != nil {
		return model.Recording{}, badRequest("%v", err)
	}
	dir, err := r.outputFolder(rec, req.Dir)
	if err != nil {
		return model.Recording{}, err
	}
	recID := newRecordingID()
	sess, err := r.openEncoder(ctx, rec, be, recID, opts.FPS)
	if err != nil {
		return model.Recording{}, err
	}
	f, path, err := recording.CreateUnique(dir, name, recording.Ext(opts.Format))
	if err != nil {
		sess.close()
		return model.Recording{}, errorf(model.ErrConflict, "%v", err)
	}
	rc := model.Recording{
		ID: recID, Where: model.RecordOnNode, NodeID: r.nodeID, DenID: rec.ID, DenName: rec.Name,
		State: model.RecordingRunning, RecordOptions: opts, Path: path,
		Parts:     []model.RecordingPart{{Path: path, StartedAt: now}},
		StartedAt: now, CreatedBy: user,
	}
	return r.launchRecording(rc, rec, sess, f)
}

// launchRecording queues the job that records into f, the last part of rc. When the queue refuses the job, nothing of
// this part stays, and the store does not change.
func (r *Runner) launchRecording(rc model.Recording, rec store.Record, sess *encoderSession, f *os.File) (model.Recording, error) {
	l := &liveRec{rec: rc, writer: recording.NewWriter(f, rc.Format == model.RecordFormatMP4), partStart: r.now(),
		stop: make(chan struct{}), done: make(chan struct{})}
	var started sync.Once
	cleanup := func() {
		started.Do(func() {
			sess.close()
			l.writer.Close()
			r.finishRecording(l, nil)
		})
	}
	r.recMu.Lock()
	r.recs[rc.ID] = l
	r.recMu.Unlock()
	j, err := r.enqueue(jobs.Spec{
		Kind: model.JobRecording, Title: "Record " + rec.Name, Engine: rec.Engine, Target: rc.ID, DenID: rec.ID,
		NoRetry: true, OnCancel: cleanup,
		Run: func(ctx context.Context, report func(*model.Progress)) error {
			var err error
			ran := false
			started.Do(func() { ran = true; err = r.runRecording(ctx, report, l, sess) })
			if !ran {
				return nil
			}
			return err
		},
	})
	if err != nil {
		sess.close()
		l.writer.Close()
		_ = os.Remove(rc.Parts[len(rc.Parts)-1].Path)
		r.recMu.Lock()
		delete(r.recs, rc.ID)
		r.recMu.Unlock()
		close(l.done)
		return model.Recording{}, err
	}
	l.mu.Lock()
	l.rec.JobID = j.ID
	rc = l.rec
	l.mu.Unlock()
	if err := r.store.PutRecording(context.Background(), rc); err != nil {
		r.log.Warn("save recording", "recording", rc.ID, "err", err)
	}
	return rc, nil
}

func (r *Runner) runRecording(ctx context.Context, report func(*model.Progress), l *liveRec, sess *encoderSession) error {
	l.mu.Lock()
	opts := l.rec.RecordOptions
	l.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
			if r.shuttingDown() {
				l.requestStop("")
			} else {
				l.requestStop(model.StopUser)
			}
		case <-l.stop:
		}
	}()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
			}
			rc := l.snapshot()
			report(&model.Progress{
				Step:       fmt.Sprintf("%s · %s", clock(rc.DurationSec), mb(rc.Bytes)),
				BytesDone:  rc.Bytes,
				ElapsedSec: int64(rc.DurationSec),
			})
			switch {
			case opts.MaxDurationSec > 0 && rc.DurationSec >= float64(opts.MaxDurationSec):
				l.requestStop(model.StopMaxDuration)
			case opts.MaxBytes > 0 && rc.Bytes >= opts.MaxBytes:
				l.requestStop(model.StopMaxSize)
			}
		}
	}()
	hard, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := sess.grab.Encode(hard, opts, sess.exec, l.writer, func(w, h int, at time.Time) {
		ow, oh := recording.OutputSize(w, h, opts.Scale)
		l.mu.Lock()
		l.rec.Width, l.rec.Height = ow, oh
		l.partStart = at
		l.mu.Unlock()
	}, l.stop)
	if cerr := l.writer.Close(); err == nil && cerr != nil {
		err = cerr
	}
	sess.close()
	return r.finishRecording(l, err)
}

// finishRecording records the end of the current part and of the recording.
// It returns err when the recording failed.
func (r *Runner) finishRecording(l *liveRec, err error) error {
	now := r.now()
	rc := l.snapshot()
	l.mu.Lock()
	reason := l.reason
	l.mu.Unlock()
	if n := len(rc.Parts); n > 0 {
		rc.Parts[n-1].EndedAt = &now
	}
	switch {
	case errors.Is(err, recording.ErrScreenGone):
		rc.State, rc.StopReason, err = model.RecordingDone, model.StopDenStopped, nil
	case err != nil:
		rc.State, rc.Error = model.RecordingFailed, err.Error()
	case reason == "":
		rc.JobID = "" // the process stops: the next start continues in a new part
	default:
		rc.State, rc.StopReason = model.RecordingDone, reason
	}
	if rc.State != model.RecordingRunning {
		rc.EndedAt = &now
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if perr := r.store.PutRecording(ctx, rc); perr != nil {
		r.log.Warn("save recording", "recording", rc.ID, "err", perr)
	}
	l.mu.Lock()
	l.rec = rc
	l.mu.Unlock()
	r.recMu.Lock()
	delete(r.recs, rc.ID)
	r.recMu.Unlock()
	close(l.done)
	r.logRecordingEnd(rc)
	if err != nil {
		r.log.Warn("recording failed", "recording", rc.ID, "den", rc.DenName, "err", err)
	}
	return err
}

func clock(sec float64) string {
	s := int64(sec)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func mb(b int64) string { return fmt.Sprintf("%.1f MB", float64(b)/1e6) }

func (r *Runner) live(recID string) *liveRec {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	return r.recs[recID]
}

// denRecording returns a recording of den id; the caller must see the den.
func (r *Runner) denRecording(ctx context.Context, id, recID string) (model.Recording, error) {
	if _, err := r.get(ctx, id); err != nil {
		return model.Recording{}, err
	}
	if l := r.live(recID); l != nil {
		if rc := l.snapshot(); rc.DenID == id {
			return rc, nil
		}
	}
	rc, err := r.store.Recording(ctx, recID)
	if errors.Is(err, store.ErrNoRecording) || err == nil && rc.DenID != id {
		return model.Recording{}, notFound("no recording %q of this den", recID)
	}
	return rc, err
}

// Recordings is GET /api/v1/dens/{id}/recordings.
func (r *Runner) Recordings(ctx context.Context, id string) ([]model.Recording, error) {
	if _, err := r.get(ctx, id); err != nil {
		return nil, err
	}
	out, err := r.store.Recordings(ctx, id)
	if err != nil {
		return nil, err
	}
	for i, rc := range out {
		if l := r.live(rc.ID); l != nil {
			out[i] = l.snapshot()
		}
	}
	return out, nil
}

// Recording is GET /api/v1/dens/{id}/recordings/{rec}.
func (r *Runner) Recording(ctx context.Context, id, recID string) (model.Recording, error) {
	return r.denRecording(ctx, id, recID)
}

// StopRecording is POST /api/v1/dens/{id}/recordings/{rec}/stop. It
// returns when the file is complete.
func (r *Runner) StopRecording(ctx context.Context, id, recID string) (model.Recording, error) {
	rc, err := r.denRecording(ctx, id, recID)
	if err != nil {
		return rc, err
	}
	l := r.live(recID)
	if l == nil {
		return rc, nil
	}
	l.requestStop(model.StopUser)
	select {
	case <-l.done:
	case <-ctx.Done():
		return model.Recording{}, ctx.Err()
	}
	return r.store.Recording(ctx, recID)
}

// stopRecordings stops every recording of a den (before it stops) and
// waits for their files.
func (r *Runner) stopRecordings(denID, reason string) {
	r.recMu.Lock()
	var ls []*liveRec
	for _, l := range r.recs {
		if l.snapshot().DenID == denID {
			ls = append(ls, l)
		}
	}
	r.recMu.Unlock()
	timeout := time.After(recordStopTimeout)
	for _, l := range ls {
		l.requestStop(reason)
		select {
		case <-l.done:
		case <-timeout:
			return
		}
	}
}

// DeleteRecording is DELETE /api/v1/dens/{id}/recordings/{rec}: it
// deletes the files of every part.
func (r *Runner) DeleteRecording(ctx context.Context, id, recID string) error {
	rc, err := r.denRecording(ctx, id, recID)
	if err != nil {
		return err
	}
	if rc.State == model.RecordingRunning {
		return conflict("recording %s runs: stop it first", recID)
	}
	for _, p := range rc.Parts {
		if err := os.Remove(p.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errorf(model.ErrConflict, "delete %s: %v", p.Path, err)
		}
	}
	return r.store.DeleteRecording(ctx, recID)
}

// RecordingFile opens part (1-based; 0 is 1) of a recording.
func (r *Runner) RecordingFile(ctx context.Context, id, recID string, part int) (*os.File, model.Recording, error) {
	rc, err := r.denRecording(ctx, id, recID)
	if err != nil {
		return nil, rc, err
	}
	if part == 0 {
		part = 1
	}
	if part < 1 || part > len(rc.Parts) {
		return nil, rc, notFound("recording %s has no part %d", recID, part)
	}
	f, err := os.Open(rc.Parts[part-1].Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, rc, notFound("the file %s is gone", rc.Parts[part-1].Path)
	}
	return f, rc, err
}

// StreamRecording is GET /api/v1/dens/{id}/record/stream: it writes the
// encoded video to out until ctx ends, StopStream(id, sid) or the den
// stops. started gets the video size before the first byte.
func (r *Runner) StreamRecording(ctx context.Context, id, sid string, o model.RecordOptions, out io.Writer, started func(w, h int)) error {
	opts, err := recording.Normalize(o)
	if err != nil {
		return badRequest("%v", err)
	}
	rec, be, err := r.desktop(ctx, id)
	if err != nil {
		return err
	}
	var stopped chan struct{} // nil without a stream id: only the client ends it
	if sid != "" {
		key := rec.ID + "/" + sid
		stopped = make(chan struct{})
		r.recMu.Lock()
		if _, dup := r.streams[key]; dup {
			r.recMu.Unlock()
			return conflict("stream %s runs already", sid)
		}
		r.streams[key] = stopped
		r.recMu.Unlock()
		defer func() {
			r.recMu.Lock()
			if r.streams[key] == stopped {
				delete(r.streams, key)
			}
			r.recMu.Unlock()
		}()
	}
	soft := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-stopped:
		}
		close(soft)
	}()
	sess, err := r.openEncoder(ctx, rec, be, newRecordingID(), opts.FPS)
	if err != nil {
		return err
	}
	defer sess.close()
	hard, cancel := context.WithCancel(r.ctx)
	defer cancel()
	err = sess.grab.Encode(hard, opts, sess.exec, out, func(w, h int, _ time.Time) {
		if started != nil {
			started(recording.OutputSize(w, h, opts.Scale))
		}
	}, soft)
	if ctx.Err() != nil || errors.Is(err, recording.ErrScreenGone) {
		return nil
	}
	return err
}

// StopStream is POST /api/v1/dens/{id}/record/stream/{sid}/stop: the
// stream ends after the encoder finished the file.
func (r *Runner) StopStream(ctx context.Context, id, sid string) error {
	rec, err := r.get(ctx, id)
	if err != nil {
		return err
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	ch, ok := r.streams[rec.ID+"/"+sid]
	if !ok {
		return notFound("no stream %q of this den", sid)
	}
	delete(r.streams, rec.ID+"/"+sid)
	close(ch)
	return nil
}

// recordingDens is the set of dens with a node recording that runs.
func (r *Runner) recordingDens() map[string]bool {
	r.recMu.Lock()
	ls := make([]*liveRec, 0, len(r.recs))
	for _, l := range r.recs {
		ls = append(ls, l)
	}
	r.recMu.Unlock()
	out := map[string]bool{}
	for _, l := range ls {
		out[l.snapshot().DenID] = true
	}
	return out
}

// resumeRecordings runs after a start: recordings that ran when the last
// process stopped continue in a new part while their den runs.
func (r *Runner) resumeRecordings() {
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		recs, err := r.store.Recordings(r.ctx, "")
		if err != nil {
			r.log.Warn("list recordings", "err", err)
			return
		}
		for _, rc := range recs {
			if rc.State == model.RecordingRunning && r.live(rc.ID) == nil {
				r.resumeRecording(rc)
			}
		}
		r.removeEncoders()
	}()
}

// VisibleJobs is GET /api/v1/jobs: recording jobs show only to callers who see the den.
func (r *Runner) VisibleJobs(ctx context.Context) []model.Job {
	all := r.jobs.List()
	out := make([]model.Job, 0, len(all))
	for _, j := range all {
		if j.DenID == "" || r.CheckJob(ctx, j.ID) == nil {
			out = append(out, j)
		}
	}
	return out
}

// CheckJob answers not found for a recording job of a den the caller does not see.
func (r *Runner) CheckJob(ctx context.Context, id string) error {
	j, ok := r.jobs.Get(id)
	if !ok || j.DenID == "" {
		return nil
	}
	if _, ok := LinkFromContext(ctx); !ok {
		return nil
	}
	rec, err := r.store.Get(ctx, j.DenID)
	if err != nil || !visible(ctx, rec) {
		return notFound("job %q not found", id)
	}
	return nil
}

// removeEncoders removes encoder containers of this node that no recording uses.
func (r *Runner) removeEncoders() {
	for _, e := range r.readyEngines(r.ctx) {
		r.background(func() { // one for each engine: a silent one does not hold up the other
			ctx, cancel := r.whileAnswers(r.ctx, e.be)
			defer cancel()
			conts, err := e.be.List(ctx, map[string]string{labelRecorder: r.nodeID})
			if err != nil {
				return
			}
			for _, c := range conts {
				if r.live(c.Labels[labelRecording]) == nil {
					_ = e.be.Remove(ctx, c.ID)
				}
			}
		})
	}
}

func (r *Runner) resumeRecording(rc model.Recording) {
	now := r.now()
	if n := len(rc.Parts); n > 0 && rc.Parts[n-1].EndedAt == nil {
		// The last process did not stop cleanly: keep the whole fragments.
		p := &rc.Parts[n-1]
		if err := recording.Repair(p.Path); err != nil {
			r.log.Warn("repair recording", "file", p.Path, "err", err)
		}
		end := now
		if st, err := os.Stat(p.Path); err == nil {
			p.Bytes, end = st.Size(), st.ModTime()
		}
		p.EndedAt = &end
		p.DurationSec = max(0, end.Sub(p.StartedAt).Seconds())
	}
	sumParts(&rc)
	end := func(state, reason, msg string) {
		t := r.now()
		rc.State, rc.StopReason, rc.Error, rc.EndedAt, rc.JobID = state, reason, msg, &t, ""
		if err := r.store.PutRecording(r.ctx, rc); err != nil {
			r.log.Warn("save recording", "recording", rc.ID, "err", err)
		}
	}
	deadline := time.Now().Add(resumeTimeout)
	for {
		err := r.resumePart(&rc)
		if err == nil || r.shuttingDown() { // after a stop, the next start continues the recording
			return
		}
		code := Code(err)
		if code == model.ErrConflict && strings.Contains(err.Error(), "not running") || code == model.ErrNotFound {
			end(model.RecordingDone, model.StopDenStopped, "")
			return
		}
		if time.Now().After(deadline) || r.ctx.Err() != nil {
			if r.ctx.Err() == nil {
				end(model.RecordingFailed, "", "could not continue after the restart: "+err.Error())
			}
			return
		}
		select {
		case <-r.ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// resumePart starts the next part of rc.
func (r *Runner) resumePart(rc *model.Recording) error {
	ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
	defer cancel()
	rec, be, err := r.desktop(ctx, rc.DenID)
	if err != nil {
		return err
	}
	sess, err := r.openEncoder(ctx, rec, be, rc.ID, rc.FPS)
	if err != nil {
		return err
	}
	dir, base, ext := recording.PartBase(rc.Path, len(rc.Parts)+1)
	f, path, err := recording.CreateUnique(dir, base, ext)
	if err != nil {
		sess.close()
		return errorf(model.ErrConflict, "%v", err)
	}
	rc.Parts = append(rc.Parts, model.RecordingPart{Path: path, StartedAt: r.now()})
	r.log.Info("recording continues after the restart", "recording", rc.ID, "den", rec.Name, "part", len(rc.Parts))
	if _, err = r.launchRecording(*rc, rec, sess, f); err != nil {
		rc.Parts = rc.Parts[:len(rc.Parts)-1]
	}
	return err
}
