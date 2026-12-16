package recording

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// LocalFile keeps the recordings of a local hub in $KNOLL_HOME.
const LocalFile = "local-recordings.json"

// maxLocalKept is how many ended local recordings the list keeps.
const maxLocalKept = 200

// StatusError is an error with an HTTP status and a model error code.
type StatusError struct {
	Status  int
	Code    string
	Message string
}

func (e *StatusError) Error() string { return e.Message }

// HTTPStatus is the response status.
func (e *StatusError) HTTPStatus() int { return e.Status }

// ErrorCode is the model.Err* code.
func (e *StatusError) ErrorCode() string { return e.Code }

func statusErr(status int, code, format string, args ...any) error {
	return &StatusError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

func badRequest(format string, args ...any) error {
	return statusErr(http.StatusBadRequest, model.ErrBadRequest, format, args...)
}

// NodeDo calls the Node API path of the hub node ref. The caller closes
// the body. The context ends the request.
type NodeDo func(ctx context.Context, method, node, path string) (*http.Response, error)

// Local runs the recordings that a local hub writes on this machine.
type Local struct {
	home string
	do   NodeDo
	log  *slog.Logger
	now  func() time.Time

	mu     sync.Mutex
	recs   []model.Recording // newest first
	live   map[string]*localLive
	closed bool
	wg     sync.WaitGroup
}

type localLive struct {
	mu     sync.Mutex
	finish func(context.Context) error // asks the node to end the stream
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	reason string
	writer *Writer
	start  time.Time
}

// stop asks the node to finish the stream (finish), so the file gets the
// last frames, and cuts it when that fails or takes too long.
func (l *localLive) stop(reason string) {
	l.once.Do(func() {
		l.mu.Lock()
		l.reason = reason
		l.mu.Unlock()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), finishTimeout)
			defer cancel()
			if l.finish == nil || l.finish(ctx) != nil {
				l.cancel()
				return
			}
			select {
			case <-l.done:
			case <-ctx.Done():
				l.cancel()
			}
		}()
	})
}

func (l *localLive) stopReason() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reason
}

// NewLocal loads the list of local recordings. Recordings that ran when the
// last process stopped end with stop_reason restart.
func NewLocal(home string, do NodeDo, log *slog.Logger) *Local {
	if log == nil {
		log = slog.Default()
	}
	l := &Local{home: home, do: do, log: log.With("component", "local-recordings"), now: time.Now, live: map[string]*localLive{}}
	data, err := os.ReadFile(filepath.Join(home, LocalFile))
	if err == nil {
		if err := json.Unmarshal(data, &l.recs); err != nil {
			l.log.Warn("read local recordings", "err", err)
		}
	}
	changed := false
	for i := range l.recs {
		rc := &l.recs[i]
		if rc.State != model.RecordingRunning {
			continue
		}
		end := l.now()
		if len(rc.Parts) > 0 {
			p := &rc.Parts[len(rc.Parts)-1]
			if err := Repair(p.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				l.log.Warn("repair recording", "file", p.Path, "err", err)
			}
			if st, err := os.Stat(p.Path); err == nil {
				p.Bytes, end = st.Size(), st.ModTime()
			}
			p.EndedAt = &end
			p.DurationSec = max(0, end.Sub(p.StartedAt).Seconds())
		}
		rc.State, rc.StopReason, rc.EndedAt = model.RecordingDone, model.StopRestart, &end
		addParts(rc)
		changed = true
	}
	if changed {
		l.mu.Lock()
		l.saveLocked()
		l.mu.Unlock()
	}
	return l
}

func addParts(rc *model.Recording) {
	rc.Bytes, rc.DurationSec = 0, 0
	for _, p := range rc.Parts {
		rc.Bytes += p.Bytes
		rc.DurationSec += p.DurationSec
	}
}

func (l *Local) saveLocked() {
	if len(l.recs) > maxLocalKept {
		l.recs = l.recs[:maxLocalKept]
	}
	data, err := json.MarshalIndent(l.recs, "", "  ")
	if err == nil {
		err = configfile.WriteAtomic(filepath.Join(l.home, LocalFile), data, 0o600)
	}
	if err != nil {
		l.log.Warn("save local recordings", "err", err)
	}
}

func (l *Local) snapshotLocked(rc model.Recording) model.Recording {
	lv := l.live[rc.ID]
	if lv == nil || rc.State != model.RecordingRunning {
		return rc
	}
	rc.Parts = slices.Clone(rc.Parts)
	if n := len(rc.Parts); n > 0 {
		rc.Parts[n-1].Bytes = lv.writer.Bytes()
		rc.Parts[n-1].DurationSec = l.now().Sub(lv.start).Seconds()
	}
	addParts(&rc)
	return rc
}

// List is GET /api/v1/local/recordings.
func (l *Local) List() []model.Recording {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]model.Recording, 0, len(l.recs))
	for _, rc := range l.recs {
		out = append(out, l.snapshotLocked(rc))
	}
	return out
}

// Get returns one local recording.
func (l *Local) Get(id string) (model.Recording, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, rc := range l.recs {
		if rc.ID == id {
			return l.snapshotLocked(rc), nil
		}
	}
	return model.Recording{}, statusErr(http.StatusNotFound, model.ErrNotFound, "no local recording %q", id)
}

func (l *Local) update(id string, fn func(*model.Recording)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.recs {
		if l.recs[i].ID == id {
			fn(&l.recs[i])
			l.saveLocked()
			return
		}
	}
}

// den reads a den of a node through the hub.
func (l *Local) den(ctx context.Context, node, id string) (model.Den, error) {
	var b model.Den
	resp, err := l.do(ctx, http.MethodGet, node, "/api/v1/dens/"+url.PathEscape(id))
	if err != nil {
		return b, err
	}
	defer resp.Body.Close()
	if err := responseError(resp); err != nil {
		return b, err
	}
	return b, json.NewDecoder(resp.Body).Decode(&b)
}

// responseError turns an answer that is not 2xx into a StatusError.
func responseError(resp *http.Response) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	var body model.ErrorBody
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if json.Unmarshal(data, &body) == nil && body.Error.Message != "" {
		return &StatusError{Status: resp.StatusCode, Code: body.Error.Code, Message: body.Error.Message}
	}
	return statusErr(resp.StatusCode, model.ErrInternal, "node answered %s", resp.Status)
}

// DefaultFolder is where local recordings go without a path:
// ~/Movies/Knoll on macOS, else ~/Videos/Knoll.
func DefaultFolder() string {
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Movies", "Knoll")
	}
	return filepath.Join(home, "Videos", "Knoll")
}

// PicturesFolder is where local screenshots go without a path.
func PicturesFolder() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Pictures", "Knoll")
}

// localTarget resolves a local path: the folder and the base name (without
// ext) of a new file. An empty path or a folder gets defaultDir and the
// default name.
func localTarget(p, defaultDir, den, ext string, now time.Time) (dir, base string, err error) {
	if p == "" {
		p = defaultDir + string(filepath.Separator)
	}
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", err
		}
		p = home + rest
	}
	if !filepath.IsAbs(p) {
		return "", "", badRequest("path %q is not absolute", p)
	}
	isDir := strings.HasSuffix(p, "/") || strings.HasSuffix(p, string(filepath.Separator))
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		isDir = true
	}
	p = filepath.Clean(p)
	if isDir {
		base, err := FileName("", den, now)
		if err != nil {
			return "", "", badRequest("%v", err)
		}
		return p, base, nil
	}
	base = filepath.Base(p)
	if e := filepath.Ext(base); strings.EqualFold(e, "."+ext) || strings.EqualFold(e, ".mp4") || strings.EqualFold(e, ".webm") || strings.EqualFold(e, ".png") {
		base = strings.TrimSuffix(base, e)
	}
	if base == "" || strings.HasPrefix(base, ".") {
		return "", "", badRequest("file name %q is not allowed", filepath.Base(p))
	}
	return filepath.Dir(p), base, nil
}

func createLocal(dir, base, ext string) (*os.File, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", statusErr(http.StatusConflict, model.ErrConflict, "create folder %s: %v", dir, err)
	}
	f, path, err := CreateUnique(dir, base, ext)
	if err != nil {
		return nil, "", statusErr(http.StatusConflict, model.ErrConflict, "%v", err)
	}
	return f, path, nil
}

// Start is POST /api/v1/local/recordings.
func (l *Local) Start(ctx context.Context, req model.LocalRecordingRequest) (model.Recording, error) {
	opts, err := Normalize(req.RecordOptions)
	if err != nil {
		return model.Recording{}, badRequest("%v", err)
	}
	if req.Node == "" || req.Den == "" {
		return model.Recording{}, badRequest("node and den are required")
	}
	b, err := l.den(ctx, req.Node, req.Den)
	if err != nil {
		return model.Recording{}, err
	}
	now := l.now()
	ext := Ext(opts.Format)
	dir, base, err := localTarget(req.Path, DefaultFolder(), b.Name, ext, now)
	if err != nil {
		return model.Recording{}, err
	}
	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		return model.Recording{}, statusErr(http.StatusServiceUnavailable, model.ErrUnavailable, "Knoll is stopping")
	}
	id := newID()
	q := url.Values{"format": {opts.Format}, "fps": {strconv.Itoa(opts.FPS)}, "scale": {strconv.FormatFloat(opts.Scale, 'f', -1, 64)}, "stream": {id}}
	sctx, cancel := context.WithCancel(context.Background())
	resp, err := l.do(sctx, http.MethodGet, req.Node, "/api/v1/dens/"+url.PathEscape(b.ID)+"/record/stream?"+q.Encode())
	if err != nil {
		cancel()
		return model.Recording{}, err
	}
	if err := responseError(resp); err != nil {
		resp.Body.Close()
		cancel()
		return model.Recording{}, err
	}
	f, path, err := createLocal(dir, base, ext)
	if err != nil {
		resp.Body.Close()
		cancel()
		return model.Recording{}, err
	}
	rc := model.Recording{
		ID: id, Where: model.RecordLocal, NodeID: b.NodeID, NodeRef: req.Node, DenID: b.ID, DenName: b.Name,
		State: model.RecordingRunning, RecordOptions: opts, Path: path,
		Parts: []model.RecordingPart{{Path: path, StartedAt: now}}, StartedAt: now,
	}
	if w, h, ok := strings.Cut(resp.Header.Get("X-Knoll-Video-Size"), "x"); ok {
		rc.Width, _ = strconv.Atoi(w)
		rc.Height, _ = strconv.Atoi(h)
	}
	lv := &localLive{cancel: cancel, done: make(chan struct{}), writer: NewWriter(f, opts.Format == model.RecordFormatMP4), start: now}
	stopPath := "/api/v1/dens/" + url.PathEscape(b.ID) + "/record/stream/" + id + "/stop"
	lv.finish = func(ctx context.Context) error {
		resp, err := l.do(ctx, http.MethodPost, req.Node, stopPath)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		return responseError(resp)
	}
	l.mu.Lock()
	l.recs = append([]model.Recording{rc}, l.recs...)
	l.live[rc.ID] = lv
	l.saveLocked()
	l.wg.Add(1)
	l.mu.Unlock()
	go l.run(sctx, rc, lv, resp.Body)
	return rc, nil
}

func (l *Local) run(ctx context.Context, rc model.Recording, lv *localLive, body io.ReadCloser) {
	defer l.wg.Done()
	defer close(lv.done)
	defer body.Close()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			switch {
			case rc.MaxDurationSec > 0 && l.now().Sub(lv.start).Seconds() >= float64(rc.MaxDurationSec):
				lv.stop(model.StopMaxDuration)
			case rc.MaxBytes > 0 && lv.writer.Bytes() >= rc.MaxBytes:
				lv.stop(model.StopMaxSize)
			}
		}
	}()
	_, err := io.Copy(lv.writer, body)
	cerr := lv.writer.Close()
	end := l.now()
	reason := lv.stopReason()
	l.update(rc.ID, func(r *model.Recording) {
		p := &r.Parts[len(r.Parts)-1]
		p.Bytes, p.DurationSec, p.EndedAt = lv.writer.Bytes(), end.Sub(lv.start).Seconds(), &end
		addParts(r)
		r.EndedAt = &end
		switch {
		case reason != "":
			r.State, r.StopReason = model.RecordingDone, reason
		case err == nil && cerr == nil:
			r.State, r.StopReason = model.RecordingDone, model.StopDenStopped
		default:
			r.State = model.RecordingFailed
			r.Error = "the stream from the node broke: " + errors.Join(err, cerr).Error()
		}
		delete(l.live, rc.ID)
	})
}

// Stop is POST /api/v1/local/recordings/{id}/stop.
func (l *Local) Stop(ctx context.Context, id string) (model.Recording, error) {
	l.mu.Lock()
	lv := l.live[id]
	l.mu.Unlock()
	if lv != nil {
		lv.stop(model.StopUser)
		select {
		case <-lv.done:
		case <-ctx.Done():
			return model.Recording{}, ctx.Err()
		}
	}
	return l.Get(id)
}

// Delete is DELETE /api/v1/local/recordings/{id}: it deletes the files.
func (l *Local) Delete(id string) error {
	rc, err := l.Get(id)
	if err != nil {
		return err
	}
	if rc.State == model.RecordingRunning {
		return statusErr(http.StatusConflict, model.ErrConflict, "recording %s runs: stop it first", id)
	}
	for _, p := range rc.Parts {
		if err := os.Remove(p.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return statusErr(http.StatusConflict, model.ErrConflict, "delete %s: %v", p.Path, err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = slices.DeleteFunc(l.recs, func(r model.Recording) bool { return r.ID == id })
	l.saveLocked()
	return nil
}

// Reveal shows the file of a local recording in the file manager.
func (l *Local) Reveal(id string) error {
	rc, err := l.Get(id)
	if err != nil {
		return err
	}
	return Reveal(rc.Path)
}

// Reveal shows path in the file manager of this machine.
func Reveal(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	case "windows":
		cmd = exec.Command("explorer", "/select,"+path)
	default:
		cmd = exec.Command("xdg-open", filepath.Dir(path))
	}
	if err := cmd.Start(); err != nil {
		return statusErr(http.StatusConflict, model.ErrConflict, "open the file manager: %v", err)
	}
	go cmd.Wait()
	return nil
}

// Close stops every local recording (stop_reason restart) and waits for the files.
func (l *Local) Close() {
	l.mu.Lock()
	l.closed = true
	lvs := make([]*localLive, 0, len(l.live))
	for _, lv := range l.live {
		lvs = append(lvs, lv)
	}
	l.mu.Unlock()
	for _, lv := range lvs {
		lv.stop(model.StopRestart)
	}
	l.wg.Wait()
}

// Screenshot is POST /api/v1/local/screenshot.
func (l *Local) Screenshot(ctx context.Context, req model.LocalScreenshotRequest) (model.SavedFile, error) {
	b, err := l.den(ctx, req.Node, req.Den)
	if err != nil {
		return model.SavedFile{}, err
	}
	dir, base, err := localTarget(req.Path, PicturesFolder(), b.Name, "png", l.now())
	if err != nil {
		return model.SavedFile{}, err
	}
	resp, err := l.do(ctx, http.MethodGet, req.Node, "/api/v1/dens/"+url.PathEscape(b.ID)+"/screenshot")
	if err != nil {
		return model.SavedFile{}, err
	}
	defer resp.Body.Close()
	if err := responseError(resp); err != nil {
		return model.SavedFile{}, err
	}
	return saveBody(resp.Body, dir, base, "png")
}

// Download is POST /api/v1/local/downloads.
func (l *Local) Download(ctx context.Context, req model.LocalDownloadRequest) (model.SavedFile, error) {
	if req.Part == 0 {
		req.Part = 1
	}
	b, err := l.den(ctx, req.Node, req.Den)
	if err != nil {
		return model.SavedFile{}, err
	}
	resp, err := l.do(ctx, http.MethodGet, req.Node, fmt.Sprintf("/api/v1/dens/%s/recordings/%s/file?part=%d", url.PathEscape(b.ID), url.PathEscape(req.Recording), req.Part))
	if err != nil {
		return model.SavedFile{}, err
	}
	defer resp.Body.Close()
	if err := responseError(resp); err != nil {
		return model.SavedFile{}, err
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = filepath.Base(params["filename"])
	}
	ext := strings.TrimPrefix(filepath.Ext(name), ".")
	if ext == "" {
		ext = "mp4"
		if resp.Header.Get("Content-Type") == "video/webm" {
			ext = "webm"
		}
	}
	p := req.Path
	if p == "" && name != "" && name != "." {
		p = filepath.Join(DefaultFolder(), name)
	}
	dir, base, err := localTarget(p, DefaultFolder(), b.Name, ext, l.now())
	if err != nil {
		return model.SavedFile{}, err
	}
	return saveBody(resp.Body, dir, base, ext)
}

// DownloadFiles is POST /api/v1/local/file-downloads: one den file, or an
// archive of paths of one folder, to a path on this machine. The body goes to
// a temp file next to the target, renamed at the end, so a failed copy leaves
// nothing. It replaces an existing file: the save dialog asked before.
func (l *Local) DownloadFiles(ctx context.Context, req model.LocalFileDownloadRequest) (model.SavedFile, error) {
	if req.Node == "" || req.Den == "" || len(req.Paths) == 0 {
		return model.SavedFile{}, badRequest("node, den and paths are required")
	}
	dst, err := localFile(req.Path)
	if err != nil {
		return model.SavedFile{}, err
	}
	b, err := l.den(ctx, req.Node, req.Den)
	if err != nil {
		return model.SavedFile{}, err
	}
	q := url.Values{"path": req.Paths}
	endpoint := "files"
	if req.Format != "" || len(req.Paths) > 1 {
		endpoint = "fs/archive"
		format := req.Format
		if format == "" {
			format = "tar.gz"
		}
		q.Set("format", format)
	}
	if req.AsRoot {
		q.Set("as", "root")
	}
	return l.saveNodeFile(ctx, req.Node, "/api/v1/dens/"+url.PathEscape(b.ID)+"/"+endpoint+"?"+q.Encode(), dst, 0o644)
}

// ExportActivity is POST /api/v1/local/activity-exports: the activity log
// export of a den to a path on this machine, as DownloadFiles saves files.
func (l *Local) ExportActivity(ctx context.Context, req model.LocalActivityExportRequest) (model.SavedFile, error) {
	if req.Node == "" || req.Den == "" {
		return model.SavedFile{}, badRequest("node and den are required")
	}
	if req.Format == "" {
		req.Format = "jsonl"
	}
	if req.Format != "jsonl" && req.Format != "csv" {
		return model.SavedFile{}, badRequest("format %q: use jsonl or csv", req.Format)
	}
	dst, err := localFile(req.Path)
	if err != nil {
		return model.SavedFile{}, err
	}
	q := url.Values{"format": {req.Format}}
	if req.Detailed {
		q.Set("detailed", "1")
	}
	return l.saveNodeFile(ctx, req.Node, "/api/v1/dens/"+url.PathEscape(req.Den)+"/activity/export?"+q.Encode(), dst, 0o644)
}

// ExportDen is POST /api/v1/local/den-exports: the archive of a den to a path on this machine, as
// DownloadFiles saves files. The node copies the den first: a running den stops for that copy
// unless Live.
func (l *Local) ExportDen(ctx context.Context, req model.LocalDenExportRequest) (model.SavedFile, error) {
	if req.Node == "" || req.Den == "" {
		return model.SavedFile{}, badRequest("node and den are required")
	}
	dst, err := localFile(req.Path)
	if err != nil {
		return model.SavedFile{}, err
	}
	path := "/api/v1/dens/" + url.PathEscape(req.Den) + "/export"
	if req.Live {
		path += "?" + url.Values{model.ArchiveQueryLive: {"true"}}.Encode()
	}
	// The archive holds /home/knoll and the environment of the den: only its owner reads it.
	return l.saveNodeFile(ctx, req.Node, path, dst, 0o600)
}

// localFile is the absolute, clean file path p ("~" is the home folder). It
// fails for a relative path or a folder.
func localFile(p string) (string, error) {
	dst := p
	if rest, ok := strings.CutPrefix(dst, "~"); ok && (rest == "" || rest[0] == '/' || rest[0] == filepath.Separator) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dst = home + rest
	}
	if !filepath.IsAbs(dst) {
		return "", badRequest("path %q is not absolute", p)
	}
	dst = filepath.Clean(dst)
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		return "", badRequest("%s is a folder: choose a file name", dst)
	}
	return dst, nil
}

// saveNodeFile copies the body of GET path of the node to dst with mode. The body goes
// to a temp file next to dst, renamed at the end, so a failed copy leaves nothing.
func (l *Local) saveNodeFile(ctx context.Context, node, path, dst string, mode os.FileMode) (model.SavedFile, error) {
	resp, err := l.do(ctx, http.MethodGet, node, path)
	if err != nil {
		return model.SavedFile{}, err
	}
	defer resp.Body.Close()
	if err := responseError(resp); err != nil {
		return model.SavedFile{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return model.SavedFile{}, statusErr(http.StatusConflict, model.ErrConflict, "create folder %s: %v", filepath.Dir(dst), err)
	}
	f, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".*.part")
	if err != nil {
		return model.SavedFile{}, statusErr(http.StatusConflict, model.ErrConflict, "%v", err)
	}
	n, err := io.Copy(f, resp.Body)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), dst)
	}
	if err != nil {
		os.Remove(f.Name())
		return model.SavedFile{}, statusErr(http.StatusBadGateway, model.ErrUnavailable, "copy from the node: %v", err)
	}
	return model.SavedFile{Path: dst, Bytes: n}, nil
}

func saveBody(r io.Reader, dir, base, ext string) (model.SavedFile, error) {
	f, path, err := createLocal(dir, base, ext)
	if err != nil {
		return model.SavedFile{}, err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return model.SavedFile{}, statusErr(http.StatusBadGateway, model.ErrUnavailable, "copy from the node: %v", err)
	}
	return model.SavedFile{Path: path, Bytes: n}, nil
}

// LocalFolders is GET /api/v1/local/folders: folders on this machine.
func LocalFolders(path string) (model.FolderList, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return model.FolderList{}, err
	}
	out := model.FolderList{Roots: []string{home}, Default: DefaultFolder(), Folders: []model.FolderEntry{}}
	if path == "" {
		path = home
	}
	if rest, ok := strings.CutPrefix(path, "~"); ok {
		path = home + rest
	}
	if !filepath.IsAbs(path) {
		return model.FolderList{}, badRequest("path %q is not absolute", path)
	}
	path = filepath.Clean(path)
	out.Path = path
	if parent := filepath.Dir(path); parent != path {
		out.Parent = parent
	}
	folders, err := ListFolders(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return model.FolderList{}, statusErr(http.StatusForbidden, model.ErrForbidden, "%s: %v", path, err)
	default:
		out.Folders = folders
	}
	return out, nil
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return model.RecordingIDPrefix + hex.EncodeToString(b[:])
}
