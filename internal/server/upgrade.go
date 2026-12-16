package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/hub"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/update"
)

// nodeUpdater gives the runner the update state and remote upgrades of this process.
type nodeUpdater struct{ s *Server }

func (u nodeUpdater) NodeUpdate() *model.UpdateStatus {
	if u.s.updates == nil {
		return nil
	}
	st := u.s.updates.Status()
	st.NotesMD = ""
	return &st
}

func (u nodeUpdater) Upgrade(ctx context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error) {
	return u.s.upgrade(ctx, update.ByNode, req)
}

// relayUpdater is the relay operator's view of the relay host's updater: the same upgrade, token and
// release files as a node, with the operator as the caller.
type relayUpdater struct{ s *Server }

func (u relayUpdater) Status() *model.UpdateStatus { return nodeUpdater(u).NodeUpdate() }

func (u relayUpdater) Upgrade(ctx context.Context, req model.UpgradeRequest) (model.UpgradeResponse, error) {
	return u.s.upgrade(ctx, update.ByRelay, req)
}

func (u relayUpdater) ReceiveFile(w http.ResponseWriter, r *http.Request, name string) {
	u.s.receiveFile(w, r, name)
}

// upgrade is the one remote upgrade of this process: by is the caller, req what it knows. With
// from_hub, the job reads the release files that the hub sends (PUT .../upgrade/files/{name}).
func (s *Server) upgrade(ctx context.Context, by update.Caller, req model.UpgradeRequest) (model.UpgradeResponse, error) {
	if s.updates == nil {
		return model.UpgradeResponse{}, hub.Conflict("This Knoll does not update itself")
	}
	r := update.Request{By: by}
	if v, ok := update.ParseVersion(req.Version); ok {
		r.Version = v
		if req.FromHub {
			r.Files = s.inbox.files(v.String())
		}
	}
	return s.updates.Upgrade(ctx, r)
}

// Waits of a remote upgrade with files from the hub.
const (
	hubFileWait = 10 * time.Minute // the job waits for each file: the hub downloads the release first
	hubPutWait  = 2 * time.Minute  // a PUT waits for the job to read it
)

// hubInbox hands the release files that the hub sends with
// PUT /api/v1/upgrade/files/{name} to the app_update job that reads them.
type hubInbox struct {
	mu    sync.Mutex
	slots map[string]chan *hubFile // "<version>/<name>"
}

// hubFile is one PUT: its body, or the error of the hub.
type hubFile struct {
	body io.Reader
	size int64
	err  error
	done chan error // the result of the reader (buffered)
}

func (b *hubInbox) slot(key string) chan *hubFile {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.slots == nil {
		b.slots = map[string]chan *hubFile{}
	}
	ch, ok := b.slots[key]
	if !ok {
		ch = make(chan *hubFile)
		b.slots[key] = ch
	}
	return ch
}

func (b *hubInbox) drop(key string, ch chan *hubFile) {
	b.mu.Lock()
	if b.slots[key] == ch {
		delete(b.slots, key)
	}
	b.mu.Unlock()
}

// files is the update.FilesFunc of the job that upgrades to version.
func (b *hubInbox) files(version string) update.FilesFunc {
	return func(ctx context.Context, name string) (io.ReadCloser, int64, error) {
		key := version + "/" + name
		ch := b.slot(key)
		defer b.drop(key, ch)
		t := time.NewTimer(hubFileWait)
		defer t.Stop()
		select {
		case f := <-ch:
			if f.err != nil {
				f.done <- nil
				return nil, 0, fmt.Errorf("the hub could not send %s: %w", name, f.err)
			}
			return &hubReader{f: f}, f.size, nil
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-t.C:
			return nil, 0, fmt.Errorf("the hub did not send %s in %s", name, hubFileWait)
		}
	}
}

// hubReader is the body of a PUT; Close tells the PUT whether the job read all of it.
type hubReader struct {
	f    *hubFile
	eof  bool
	once sync.Once
}

func (r *hubReader) Read(p []byte) (int, error) {
	n, err := r.f.body.Read(p)
	if errors.Is(err, io.EOF) {
		r.eof = true
	}
	return n, err
}

func (r *hubReader) Close() error {
	r.once.Do(func() {
		if r.eof {
			r.f.done <- nil
		} else {
			r.f.done <- errors.New("the node stopped reading the file")
		}
	})
	return nil
}

// serveUpgradeFile is PUT /api/v1/upgrade/files/{name}?version=: the hub
// sends one release file to the upgrade job. ?error= says why it cannot.
func (s *Server) serveUpgradeFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeNodeErr(w, http.StatusMethodNotAllowed, model.ErrBadRequest, "method "+r.Method+" is not allowed")
		return
	}
	s.receiveFile(w, r, strings.TrimPrefix(r.URL.Path, "/api/v1/upgrade/files/"))
}

// receiveFile hands the body of r, the release file name, to the upgrade job that waits for it: the
// Node API and the relay (PUT /api/v1/admin/upgrade/files/{name}) of a relay host.
func (s *Server) receiveFile(w http.ResponseWriter, r *http.Request, name string) {
	v, ok := update.ParseVersion(r.URL.Query().Get("version"))
	if !ok || name == "" || len(name) > 200 || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		writeNodeErr(w, http.StatusBadRequest, model.ErrBadRequest, "a release file needs a name and ?version=")
		return
	}
	if s.updates == nil {
		writeNodeErr(w, http.StatusConflict, model.ErrConflict, "This Knoll does not update itself")
		return
	}
	f := &hubFile{body: r.Body, size: r.ContentLength, done: make(chan error, 1)}
	if msg := r.URL.Query().Get("error"); msg != "" {
		f.err = errors.New(msg)
	}
	key := v.String() + "/" + name
	ch := s.inbox.slot(key)
	t := time.NewTimer(hubPutWait)
	defer t.Stop()
	select {
	case ch <- f:
	case <-r.Context().Done():
		s.inbox.drop(key, ch)
		return
	case <-t.C:
		s.inbox.drop(key, ch)
		writeNodeErr(w, http.StatusConflict, model.ErrConflict, "no upgrade job waits for "+name)
		return
	}
	select {
	case err := <-f.done:
		if err != nil {
			writeNodeErr(w, http.StatusConflict, model.ErrConflict, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case <-r.Context().Done():
	}
}

// checkUpdateToken trims a GitHub token and rejects one that cannot be a token.
func checkUpdateToken(t string) (string, error) {
	t = strings.TrimSpace(t)
	if len(t) > 500 || strings.ContainsAny(t, " \t\r\n") {
		return "", hub.BadRequest("the update token is not a GitHub token")
	}
	return t, nil
}

// tokenChanged wakes the update schedule and forgets the hub's cached releases.
func (s *Server) tokenChanged() {
	if s.updates != nil {
		s.updates.SettingsChanged()
	}
	if s.releases != nil {
		s.releases.forget()
	}
}

// serveRootSetup is POST /api/v1/root-helper/setup: the one-time setup of the root helper of this machine.
// Without sudo -n, the password dialog opens on the desktop of this machine; a remote caller only starts it.
func (s *Server) serveRootSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeNodeErr(w, http.StatusMethodNotAllowed, model.ErrBadRequest, "method "+r.Method+" is not allowed")
		return
	}
	var st model.RootHelperStatus
	var err error
	if s.updates != nil {
		st, err = s.updates.SetupRoot(r.Context())
	} else {
		root := &update.Root{}
		if err = root.Run(r.Context(), nil, true, false); err != nil {
			err = &update.ManualError{Msg: err.Error(), Command: update.ManualCommand, RootSetup: true}
		}
		st = *root.Status(r.Context(), nil)
	}
	if err != nil {
		writeNodeError(w, err)
		return
	}
	writeNodeJSON(w, http.StatusOK, st)
}
